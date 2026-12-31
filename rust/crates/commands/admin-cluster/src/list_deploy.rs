//! `qovery admin cluster list` and `qovery admin cluster deploy`.
//! Port of `cmd/admin_cluster_list.go`, `cmd/admin_cluster_deploy.go`, `pkg/admin_cluster_services.go`,
//! `pkg/admin_cluster_list.go` and `pkg/admin_cluster_deploy_by_batch.go`.

use crate::common::{
    Method, admin_request, admin_url, authorization, format_bool, go_field, validate,
};
use chrono::{DateTime, TimeDelta, Utc};
use qovery_cobra::{Command, Ctx, Flag};
use qovery_log::gofmt::{duration_string, duration_string_nanos};
use qovery_log::{fatih, println};
use serde_json::Value;
use std::collections::BTreeMap;
use std::time::{Duration, Instant};

const FILTERS_USAGE: &str =
    "Value(s) to filter the property selected separated by comma when multiple values are defined";

pub fn list() -> Command {
    Command::new("list")
        .short("List clusters by applying any filter")
        .long(
            r#"This command is used to list clusters information using filters.
The endpoint fetched by the CLI return all clusters except the locked ones.

> Filters
---------
Apply filters using the "--filters" option: filters can be applied to one or more values separated by comma interpreted as logical OR.
The fields usable as filters are the following ones:
* OrganizationId
* OrganizationName
* OrganizationPlan
* ClusterId
* ClusterName
* ClusterType
* ClusterK8sVersion
* Mode
* IsProduction
* CurrentStatus
* HasPendingUpdate

Not implemented yet: filtering from last deployed date or created date

> Examples
----------
* Display every production cluster on cloud providers AWS and GCP:
qovery admin cluster list -f IsProduction=true -f ClusterType=AWS,GCP

* Display every deployed cluster on organization "FooBar":
qovery admin cluster list -f OrganizationName=FooBar -f CurrentStatus=DEPLOYED
"#,
        )
        .flag(Flag::string_to_string("filters", FILTERS_USAGE).short('f'))
        .run(run_list)
}

pub fn deploy() -> Command {
    Command::new("deploy")
        .short("Deploy or upgrade clusters")
        .long(DEPLOY_LONG)
        .flag(Flag::bool("no-confirm", "Do not prompt for confirmation").short('c'))
        .flag(Flag::bool("disable-dry-run", "Disable dry run mode").short('y'))
        .flag(
            Flag::int("parallel-run", "Number of clusters to update in parallel - must be set between 1 and 20")
                .short('n')
                .default_value("5"),
        )
        .flag(
            Flag::int(
                "refresh-delay",
                "Time in seconds to wait before checking clusters status during deployment - must be between [5-120]",
            )
            .short('r')
            .default_value("30"),
        )
        .flag(Flag::string_to_string("filters", FILTERS_USAGE).short('f'))
        .flag(
            Flag::string(
                "execution-mode",
                "Batch execution mode - 'batch' will wait for the N deployments to be finished and ask validation to continue - 'on-the-fly' will deploy continuously as soon as a slot is available",
            )
            .short('e')
            .default_value("batch"),
        )
        .flag(Flag::string("new-k8s-version", "K8S version when upgrading clusters").short('k'))
        .flag(Flag::duration("timeout", TIMEOUT_USAGE))
        .flag(Flag::duration("max-duration", MAX_DURATION_USAGE))
        .run(run_deploy)
}

const DEPLOY_LONG: &str = r#"This command has 2 main purposes:
* deploy / redeploy clusters: mainly used to update Qovery components (agent / charts / etc.)
* upgrade clusters: used to upgrade to next kube version supported

> Filters
---------
Apply filters using the "--filters" option: filters can be applied to one or more values separated by comma interpreted as logical OR.
The fields usable as filters are the following ones:
* OrganizationId
* OrganizationName
* OrganizationPlan
* ClusterId
* ClusterName
* ClusterType
* ClusterK8sVersion
* Mode
* IsProduction
* CurrentStatus
* HasPendingUpdate

Not implemented yet: filtering from last deployed date or created date

> Parallel Run number
---------------------
The option "--parallel-run" (-n) specifies the number of parallel cluster deployments to be launched (default = 5)
The deployments are launched locally on the workstation, not on a server-side thread.
* if the value is > 20 the cluster autoscaler should be updated manually (the command displays a message and requires an approval to be launched)
* the maximum value cannot exceed 100

> Execution Mode
----------------
The option "--execution-mode" specifies which mode is applied on execution:
* "--execution-mode=batch" (default): deployments are triggered sequentially by batch of N parallel-runs. The next batch of deployments will be launched only after all previous batch deployments
* "--execution-mode=on-the-fly": deployments are triggered as soon as there is a slot available in a thread pool of N parallel-runs

> New K8S Version
-----------------
The option "--new-k8s-version" specifies the next kubernetes version to be applied.
When using this option, the recommendation is to have a low parallel runs number and an execution mode on batch, to be able to monitor clusters peacefully.

> Refresh Delay
---------------
The option "--refresh-delay" specifies the amount of time to wait before fetching new cluster statuses during the deployments.

> Disable Dry Run
-----------------
This option "--disable-dry-run" is mandatory to trigger the deployments

> Examples
----------
* Redeploy only 2 clusters and ensure they are non production
qovery admin cluster deploy -f ClusterName="ClusterA,ClusterB" -f IsProduction=false

* Upgrade cluster having id "80981324-b6u7-400b-97fc-e2173d46a00e" to kube version "1.28" with refreshing statuses locally every "100" seconds
qovery admin cluster deploy -f ClusterId=80981324-b6u7-400b-97fc-e2173d46a00e --new-k8s-version=1.28 --refresh-delay=100 --disable-dry-run

* Upgrade by batch of "8" parallel runs every "1.27" Kubernetes "Production" clusters on "AWS" to kubernetes version "1.28"  with refreshing statuses locally every "100" seconds
qovery admin cluster deploy -f IsProduction=true --parallel-run=8 --refresh-delay=100 -f ClusterK8sVersion=1.27 --new-k8s-version=1.28 -f ClusterType=AWS --disable-dry-run

* Redeploy by batch of "9" parallel runs every "1.27" Kubernetes clusters on "GCP" that have the last deployment status to "DEPLOYMENT_ERROR"
qovery admin cluster deploy -f ClusterType=GCP --parallel-run=9 -f ClusterK8sVersion=1.27 -f CurrentStatus=DEPLOYMENT_ERROR --disable-dry-run
"#;

/// `ClusterDetails`.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct ClusterDetails {
    pub organization_id: String,
    pub organization_name: String,
    pub organization_plan: String,
    pub cluster_id: String,
    pub cluster_name: String,
    pub cluster_type: String,
    pub cluster_created_at: String,
    pub cluster_last_deployed_at: String,
    pub cluster_k8s_version: String,
    pub mode: String,
    pub is_production: bool,
    pub current_status: String,
    pub has_karpenter: bool,
    pub has_pending_update: bool,
    pub has_metrics_feature: bool,
}

impl ClusterDetails {
    fn from_json(v: &Value) -> ClusterDetails {
        let s = |k: &str| {
            go_field(v, k)
                .and_then(|x| x.as_str())
                .unwrap_or_default()
                .to_string()
        };
        let b = |k: &str| go_field(v, k).and_then(|x| x.as_bool()).unwrap_or(false);
        ClusterDetails {
            organization_id: s("organization_id"),
            organization_name: s("organization_name"),
            organization_plan: s("organization_plan"),
            cluster_id: s("cluster_id"),
            cluster_name: s("cluster_name"),
            cluster_type: s("cluster_type"),
            cluster_created_at: s("cluster_created_at"),
            cluster_last_deployed_at: s("cluster_last_deployed_at"),
            cluster_k8s_version: s("cluster_k8s_version"),
            mode: s("mode"),
            is_production: b("is_production"),
            current_status: s("current_status"),
            has_karpenter: b("has_karpenter"),
            has_pending_update: b("has_pending_update"),
            has_metrics_feature: b("has_metrics_feature"),
        }
    }

    /// Reflection based lookup of the Go struct field used by the filters (`FieldByName`).
    fn field(&self, name: &str) -> String {
        match name {
            "OrganizationId" => self.organization_id.clone(),
            "OrganizationName" => self.organization_name.clone(),
            "OrganizationPlan" => self.organization_plan.clone(),
            "ClusterId" => self.cluster_id.clone(),
            "ClusterName" => self.cluster_name.clone(),
            "ClusterType" => self.cluster_type.clone(),
            "ClusterK8sVersion" => self.cluster_k8s_version.clone(),
            "CurrentStatus" => self.current_status.clone(),
            "Mode" => self.mode.clone(),
            "IsProduction" => format_bool(self.is_production),
            "HasKarpenter" => format_bool(self.has_karpenter),
            "HasPendingUpdate" => format_bool(self.has_pending_update),
            "HasMetricsFeature" => format_bool(self.has_metrics_feature),
            _ => String::new(),
        }
    }
}

/// `PrintClustersTable`.
pub fn print_clusters_table(clusters: &[ClusterDetails]) {
    println("");
    let data: Vec<Vec<String>> = clusters
        .iter()
        .map(|c| {
            vec![
                c.organization_id.clone(),
                c.organization_name.clone(),
                c.organization_plan.clone(),
                c.cluster_id.clone(),
                c.cluster_name.clone(),
                c.cluster_type.clone(),
                c.cluster_k8s_version.clone(),
                c.mode.clone(),
                format_bool(c.is_production),
                c.current_status.clone(),
                format_bool(c.has_karpenter),
                format_bool(c.has_metrics_feature),
                c.cluster_created_at.clone(),
                c.cluster_last_deployed_at.clone(),
                format_bool(c.has_pending_update),
            ]
        })
        .collect();
    qovery_log::print_table(
        &[
            "OrganizationId",
            "OrganizationName",
            "OrganizationPlan",
            "ClusterId",
            "ClusterName",
            "ClusterType",
            "ClusterK8sVersion",
            "Mode",
            "IsProduction",
            "CurrentStatus",
            "HasKarpenter",
            "HasMetricsFeature",
            "ClusterCreatedAt",
            "ClusterLastDeployedAt",
            "HasPendingUpdate",
        ],
        &data,
    );
}

/// `allowedFilterProperties` (Go map: its iteration order, used in the error message, is random).
const ALLOWED_FILTER_PROPERTIES: &[&str] = &[
    "OrganizationId",
    "OrganizationName",
    "OrganizationPlan",
    "ClusterId",
    "ClusterName",
    "ClusterType",
    "ClusterK8sVersion",
    "CurrentStatus",
    "Mode",
    "IsProduction",
    "HasKarpenter",
    "HasPendingUpdate",
    "HasMetricsFeature",
];

/// `AdminClusterListServiceImpl`.
pub struct ListService {
    filters: BTreeMap<String, String>,
}

impl ListService {
    /// `NewAdminClusterListServiceImpl`.
    pub fn new(filters: BTreeMap<String, String>) -> Result<ListService, String> {
        for key in filters.keys() {
            if !ALLOWED_FILTER_PROPERTIES.contains(&key.as_str()) {
                return Err(format!(
                    "Filter property '{key}' not available: valid values are: {}",
                    ALLOWED_FILTER_PROPERTIES.join(", ")
                ));
            }
        }
        Ok(ListService { filters })
    }

    /// `SelectClusters`.
    pub fn select_clusters(&self) -> Result<Vec<ClusterDetails>, String> {
        let fetched = fetch_clusters_eligible_to_update()?;
        Ok(filter_by_predicates(&fetched, &self.filters))
    }
}

fn fetch_clusters_eligible_to_update() -> Result<Vec<ClusterDetails>, String> {
    let auth = authorization()?;
    let res = admin_request(
        Method::GET,
        &format!("{}/listClustersEligibleToUpdate", admin_url()),
        &auth,
        None,
    )?;
    if res.status != 200 {
        return Err(format!(
            "cannot fetch clusters (status_code={})",
            res.status
        ));
    }
    let v: Value = serde_json::from_slice(&res.body).map_err(|e| e.to_string())?;
    Ok(go_field(&v, "Results")
        .and_then(|r| r.as_array())
        .map(|a| a.iter().map(ClusterDetails::from_json).collect())
        .unwrap_or_default())
}

pub fn filter_by_predicates(
    clusters: &[ClusterDetails],
    filters: &BTreeMap<String, String>,
) -> Vec<ClusterDetails> {
    clusters
        .iter()
        .filter(|c| {
            filters
                .iter()
                .all(|(property, value)| value.split(',').any(|v| v == c.field(property)))
        })
        .cloned()
        .collect()
}

fn run_list(ctx: &Ctx) {
    admin_url();
    let service = ListService::new(ctx.string_map("filters"))
        .unwrap_or_else(|e| qovery_core::exit_with_error(e));
    let clusters = service
        .select_clusters()
        .unwrap_or_else(|e| qovery_core::exit_with_error(e));
    println(format!("Found {} clusters", clusters.len()));
    print_clusters_table(&clusters);
}

const TIMEOUT_USAGE: &str = "Maximum time to wait for each cluster deployment, from its start: 45m0s by default for a dry run, 1h30m0s with --disable-dry-run. A value set applies to both modes; a long upgrade may need more";
const MAX_DURATION_USAGE: &str = "Maximum time for the whole run, 0 for none: 1h10m0s by default for an unattended dry run (--no-confirm without --disable-dry-run or --new-k8s-version), none otherwise. Clusters not started by then are not started";

const DRY_RUN_TIMEOUT: Duration = Duration::from_secs(45 * 60);
const DEPLOYMENT_TIMEOUT: Duration = Duration::from_secs(90 * 60);
const UNATTENDED_DRY_RUN_MAX_DURATION: Duration = Duration::from_secs(70 * 60);
/// Bound of each status and history read, shortened to the budget left.
const READ_TIMEOUT: Duration = Duration::from_secs(30);

/// `ClusterDeployDeadlines`: the timeout of each cluster and the budget of the whole run (zero for none) in effect,
/// from the flags set (`None` when not set). The budget is on by default only for an unattended dry run.
fn deadlines(
    timeout_nanos: Option<i64>,
    max_duration_nanos: Option<i64>,
    dry_run_disabled: bool,
    upgrade: bool,
    no_confirm: bool,
) -> Result<(Duration, Duration), String> {
    let timeout = match timeout_nanos {
        None if dry_run_disabled => DEPLOYMENT_TIMEOUT,
        None => DRY_RUN_TIMEOUT,
        Some(n) if n <= 0 => {
            return Err(format!(
                "--timeout must be positive, got {}",
                duration_string_nanos(n)
            ));
        }
        Some(n) => Duration::from_nanos(n as u64),
    };
    let max_duration = match max_duration_nanos {
        None if no_confirm && !dry_run_disabled && !upgrade => UNATTENDED_DRY_RUN_MAX_DURATION,
        None => Duration::ZERO,
        Some(n) if n < 0 => {
            return Err(format!(
                "--max-duration must not be negative, got {}",
                duration_string_nanos(n)
            ));
        }
        Some(n) => Duration::from_nanos(n as u64),
    };
    Ok((timeout, max_duration))
}

/// `AdminClusterBatchDeployServiceImpl`.
struct DeployService {
    dry_run_disabled: bool,
    parallel_run: i64,
    refresh_delay: i64,
    complete_batch_before_continue: bool,
    upgrade_cluster_new_k8s_version: Option<String>,
    timeout: Duration,
    /// Zero for none.
    max_duration: Duration,
}

impl DeployService {
    #[allow(clippy::too_many_arguments)]
    fn new(
        dry_run: bool,
        parallel_run: i64,
        refresh_delay: i64,
        execution_mode: &str,
        new_k8s_version: &str,
        no_confirm: bool,
        timeout: Duration,
        max_duration: Duration,
    ) -> Result<DeployService, String> {
        let parallel_run = parallel_run.max(1);
        if parallel_run > 20 && !no_confirm {
            println("");
            println(format!(
                "Please increase the cluster engine autoscaler to {parallel_run}, then type 'yes' to continue"
            ));
            if !validate("autoscaler-increase") {
                println("Exiting");
                return Err("exit on autoscaler validation failed".to_string());
            }
            println("");
        }
        let upgrade = (!new_k8s_version.is_empty()).then(|| new_k8s_version.to_string());
        Ok(DeployService {
            dry_run_disabled: dry_run,
            parallel_run,
            refresh_delay,
            complete_batch_before_continue: execution_mode != "on-the-fly" || upgrade.is_some(),
            upgrade_cluster_new_k8s_version: upgrade,
            timeout,
            max_duration,
        })
    }

    fn print_parameters(&self) {
        println("-------------------------------------------");
        println(format!("- DryRunDisabled: {}", self.dry_run_disabled));
        println(format!("- ParallelRun: {}", self.parallel_run));
        println(format!("- RefreshDelay: {} seconds", self.refresh_delay));
        println(format!(
            "- BatchMode: {}",
            self.complete_batch_before_continue
        ));
        match &self.upgrade_cluster_new_k8s_version {
            Some(v) => println(format!("- UpgradeMode: true (NewK8sVersion = {v})")),
            None => println("- UpgradeMode: false"),
        }
        println(format!("- Timeout: {}", duration_string(self.timeout)));
        if self.max_duration.is_zero() {
            println("- MaxDuration: off");
        } else {
            println(format!(
                "- MaxDuration: {}",
                duration_string(self.max_duration)
            ));
        }
        println("-------------------------------------------");
    }

    fn deploy(&self, clusters: &[ClusterDetails]) -> Result<DeployResult, String> {
        self.deploy_with(clusters, &mut Api::default(), &SystemClock)
    }

    fn deploy_with(
        &self,
        clusters: &[ClusterDetails],
        api: &mut dyn DeployApi,
        clock: &dyn Clock,
    ) -> Result<DeployResult, String> {
        if !self.dry_run_disabled {
            println(
                "dry-run-disabled is false: trigger cluster deployment dry-run mode (no changes will be made)",
            );
        }
        if self.upgrade_cluster_new_k8s_version.is_some() && !self.dry_run_disabled {
            println("dry-run-disabled is false: skip cluster upgrade");
            let mut result = DeployResult::default();
            for cluster in clusters {
                let mut cluster = cluster.clone();
                cluster.current_status = "UPGRADE_SKIPPED".to_string();
                result.without_result.push(cluster);
            }
            println("No more deployment to process");
            return Ok(result);
        }

        let mut run = Run {
            service: self,
            api,
            clock,
            started_at: clock.now(),
            triggered_by: String::new(),
            following: Vec::new(),
            result: DeployResult::default(),
        };
        let mut next = 0;
        loop {
            if run.budget_reached() {
                run.end_at_budget(&clusters[next..]);
                break;
            }
            run.api.refresh()?;

            let timed_out = run.timed_out_count();
            let free_slots = self.parallel_run - run.following.len() as i64;
            let mut start_clusters = next < clusters.len() && free_slots > 0;
            // in 'batch' mode, the next batch waits for the clusters still within their deadline
            if self.complete_batch_before_continue && next > 0 {
                if run.following.len() > timed_out {
                    start_clusters = false;
                } else if start_clusters {
                    if timed_out > 0 {
                        println(format!(
                            "Timed out and still running server-side: {timed_out}, each keeping its slot"
                        ));
                    }
                    println(format!(
                        "Do you want to continue next batch of {} deployments ?",
                        self.parallel_run
                    ));
                    if !validate("deploy") {
                        println("Exiting");
                        return Err("user stopped the command after batch terminated".to_string());
                    }
                }
            }
            if next < clusters.len() && free_slots <= 0 && timed_out == run.following.len() {
                println("Every slot is held by a timed-out cluster: waiting for one to end");
            }

            if start_clusters {
                let mut tried = 0;
                while tried < free_slots && next < clusters.len() {
                    if !run.start(&clusters[next])? {
                        break;
                    }
                    next += 1;
                    tried += 1;
                }
                if run.budget_reached() {
                    continue;
                }
            }

            println(format!(
                "Checking clusters' status in {} seconds",
                self.refresh_delay
            ));
            clock.sleep(run.within_budget(Duration::from_secs(self.refresh_delay.max(0) as u64)));

            let mut still_following = Vec::new();
            for mut follow in std::mem::take(&mut run.following) {
                if run.budget_reached() || !run.check(&mut follow)? {
                    still_following.push(follow);
                }
            }
            run.following = still_following;

            // a timed-out cluster is never waited for once nothing is left to start
            if next == clusters.len() && run.timed_out_count() == run.following.len() {
                break;
            }
        }
        for mut follow in std::mem::take(&mut run.following) {
            follow.cluster.current_status = "TIMED_OUT".to_string();
            run.result.without_result.push(follow.cluster);
        }
        println("No more deployment to process");
        Ok(run.result)
    }
}

/// `ClusterBatchDeployResult`.
#[derive(Default)]
struct DeployResult {
    processed: Vec<ClusterDetails>,
    pending: Vec<ClusterDetails>,
    /// Tried, but whose deployment end is unknown: refused, not confirmed, not started, timed out, or unavailable.
    without_result: Vec<ClusterDetails>,
}

/// How the request that starts a cluster deployment or upgrade ended.
#[derive(Debug, Clone, PartialEq)]
enum Start {
    /// The deployment id of the response, empty when it has none.
    Started(String),
    /// The API refused it with a 4xx: nothing runs.
    Refused(String),
    /// No answer (network error, timeout) or a 5xx: the deployment may run server-side.
    Unconfirmed(String),
}

impl Start {
    /// `startNotAccepted`: a non-200 answer to the start. A 5xx may come from a gateway in front of a deployment
    /// q-core started.
    fn not_accepted(status: u16, err: String) -> Start {
        if status >= 500 {
            Start::Unconfirmed(err)
        } else {
            Start::Refused(err)
        }
    }
}

const START_TIMEOUT: Duration = Duration::from_secs(60);

/// The time of a deploy run: the system clock, or a fake one in the tests.
trait Clock {
    fn now(&self) -> Instant;
    fn sleep(&self, d: Duration);
}

struct SystemClock;

impl Clock for SystemClock {
    fn now(&self) -> Instant {
        Instant::now()
    }
    fn sleep(&self, d: Duration) {
        if !d.is_zero() {
            std::thread::sleep(d);
        }
    }
}

/// The requests of a deploy run: the API, or a fake in the tests. Each outer error is a failure to get an access
/// token, which ends the command.
trait DeployApi {
    /// `getQoveryClient`, at each round of the loop.
    fn refresh(&mut self) -> Result<(), String>;
    fn status(
        &mut self,
        cluster: &ClusterDetails,
        timeout: Duration,
    ) -> Result<Result<String, String>, String>;
    fn history(
        &mut self,
        cluster: &ClusterDetails,
        timeout: Duration,
    ) -> Result<Result<History, HistoryError>, String>;
    fn deploy(&mut self, cluster_id: &str, dry_run_disabled: bool) -> Result<Start, String>;
    fn upgrade(&mut self, cluster_id: &str) -> Result<Start, String>;
}

#[derive(Default)]
struct Api {
    client: Option<qovery_api::Client>,
}

impl Api {
    /// The client of the round, fetched when no round fetched one yet.
    fn client(&mut self) -> Result<&mut qovery_api::Client, String> {
        let client = match self.client.take() {
            Some(client) => client,
            None => qovery_core::client::get_client()?,
        };
        Ok(self.client.insert(client))
    }
}

impl DeployApi for Api {
    fn refresh(&mut self) -> Result<(), String> {
        self.client = Some(qovery_core::client::get_client()?);
        Ok(())
    }
    fn status(
        &mut self,
        cluster: &ClusterDetails,
        timeout: Duration,
    ) -> Result<Result<String, String>, String> {
        cluster_status(self.client()?, cluster, timeout)
    }
    fn history(
        &mut self,
        cluster: &ClusterDetails,
        timeout: Duration,
    ) -> Result<Result<History, HistoryError>, String> {
        cluster_history(self.client()?, cluster, timeout)
    }
    fn deploy(&mut self, cluster_id: &str, dry_run_disabled: bool) -> Result<Start, String> {
        deploy_cluster(cluster_id, dry_run_disabled)
    }
    fn upgrade(&mut self, cluster_id: &str) -> Result<Start, String> {
        upgrade_cluster(self.client()?, cluster_id)
    }
}

/// One row of a cluster's deployment history, read leniently: an unknown enum value or a missing field is kept as an
/// empty value, never a failed read.
#[derive(Debug, Clone, Default, PartialEq)]
struct Row {
    deployment_id: String,
    status: String,
    action_status: String,
    trigger_action: String,
    is_dry_run: bool,
    /// `None` when absent or not RFC 3339.
    created_at: Option<DateTime<Utc>>,
    triggered_by: Option<String>,
}

#[derive(Debug, Clone, Default)]
struct History {
    rows: Vec<Row>,
    /// The Date header of the response.
    server_time: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq)]
enum HistoryError {
    /// A 403 or a 404 (its status line): the followed deployment can't be read anymore.
    Gone(String),
    Failed(String),
}

impl std::fmt::Display for HistoryError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            HistoryError::Gone(status) => write!(f, "unexpected status {status}"),
            HistoryError::Failed(e) => f.write_str(e),
        }
    }
}

/// `readClusterDeploymentHistory`: the newest rows of the cluster's deployment history, wrapped in
/// `RetryQoveryClientApiRequestOnUnauthorized`. The outer error is a failure to get a new access token.
fn cluster_history(
    client: &mut qovery_api::Client,
    cluster: &ClusterDetails,
    timeout: Duration,
) -> Result<Result<History, HistoryError>, String> {
    let url = format!(
        "{}/organization/{}/cluster/{}/deploymentHistoryV2?pageSize=10",
        client.base_url(),
        cluster.organization_id,
        cluster.cluster_id
    );
    let mut token_error = None;
    let res =
        qovery_cmd_auth::service::retry_qovery_client_api_request_on_unauthorized(|refetch| {
            if refetch {
                *client = qovery_core::client::get_client().map_err(|e| {
                    token_error = Some(e.clone());
                    qovery_api::ApiError::new(e)
                })?;
            }
            get_history(&url, client.authorization(), timeout)
        });
    if let Some(e) = token_error {
        return Err(e);
    }
    let res = match res {
        Ok(res) => res,
        Err(e) => return Ok(Err(HistoryError::Failed(e.to_string()))),
    };
    Ok(match res.status {
        403 | 404 => Err(HistoryError::Gone(qovery_api::status_line(res.status))),
        200 => decode_history(&res.body)
            .map(|rows| History {
                rows,
                server_time: res.server_time,
            })
            .map_err(HistoryError::Failed),
        status => Err(HistoryError::Failed(format!(
            "unexpected status {}",
            qovery_api::status_line(status)
        ))),
    })
}

struct HistoryResponse {
    status: u16,
    server_time: Option<DateTime<Utc>>,
    body: Vec<u8>,
}

/// The history request, bounded by a Go context deadline. A 401 is an error, for the sign-in and retry.
fn get_history(
    url: &str,
    authorization: &str,
    timeout: Duration,
) -> Result<HistoryResponse, qovery_api::ApiError> {
    if timeout.is_zero() {
        return Err(qovery_api::ApiError::new(format!(
            "Get {}: context deadline exceeded",
            qovery_log::gofmt::quote(url)
        )));
    }
    let http = qovery_api::http_client_builder()
        .timeout(timeout)
        .build()
        .map_err(|e| qovery_api::ApiError::new(e.to_string()))?;
    let user_agent = format!("CLI {}", qovery_core::version::VERSION);
    let mut res = http
        .get(url)
        .header("Authorization", authorization)
        .header("User-Agent", user_agent)
        .header("Accept", "application/json")
        .send()
        .map_err(|e| {
            qovery_api::ApiError::new(crate::common::go_transport_error(
                &Method::GET,
                url,
                &e,
                true,
            ))
        })?;
    let status = res.status().as_u16();
    let server_time = res
        .headers()
        .get("date")
        .and_then(|v| v.to_str().ok())
        .and_then(|v| DateTime::parse_from_rfc2822(v).ok())
        .map(|t| t.with_timezone(&Utc));
    // Go reads the body with `body, _ := io.ReadAll(res.Body)`
    let mut body = Vec::new();
    let _ = std::io::Read::read_to_end(&mut res, &mut body);
    if status == 401 {
        return Err(qovery_api::ApiError {
            status: Some(401),
            message: format!("unexpected status {}", qovery_api::status_line(401)),
            body: String::from_utf8_lossy(&body).to_string(),
        });
    }
    Ok(HistoryResponse {
        status,
        server_time,
        body,
    })
}

/// `decodeClusterDeploymentHistory` (a Go `map[string]any`: an object or `null`).
fn decode_history(body: &[u8]) -> Result<Vec<Row>, String> {
    let not_an_object = || "the deployment history is not a JSON object".to_string();
    let page: Value = serde_json::from_slice(body).map_err(|_| not_an_object())?;
    if !page.is_object() && !page.is_null() {
        return Err(not_an_object());
    }
    let text = |object: Option<&Value>, key: &str| {
        object
            .and_then(|o| o.get(key))
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_string()
    };
    let rows = page
        .get("results")
        .and_then(Value::as_array)
        .map(|results| {
            results
                .iter()
                .map(|entry| {
                    let auditing_data = entry.get("auditing_data");
                    Row {
                        deployment_id: text(entry.get("identifier"), "deployment_id"),
                        status: text(Some(entry), "status"),
                        action_status: text(Some(entry), "action_status"),
                        trigger_action: text(Some(entry), "trigger_action"),
                        is_dry_run: entry
                            .get("is_dry_run")
                            .and_then(Value::as_bool)
                            .unwrap_or(false),
                        created_at: auditing_data
                            .and_then(|a| a.get("created_at"))
                            .and_then(Value::as_str)
                            .and_then(|t| DateTime::parse_from_rfc3339(t).ok())
                            .map(|t| t.with_timezone(&Utc)),
                        triggered_by: auditing_data
                            .and_then(|a| a.get("triggered_by"))
                            .and_then(Value::as_str)
                            .map(str::to_string),
                    }
                })
                .collect()
        })
        .unwrap_or_default();
    Ok(rows)
}

/// `clusterDeploymentEnd`: the status a row's action_status ends the cluster with, `None` while the deployment still
/// runs (unknown values included).
fn deployment_end(action_status: &str) -> Option<&'static str> {
    match action_status {
        "SUCCESS" => Some("DEPLOYED"),
        "ERROR" => Some("DEPLOYMENT_ERROR"),
        "CANCELED" => Some("CANCELED"),
        "NEVER" => Some("RESULT_UNAVAILABLE"),
        _ => None,
    }
}

/// `newestClusterDeployment`: the row created last (the first one on a tie).
fn newest_row(rows: &[Row]) -> Option<&Row> {
    let mut newest: Option<&Row> = None;
    for row in rows {
        if newest.is_none_or(|n| row.created_at > n.created_at) {
            newest = Some(row);
        }
    }
    newest
}

/// The cluster's history as read just before the start.
#[derive(Debug, Clone, Default)]
struct Baseline {
    newest: Option<Row>,
    /// The Date header of that read.
    server_time: Option<DateTime<Utc>>,
}

/// `isOwnNewClusterDeployment`: whether a row is the deployment a start with no deployment id created: a new DEPLOY
/// row of the mode, triggered by this run's user when known (`own_triggered_by` empty while unknown).
fn is_own_new_deployment(
    row: &Row,
    baseline: &Baseline,
    posted_at: DateTime<Utc>,
    dry_run: bool,
    own_triggered_by: &str,
) -> bool {
    if row.deployment_id.is_empty()
        || baseline
            .newest
            .as_ref()
            .is_some_and(|newest| row.deployment_id == newest.deployment_id)
    {
        return false;
    }
    let Some(created_at) = row.created_at else {
        return false;
    };
    match baseline.server_time {
        Some(server_time) => {
            if created_at < server_time {
                return false;
            }
        }
        None => {
            if baseline
                .newest
                .as_ref()
                .is_some_and(|newest| row.created_at <= newest.created_at)
            {
                return false;
            }
            if created_at < posted_at - TimeDelta::minutes(1) {
                return false;
            }
        }
    }
    if row.trigger_action != "DEPLOY" || row.is_dry_run != dry_run {
        return false;
    }
    own_triggered_by.is_empty()
        || row
            .triggered_by
            .as_deref()
            .is_none_or(|by| by == own_triggered_by)
}

/// `findOwnNewClusterDeployment`: the oldest row [`is_own_new_deployment`] accepts.
fn find_own_new_deployment<'r>(
    rows: &'r [Row],
    baseline: &Baseline,
    posted_at: DateTime<Utc>,
    dry_run: bool,
    own_triggered_by: &str,
) -> Option<&'r Row> {
    let mut oldest: Option<&Row> = None;
    for row in rows {
        if !is_own_new_deployment(row, baseline, posted_at, dry_run, own_triggered_by) {
            continue;
        }
        if oldest.is_none_or(|o| row.created_at < o.created_at) {
            oldest = Some(row);
        }
    }
    oldest
}

/// The state of one deploy run (`clusterDeployRun`).
struct Run<'a> {
    service: &'a DeployService,
    api: &'a mut dyn DeployApi,
    clock: &'a dyn Clock,
    started_at: Instant,
    /// The user q-core records for this run's deployments, learnt from the first row whose id came from a start.
    triggered_by: String,
    /// Clusters started and not ended, in trigger order.
    following: Vec<Follow>,
    result: DeployResult,
}

/// A started cluster whose deployment is followed in its deployment history (`clusterFollow`).
struct Follow {
    cluster: ClusterDetails,
    /// Empty until known.
    deployment_id: String,
    /// The start response gave the deployment id.
    id_from_start: bool,
    /// Why the start gave no deployment id.
    start_error: String,
    /// A start with no id that may have run unknown to the command; otherwise, a start answered with no id.
    start_unconfirmed: bool,
    baseline: Baseline,
    posted_at: DateTime<Utc>,
    deadline: Instant,
    timed_out: bool,
    /// Successful history reads in a row without the followed or a matching row.
    missed_reads: u32,
    last_action_status: String,
}

impl Follow {
    fn deployment_name(&self) -> String {
        if self.deployment_id.is_empty() {
            "its deployment".to_string()
        } else {
            format!("deployment {}", self.deployment_id)
        }
    }
}

fn log_prefix(cluster: &ClusterDetails) -> String {
    format!(
        "[Organization '{}' - Cluster '{}']",
        cluster.organization_name, cluster.cluster_name
    )
}

impl Run<'_> {
    fn budget_reached(&self) -> bool {
        !self.service.max_duration.is_zero()
            && self.clock.now().saturating_duration_since(self.started_at)
                >= self.service.max_duration
    }

    /// `withinBudget`: `d` shortened to the budget left.
    fn within_budget(&self, d: Duration) -> Duration {
        if self.service.max_duration.is_zero() {
            return d;
        }
        let elapsed = self.clock.now().saturating_duration_since(self.started_at);
        d.min(self.service.max_duration.saturating_sub(elapsed))
    }

    fn timed_out_count(&self) -> usize {
        self.following.iter().filter(|f| f.timed_out).count()
    }

    fn end_without_result(&mut self, mut cluster: ClusterDetails, status: &str, line: &str) {
        println(format!("{} - {line}", log_prefix(&cluster)));
        cluster.current_status = status.to_string();
        self.result.without_result.push(cluster);
    }

    fn end_at_budget(&mut self, not_started: &[ClusterDetails]) {
        let budget = duration_string(self.service.max_duration);
        for mut follow in std::mem::take(&mut self.following) {
            if follow.timed_out {
                follow.cluster.current_status = "TIMED_OUT".to_string();
                self.result.without_result.push(follow.cluster);
                continue;
            }
            let line = format!(
                "Cluster timed out: whole-run budget of {budget} reached, {} still runs server-side, not started again",
                follow.deployment_name()
            );
            self.end_without_result(follow.cluster, "TIMED_OUT", &line);
        }
        for cluster in not_started {
            self.end_without_result(
                cluster.clone(),
                "NOT_STARTED",
                &format!("Not started: whole-run budget of {budget} reached"),
            );
        }
    }

    /// Starts a cluster deployment when the cluster is not busy. `false` when the budget ran out first: the cluster is
    /// left to the not-started ones. The error is a failure to get an access token.
    fn start(&mut self, cluster: &ClusterDetails) -> Result<bool, String> {
        let service = self.service;
        let prefix = log_prefix(cluster);
        if self.budget_reached() {
            return Ok(false);
        }
        let timeout = self.within_budget(READ_TIMEOUT);
        match self.api.status(cluster, timeout)? {
            Err(e) => {
                self.end_without_result(
                    cluster.clone(),
                    "NOT_STARTED",
                    &format!("Not started: cannot read the cluster status: {e}"),
                );
                return Ok(true);
            }
            Ok(status) if !is_terminal_cluster_state(&status) => {
                println(format!(
                    "{prefix} - Cluster's state is '{status}' (not a terminal state), sending it to waiting queue to be processed later"
                ));
                self.result.pending.push(cluster.clone());
                return Ok(true);
            }
            Ok(_) => {}
        }

        if self.budget_reached() {
            return Ok(false);
        }
        let timeout = self.within_budget(READ_TIMEOUT);
        let history = match self.api.history(cluster, timeout)? {
            Ok(history) => history,
            Err(e) => {
                self.end_without_result(
                    cluster.clone(),
                    "NOT_STARTED",
                    &format!("Not started: cannot read the deployment history: {e}"),
                );
                return Ok(true);
            }
        };
        // a run still in the history, a dry run in particular, may not show in the cluster status
        let newest = newest_row(&history.rows).cloned();
        if let Some(newest) = &newest
            && deployment_end(&newest.action_status).is_none()
        {
            let state = if newest.status.is_empty() {
                &newest.action_status
            } else {
                &newest.status
            };
            println(format!(
                "{prefix} - Cluster's state is '{state}' (not a terminal state), sending it to waiting queue to be processed later"
            ));
            self.result.pending.push(cluster.clone());
            return Ok(true);
        }

        if self.budget_reached() {
            return Ok(false);
        }
        println(format!(
            "{prefix} - Starting deployment - https://console.qovery.com/organization/{}/cluster/{}/cluster-logs",
            cluster.organization_id, cluster.cluster_id
        ));
        let started = self.clock.now();
        let mut follow = Follow {
            cluster: cluster.clone(),
            deployment_id: String::new(),
            id_from_start: false,
            start_error: String::new(),
            start_unconfirmed: false,
            baseline: Baseline {
                newest,
                server_time: history.server_time,
            },
            posted_at: Utc::now(),
            deadline: started + service.timeout,
            timed_out: false,
            missed_reads: 0,
            last_action_status: String::new(),
        };
        let upgrade = service.upgrade_cluster_new_k8s_version.is_some();
        let start = if upgrade {
            self.api.upgrade(&cluster.cluster_id)?
        } else {
            self.api
                .deploy(&cluster.cluster_id, service.dry_run_disabled)?
        };
        match start {
            Start::Refused(e) => {
                println(fatih::red(&format!("{prefix} - Error on deploy: {e} ")));
                let mut cluster = cluster.clone();
                cluster.current_status = "TRIGGER_REFUSED".to_string();
                self.result.without_result.push(cluster);
                return Ok(true);
            }
            Start::Unconfirmed(e) => {
                follow.start_error = e;
                follow.start_unconfirmed = true;
            }
            Start::Started(_) if upgrade => {
                follow.start_error = "the upgrade response has no deployment id and no new deployment of the cluster matches it".to_string();
                follow.start_unconfirmed = true;
            }
            Start::Started(id) if id.is_empty() => {
                follow.start_error = "the start response has no deployment id and no new deployment of the cluster matches it".to_string();
            }
            Start::Started(id) => {
                println(format!("{prefix} - Following deployment {id}"));
                follow.deployment_id = id;
                follow.id_from_start = true;
            }
        }
        follow.cluster.current_status = "DEPLOYING".to_string();
        self.following.push(follow);
        Ok(true)
    }

    /// Reads the cluster's deployment history once and ends the cluster when its deployment ended (`true`). The
    /// deadline is checked after the read, so that a final read wins. The error is a failure to get an access token.
    fn check(&mut self, follow: &mut Follow) -> Result<bool, String> {
        let prefix = log_prefix(&follow.cluster);
        let timeout = self.within_budget(READ_TIMEOUT);
        let read = self.api.history(&follow.cluster, timeout)?;
        match read {
            Err(e @ HistoryError::Gone(_)) if follow.deployment_id.is_empty() => {
                println(format!(
                    "{prefix} - Cannot read the deployment history: {e}"
                ));
                self.end_without_deployment_id(follow);
                return Ok(true);
            }
            Err(e @ HistoryError::Gone(_)) => {
                let line = format!(
                    "No result for {}: cannot read the deployment history: {e}",
                    follow.deployment_name()
                );
                self.end_without_result(follow.cluster.clone(), "RESULT_UNAVAILABLE", &line);
                return Ok(true);
            }
            Err(e) => println(format!(
                "{prefix} - Cannot read the deployment history, trying again at the next check: {e}"
            )),
            Ok(history) => {
                if self.follow(follow, &history.rows) {
                    return Ok(true);
                }
            }
        }
        if !follow.timed_out && self.clock.now() >= follow.deadline {
            follow.timed_out = true;
            println(format!(
                "{prefix} - Cluster timed out after {}: {} still runs server-side, not started again",
                duration_string(self.service.timeout),
                follow.deployment_name()
            ));
        }
        Ok(false)
    }

    /// Ends the cluster by its deployment's row once final (`true`); `false` while the deployment still runs.
    fn follow(&mut self, follow: &mut Follow, rows: &[Row]) -> bool {
        let prefix = log_prefix(&follow.cluster);
        if follow.deployment_id.is_empty() {
            let found = find_own_new_deployment(
                rows,
                &follow.baseline,
                follow.posted_at,
                !self.service.dry_run_disabled,
                &self.triggered_by,
            );
            let Some(found) = found else {
                follow.missed_reads += 1;
                if follow.missed_reads >= 2 {
                    self.end_without_deployment_id(follow);
                    return true;
                }
                return false;
            };
            follow.deployment_id = found.deployment_id.clone();
            follow.missed_reads = 0;
            println(format!(
                "{prefix} - Following deployment {}, found in the deployment history",
                follow.deployment_id
            ));
        }

        let Some(row) = rows
            .iter()
            .find(|r| r.deployment_id == follow.deployment_id)
        else {
            follow.missed_reads += 1;
            if follow.missed_reads >= 2 {
                let line = format!(
                    "No result for {}: it is no longer in the cluster's deployment history",
                    follow.deployment_name()
                );
                self.end_without_result(follow.cluster.clone(), "RESULT_UNAVAILABLE", &line);
                return true;
            }
            return false;
        };
        follow.missed_reads = 0;
        if follow.id_from_start
            && self.triggered_by.is_empty()
            && let Some(by) = &row.triggered_by
        {
            self.triggered_by = by.clone();
        }

        match deployment_end(&row.action_status) {
            None => {
                if row.action_status != follow.last_action_status {
                    follow.last_action_status = row.action_status.clone();
                    println(format!(
                        "{prefix} - Deployment {} is still running (action status '{}')",
                        follow.deployment_id, row.action_status
                    ));
                }
                return false;
            }
            Some(status @ "RESULT_UNAVAILABLE") => {
                let line = format!(
                    "No result for {}: its action status is NEVER",
                    follow.deployment_name()
                );
                self.end_without_result(follow.cluster.clone(), status, &line);
            }
            Some(status) => {
                let mut cluster = follow.cluster.clone();
                cluster.current_status = status.to_string();
                println(cluster_status_color(
                    status,
                    &format!("{prefix} - Cluster deployed with '{status}' status "),
                ));
                self.result.processed.push(cluster);
            }
        }
        true
    }

    /// `endWithoutDeploymentID`: ends a start with no deployment id whose deployment was not found.
    fn end_without_deployment_id(&mut self, follow: &Follow) {
        if follow.start_unconfirmed {
            let line = format!(
                "Start not confirmed: {}; it may run server-side, not started again",
                follow.start_error
            );
            self.end_without_result(follow.cluster.clone(), "START_UNCONFIRMED", &line);
            return;
        }
        let line = format!(
            "No result for {}: {}",
            follow.deployment_name(),
            follow.start_error
        );
        self.end_without_result(follow.cluster.clone(), "RESULT_UNAVAILABLE", &line);
    }
}

pub use qovery_services::is_terminal_cluster_state;

/// `clusterStatusColor(status).Sprintf(text)`: green for success, red for failures, yellow otherwise.
pub fn cluster_status_color(status: &str, text: &str) -> String {
    let attr = if matches!(status, "DEPLOYED" | "READY" | "RESTARTED") {
        fatih::Attr::FgGreen
    } else if status.ends_with("ERROR") || status == "INVALID_CREDENTIALS" {
        fatih::Attr::FgRed
    } else {
        fatih::Attr::FgYellow
    };
    fatih::sprint(&[attr], text)
}

const CLUSTER_STATES: &[&str] = &[
    "BUILDING",
    "BUILD_ERROR",
    "CANCELED",
    "CANCELING",
    "DELETED",
    "DELETE_ERROR",
    "DELETE_QUEUED",
    "DELETING",
    "DEPLOYED",
    "DEPLOYING",
    "DEPLOYMENT_ERROR",
    "DEPLOYMENT_QUEUED",
    "DRY_RUN",
    "QUEUED",
    "READY",
    "STOPPED",
    "STOPPING",
    "STOP_ERROR",
    "STOP_QUEUED",
    "RESTART_QUEUED",
    "RESTARTING",
    "RESTARTED",
    "RESTART_ERROR",
    "INVALID_CREDENTIALS",
];

/// Decode a `qovery.ClusterStatus` like the Go client (required properties, enum validation).
fn decode_cluster_status(body: &[u8]) -> Result<String, String> {
    if body.is_empty() {
        return Ok(String::new());
    }
    let v: Value = serde_json::from_slice(body).map_err(|e| e.to_string())?;
    for p in ["cluster_id", "status", "is_deployed", "reason"] {
        if v.get(p).is_none() {
            return Err(format!("no value given for required property {p}"));
        }
    }
    let status = v["status"].as_str().unwrap_or_default().to_string();
    if !CLUSTER_STATES.contains(&status.as_str()) {
        return Err(format!("{status} is not a valid ClusterStateEnum"));
    }
    let reason = v["reason"].as_str().unwrap_or_default();
    if !matches!(reason, "UNSPECIFIED" | "MAINTENANCE") {
        return Err(format!("{reason} is not a valid DeploymentInfraReason"));
    }
    Ok(status)
}

/// `readClusterStatus`: `GetClusterStatus` wrapped in `RetryQoveryClientApiRequestOnUnauthorized`, each request
/// bounded by `timeout` as Go's context deadline, body read included. The outer error is a failure to get a new
/// access token, which ends the command; the inner one a failed read.
fn cluster_status(
    client: &mut qovery_api::Client,
    cluster: &ClusterDetails,
    timeout: Duration,
) -> Result<Result<String, String>, String> {
    let path = format!(
        "/organization/{}/cluster/{}/status",
        cluster.organization_id, cluster.cluster_id
    );
    if timeout.is_zero() {
        return Ok(Err(format!(
            "Get {}: context deadline exceeded",
            qovery_log::gofmt::quote(&format!("{}{path}", client.base_url()))
        )));
    }
    let mut token_error = None;
    let res =
        qovery_cmd_auth::service::retry_qovery_client_api_request_on_unauthorized(|refetch| {
            if refetch {
                *client = qovery_core::client::get_client().map_err(|e| {
                    token_error = Some(e.clone());
                    qovery_api::ApiError::new(e)
                })?;
            }
            client
                .clone()
                .with_timeout(timeout)?
                .execute(Method::GET, &path, &[], None)
        });
    if let Some(e) = token_error {
        return Err(e);
    }
    let res = match res {
        Ok(res) => res,
        Err(e) => return Ok(Err(e.to_string())),
    };
    let status = match decode_cluster_status(&res.body) {
        Ok(status) => status,
        Err(e) => return Ok(Err(e)),
    };
    if res.status > 200 {
        return Ok(Err(format!("unexpected status {}", res.status_line())));
    }
    if res.body.is_empty() {
        return Ok(Err("empty response body".to_string()));
    }
    Ok(Ok(status))
}

/// `deployCluster`. The error is a failure to get the access token.
fn deploy_cluster(cluster_id: &str, dry_run_disabled: bool) -> Result<Start, String> {
    start_cluster_deployment(
        &format!("{}/cluster/deploy/{}", admin_url(), cluster_id),
        dry_run_disabled,
        START_TIMEOUT,
        authorization,
        || qovery_cmd_auth::service::do_request_user_to_authenticate(false, true),
    )
}

/// `startClusterDeployment`: the deploy request, with one sign-in and retry on a 401.
fn start_cluster_deployment(
    url: &str,
    dry_run_disabled: bool,
    timeout: Duration,
    mut authorization: impl FnMut() -> Result<String, String>,
    request_user_to_authenticate: impl FnOnce(),
) -> Result<Start, String> {
    let body = format!(
        "{{ \"metadata\": {{ \"dry_run_deploy\": {} }} }}",
        !dry_run_disabled
    );
    let mut post = || -> Result<Result<crate::common::HttpResponse, String>, String> {
        let auth = authorization()?;
        Ok(crate::common::http_request(
            Method::POST,
            url,
            &[
                ("Authorization", &auth),
                ("Content-Type", "application/json"),
            ],
            Some(body.clone().into_bytes()),
            Some(timeout),
        ))
    };
    let mut res = post()?;
    if matches!(&res, Ok(r) if r.status == 401) {
        request_user_to_authenticate();
        res = post()?;
    }
    Ok(match res {
        Err(e) => Start::Unconfirmed(e),
        Ok(r) if r.status != 200 => Start::not_accepted(
            r.status,
            format!(
                "could not deploy cluster : {}. {}",
                r.status_line(),
                r.text()
            ),
        ),
        Ok(r) => Start::Started(deployment_id(&r.body)),
    })
}

/// The `id` of a `DeploymentResponse` (Go `json.Unmarshal` into a struct), empty when the body has none.
fn deployment_id(body: &[u8]) -> String {
    serde_json::from_slice::<Value>(body)
        .ok()
        .and_then(|v| {
            go_field(&v, "id")
                .and_then(Value::as_str)
                .map(str::to_string)
        })
        .unwrap_or_default()
}

/// `UpgradeCluster` wrapped in `RetryQoveryClientApiRequestOnUnauthorized`. Its response has no deployment id.
/// The error is a failure to get a new access token.
fn upgrade_cluster(client: &mut qovery_api::Client, cluster_id: &str) -> Result<Start, String> {
    let path = format!("/cluster/{cluster_id}/upgrade");
    let mut token_error = None;
    let res =
        qovery_cmd_auth::service::retry_qovery_client_api_request_on_unauthorized(|refetch| {
            if refetch {
                *client = qovery_core::client::get_client().map_err(|e| {
                    token_error = Some(e.clone());
                    qovery_api::ApiError::new(e)
                })?;
            }
            client.execute(Method::POST, &path, &[], None)
        });
    if let Some(e) = token_error {
        return Err(e);
    }
    Ok(match res {
        Err(e) => match e.status {
            None => Start::Unconfirmed(e.to_string()),
            Some(status) => Start::not_accepted(status, e.to_string()),
        },
        Ok(r) if r.status != 200 => {
            Start::not_accepted(r.status, format!("unexpected status {}", r.status_line()))
        }
        Ok(_) => Start::Started(String::new()),
    })
}

fn run_deploy(ctx: &Ctx) {
    admin_url();
    let set = |name: &str| ctx.changed(name).then(|| ctx.duration_nanos(name));
    let (timeout, max_duration) = deadlines(
        set("timeout"),
        set("max-duration"),
        ctx.bool("disable-dry-run"),
        !ctx.string("new-k8s-version").is_empty(),
        ctx.bool("no-confirm"),
    )
    .unwrap_or_else(|e| qovery_core::exit_with_error(e));
    if let Err(e) = qovery_core::auth::get_access_token(false) {
        qovery_core::exit_with_error(e);
    }
    let mut filters = ctx.string_map("filters");
    filters
        .entry("CurrentStatus".to_string())
        .or_insert_with(|| "DEPLOYED".to_string());
    let no_confirm = ctx.bool("no-confirm");
    let list = ListService::new(filters).unwrap_or_else(|e| qovery_core::exit_with_error(e));
    let deploy = DeployService::new(
        ctx.bool("disable-dry-run"),
        ctx.int("parallel-run"),
        ctx.int("refresh-delay"),
        &ctx.string("execution-mode"),
        &ctx.string("new-k8s-version"),
        no_confirm,
        timeout,
        max_duration,
    )
    .unwrap_or_else(|e| qovery_core::exit_with_error(e));
    if let Err(e) = deploy_clusters_by_batch(&list, &deploy, no_confirm) {
        qovery_core::exit_with_error(e);
    }
}

/// `DeployClustersByBatch`.
fn deploy_clusters_by_batch(
    list: &ListService,
    deploy: &DeployService,
    no_confirm: bool,
) -> Result<(), String> {
    let clusters = list.select_clusters()?;
    println(format!("{} clusters to deploy:", clusters.len()));
    print_clusters_table(&clusters);
    deploy.print_parameters();
    if !no_confirm {
        println("Do you want to continue deploy process ?");
        if !validate("deploy") {
            println("Exiting: Validation failed");
            return Ok(());
        }
    }
    let result = deploy.deploy(&clusters)?;
    if !result.without_result.is_empty() {
        println(format!(
            "{} clusters without a deployment result:",
            result.without_result.len()
        ));
        print_clusters_table(&result.without_result);
    }
    if !result.pending.is_empty() {
        println(format!(
            "{} clusters not triggered because in non-terminal state (queue not implemented yet):",
            result.pending.len()
        ));
        print_clusters_table(&result.pending);
    }
    // Printed even with no row once a cluster was tried: engine's parsers need the title to read the refusals
    if clusters.len() > result.pending.len() {
        println(format!("{} clusters deployed:", clusters.len()));
        print_clusters_table(&result.processed);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn cluster(id: &str, kind: &str, prod: bool) -> ClusterDetails {
        ClusterDetails {
            cluster_id: id.into(),
            cluster_type: kind.into(),
            is_production: prod,
            ..Default::default()
        }
    }

    #[test]
    fn filters_are_or_within_a_key_and_and_between_keys() {
        let clusters = vec![
            cluster("a", "AWS", true),
            cluster("b", "GCP", true),
            cluster("c", "AWS", false),
        ];
        let mut f = BTreeMap::new();
        f.insert("ClusterType".to_string(), "AWS,GCP".to_string());
        f.insert("IsProduction".to_string(), "true".to_string());
        let ids: Vec<String> = filter_by_predicates(&clusters, &f)
            .into_iter()
            .map(|c| c.cluster_id)
            .collect();
        assert_eq!(ids, vec!["a", "b"]);
    }

    #[test]
    fn unknown_filter_is_rejected() {
        let mut f = BTreeMap::new();
        f.insert("Foo".to_string(), "x".to_string());
        assert!(
            ListService::new(f)
                .err()
                .unwrap()
                .starts_with("Filter property 'Foo' not available: valid values are: ")
        );
    }

    /// Answers each request with the next status of `statuses` (the last one repeats) and records each request.
    fn serve_statuses(
        statuses: &'static [u16],
    ) -> (String, std::sync::Arc<std::sync::Mutex<Vec<String>>>) {
        use std::io::{Read, Write};
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!(
            "http://{}/cluster/deploy/c-1",
            listener.local_addr().unwrap()
        );
        let requests = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
        let seen = requests.clone();
        std::thread::spawn(move || {
            for (n, stream) in listener.incoming().enumerate() {
                let mut stream = stream.unwrap();
                let mut buf = [0u8; 4096];
                let read = stream.read(&mut buf).unwrap();
                seen.lock()
                    .unwrap()
                    .push(String::from_utf8_lossy(&buf[..read]).to_string());
                let status = statuses[n.min(statuses.len() - 1)];
                let _ = write!(
                    stream,
                    "HTTP/1.1 {status} X\r\nContent-Length: 4\r\nConnection: close\r\n\r\nbody"
                );
            }
        });
        (url, requests)
    }

    /// The start request with a token that the sign-in renews.
    fn start(url: &str, logins: &mut usize) -> Result<Start, String> {
        let renewed = std::cell::Cell::new(false);
        start_cluster_deployment(
            url,
            false,
            Duration::from_secs(10),
            || {
                let token = if renewed.get() { "renewed" } else { "expired" };
                Ok(format!("Bearer {token}-token"))
            },
            || {
                *logins += 1;
                renewed.set(true);
            },
        )
    }

    #[test]
    fn start_signs_in_again_and_retries_once_on_a_401() {
        let (url, requests) = serve_statuses(&[401, 200]);
        let mut logins = 0;
        assert_eq!(start(&url, &mut logins), Ok(Start::Started(String::new())));
        assert_eq!(logins, 1);
        let requests = requests.lock().unwrap();
        assert_eq!(requests.len(), 2);
        assert!(requests[0].contains("Bearer expired-token"));
        assert!(requests[1].contains("Bearer renewed-token"));
        assert!(requests[1].starts_with("POST /cluster/deploy/c-1 "));
        assert!(requests[1].ends_with("{ \"metadata\": { \"dry_run_deploy\": true } }"));
    }

    #[test]
    fn start_is_refused_on_a_second_401_or_another_error() {
        let (url, requests) = serve_statuses(&[401]);
        let mut logins = 0;
        assert_eq!(
            start(&url, &mut logins),
            Ok(Start::Refused(
                "could not deploy cluster : 401 Unauthorized. body".to_string()
            ))
        );
        assert_eq!((logins, requests.lock().unwrap().len()), (1, 2));

        let (url, requests) = serve_statuses(&[400]);
        assert_eq!(
            start(&url, &mut logins),
            Ok(Start::Refused(
                "could not deploy cluster : 400 Bad Request. body".to_string()
            ))
        );
        assert_eq!((logins, requests.lock().unwrap().len()), (1, 1));

        let (url, requests) = serve_statuses(&[404]);
        assert_eq!(
            start(&url, &mut logins),
            Ok(Start::Refused(
                "could not deploy cluster : 404 Not Found. body".to_string()
            ))
        );
        assert_eq!((logins, requests.lock().unwrap().len()), (1, 1));
    }

    #[test]
    fn start_answered_with_a_5xx_is_unconfirmed_and_never_sent_again() {
        let mut logins = 0;
        for (statuses, line) in [
            (&[500u16], "500 Internal Server Error"),
            (&[502], "502 Bad Gateway"),
            (&[503], "503 Service Unavailable"),
            (&[504], "504 Gateway Timeout"),
        ] {
            let (url, requests) = serve_statuses(statuses);
            assert_eq!(
                start(&url, &mut logins),
                Ok(Start::Unconfirmed(format!(
                    "could not deploy cluster : {line}. body"
                )))
            );
            assert_eq!((logins, requests.lock().unwrap().len()), (0, 1));
        }
    }

    #[test]
    fn start_answered_with_a_5xx_after_the_sign_in_is_unconfirmed() {
        let (url, requests) = serve_statuses(&[401, 502]);
        let mut logins = 0;
        assert_eq!(
            start(&url, &mut logins),
            Ok(Start::Unconfirmed(
                "could not deploy cluster : 502 Bad Gateway. body".to_string()
            ))
        );
        assert_eq!(logins, 1);
        let requests = requests.lock().unwrap();
        assert_eq!(requests.len(), 2);
        assert!(requests[0].contains("Bearer expired-token"));
        assert!(requests[1].contains("Bearer renewed-token"));
    }

    #[test]
    fn start_with_no_answer_is_unconfirmed() {
        let closed = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://{}/cluster/deploy/c-1", closed.local_addr().unwrap());
        drop(closed);
        let mut logins = 0;
        assert_eq!(
            start(&url, &mut logins),
            Ok(Start::Unconfirmed(format!(
                "Post \"{url}\": dial tcp {}: connect: connection refused",
                url.trim_start_matches("http://")
                    .trim_end_matches("/cluster/deploy/c-1")
            )))
        );

        // accepts the connection and never answers
        let silent = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://{}/cluster/deploy/c-1", silent.local_addr().unwrap());
        let started = start_cluster_deployment(
            &url,
            false,
            Duration::from_millis(200),
            || Ok("Bearer token".to_string()),
            || panic!("no sign-in without a 401"),
        );
        assert_eq!(
            started,
            Ok(Start::Unconfirmed(format!(
                "Post \"{url}\": context deadline exceeded (Client.Timeout exceeded while awaiting headers)"
            )))
        );
        drop(silent);
    }

    #[test]
    fn upgrade_with_no_answer_is_unconfirmed() {
        let closed = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = closed.local_addr().unwrap();
        drop(closed);
        let mut client = qovery_api::Client::new("Bearer token", "test", false)
            .with_base_url(&format!("http://{addr}"));

        assert_eq!(
            upgrade_cluster(&mut client, "c-1"),
            Ok(Start::Unconfirmed(format!(
                "Post \"http://{addr}/cluster/c-1/upgrade\": dial tcp {addr}: connect: connection refused"
            )))
        );
    }

    #[test]
    fn upgrade_answered_with_a_5xx_is_unconfirmed_and_with_a_4xx_refused() {
        for (statuses, unconfirmed) in [
            (&[500u16], true),
            (&[502], true),
            (&[503], true),
            (&[504], true),
            (&[400], false),
            (&[404], false),
        ] {
            let (url, requests) = serve_statuses(statuses);
            let base = url.trim_end_matches("/cluster/deploy/c-1");
            let mut client =
                qovery_api::Client::new("Bearer token", "test", false).with_base_url(base);

            let started = upgrade_cluster(&mut client, "c-1").unwrap();

            let err = match (&started, unconfirmed) {
                (Start::Unconfirmed(e), true) | (Start::Refused(e), false) => e,
                _ => panic!("{statuses:?}: {started:?}"),
            };
            assert!(err.contains(&statuses[0].to_string()), "{err}");
            let requests = requests.lock().unwrap();
            assert_eq!(requests.len(), 1);
            assert!(requests[0].starts_with("POST /cluster/c-1/upgrade "));
        }
    }

    #[test]
    fn start_without_a_token_is_a_command_error() {
        let (url, requests) = serve_statuses(&[200]);
        let started = start_cluster_deployment(
            &url,
            false,
            Duration::from_secs(10),
            || Err("no token".to_string()),
            || panic!("no sign-in without a 401"),
        );
        assert_eq!(started, Err("no token".to_string()));
        assert!(requests.lock().unwrap().is_empty());
    }

    #[test]
    fn history_request_errs_on_a_401_for_the_sign_in() {
        let (url, _) = serve_statuses(&[401]);
        let e = get_history(&url, "Bearer token", Duration::from_secs(10))
            .err()
            .unwrap();
        assert_eq!(
            (e.status, e.message),
            (Some(401), "unexpected status 401 Unauthorized".to_string())
        );

        let (url, requests) = serve_statuses(&[200]);
        let res = get_history(&url, "Bearer token", Duration::from_secs(10)).unwrap();
        assert_eq!(
            (res.status, res.server_time, res.body),
            (200, None, b"body".to_vec())
        );
        assert!(requests.lock().unwrap()[0].contains("Bearer token"));

        assert_eq!(
            get_history("http://127.0.0.1:1/x", "Bearer token", Duration::ZERO)
                .err()
                .unwrap()
                .message,
            "Get \"http://127.0.0.1:1/x\": context deadline exceeded"
        );
    }

    fn cluster_c1() -> ClusterDetails {
        ClusterDetails {
            organization_id: "org-1".into(),
            cluster_id: "c-1".into(),
            ..Default::default()
        }
    }

    #[test]
    fn history_read_keeps_the_date_header_as_the_server_time() {
        use std::io::{Read, Write};
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let base_url = format!("http://{}", listener.local_addr().unwrap());
        std::thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            let _ = stream.read(&mut [0u8; 4096]);
            let _ = write!(
                stream,
                "HTTP/1.1 200 OK\r\nDate: Wed, 30 Dec 2026 12:00:30 GMT\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{{}}"
            );
        });
        let mut client =
            qovery_api::Client::new("Bearer token", "test", false).with_base_url(&base_url);
        let history = cluster_history(&mut client, &cluster_c1(), Duration::from_secs(10))
            .unwrap()
            .unwrap();
        assert_eq!(history.server_time, Some(at("2026-12-30T12:00:30Z")));
    }

    #[test]
    fn status_read_runs_out_at_its_timeout_as_a_go_context_deadline() {
        // accepts the connection and never answers
        let silent = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let base_url = format!("http://{}", silent.local_addr().unwrap());
        let mut client =
            qovery_api::Client::new("Bearer token", "test", false).with_base_url(&base_url);
        let expected = format!(
            "Get \"{base_url}/organization/org-1/cluster/c-1/status\": context deadline exceeded"
        );

        let read_started = Instant::now();
        assert_eq!(
            cluster_status(&mut client, &cluster_c1(), Duration::from_millis(200)),
            Ok(Err(expected.clone()))
        );
        let elapsed = read_started.elapsed();
        assert!(
            elapsed < Duration::from_secs(2),
            "the read stops at its 200ms, not after {elapsed:?}"
        );
        assert_eq!(
            cluster_status(&mut client, &cluster_c1(), Duration::ZERO),
            Ok(Err(expected))
        );
        drop(silent);
    }

    #[test]
    fn status_read_whose_body_stalls_runs_out_as_a_go_context_deadline() {
        use std::io::{Read, Write};
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let base_url = format!("http://{}", listener.local_addr().unwrap());
        std::thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            let _ = stream.read(&mut [0u8; 4096]);
            // the headers and the start of the body, then nothing for longer than the read's timeout
            let _ = write!(
                stream,
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 40\r\n\r\n{{\"status\":"
            );
            let _ = stream.flush();
            std::thread::sleep(Duration::from_secs(5));
        });
        let mut client =
            qovery_api::Client::new("Bearer token", "test", false).with_base_url(&base_url);

        let read_started = Instant::now();
        // Go's error is the body read's alone: the context's, with no method and URL
        assert_eq!(
            cluster_status(&mut client, &cluster_c1(), Duration::from_millis(200)),
            Ok(Err("context deadline exceeded".to_string()))
        );
        let elapsed = read_started.elapsed();
        assert!(
            elapsed < Duration::from_secs(2),
            "the read stops at its 200ms, not after {elapsed:?}"
        );
    }

    #[test]
    fn history_read_is_gone_on_a_403_or_a_404_and_failed_on_another_error() {
        let cases: [(&'static [u16], HistoryError); 3] = [
            (&[403], HistoryError::Gone("403 Forbidden".to_string())),
            (&[404], HistoryError::Gone("404 Not Found".to_string())),
            (
                &[500],
                HistoryError::Failed("unexpected status 500 Internal Server Error".to_string()),
            ),
        ];
        for (statuses, expected) in cases {
            let (url, _) = serve_statuses(statuses);
            let mut client = qovery_api::Client::new("Bearer token", "test", false)
                .with_base_url(url.trim_end_matches("/cluster/deploy/c-1"));
            let cluster = ClusterDetails {
                organization_id: "org-1".into(),
                cluster_id: "c-1".into(),
                ..Default::default()
            };
            assert_eq!(
                cluster_history(&mut client, &cluster, Duration::from_secs(10))
                    .unwrap()
                    .err(),
                Some(expected)
            );
        }
    }

    #[test]
    fn deadlines_by_mode() {
        let min = |m: u64| Duration::from_secs(m * 60);
        // (dry run disabled, upgrade, no confirm) -> (timeout, budget) when no flag is set
        for (mode, expected) in [
            ((false, false, false), (min(45), Duration::ZERO)),
            ((false, false, true), (min(45), min(70))),
            ((true, false, true), (min(90), Duration::ZERO)),
            ((true, true, true), (min(90), Duration::ZERO)),
            ((false, true, true), (min(45), Duration::ZERO)),
        ] {
            assert_eq!(
                deadlines(None, None, mode.0, mode.1, mode.2),
                Ok(expected),
                "{mode:?}"
            );
        }
        let nanos = |m: i64| m * 60 * 1_000_000_000;
        assert_eq!(
            deadlines(Some(nanos(1)), Some(nanos(60)), true, false, false),
            Ok((min(1), min(60)))
        );
        assert_eq!(
            deadlines(None, Some(0), false, false, true),
            Ok((min(45), Duration::ZERO))
        );
        assert_eq!(
            deadlines(Some(0), None, false, false, false),
            Err("--timeout must be positive, got 0s".to_string())
        );
        assert_eq!(
            deadlines(None, Some(nanos(-5)), false, false, false),
            Err("--max-duration must not be negative, got -5m0s".to_string())
        );
    }

    #[test]
    fn deployment_end_by_action_status() {
        for (action_status, expected) in [
            ("SUCCESS", Some("DEPLOYED")),
            ("ERROR", Some("DEPLOYMENT_ERROR")),
            ("CANCELED", Some("CANCELED")),
            ("NEVER", Some("RESULT_UNAVAILABLE")),
            ("QUEUED", None),
            ("ONGOING", None),
            ("EXECUTING", None),
            ("CANCELING", None),
            ("SOMETHING_NEW", None),
            ("", None),
        ] {
            assert_eq!(deployment_end(action_status), expected, "{action_status}");
        }
    }

    #[test]
    fn history_is_decoded_leniently() {
        let rows = decode_history(
            br#"{"page":1,"page_size":10,"results":[
                {"identifier":{"deployment_id":"d-1"},"auditing_data":{"created_at":"2026-12-30T10:00:00.123456Z","triggered_by":null},
                 "status":"DEPLOYED","action_status":"SOMETHING_NEW","trigger_action":"SOMETHING_ELSE","is_dry_run":true},
                {"identifier":{"deployment_id":"d-2"},"auditing_data":{"triggered_by":{"name":"x"}},"is_dry_run":"yes"}]}"#,
        )
        .unwrap();
        assert_eq!(
            rows,
            vec![
                Row {
                    deployment_id: "d-1".into(),
                    status: "DEPLOYED".into(),
                    action_status: "SOMETHING_NEW".into(),
                    trigger_action: "SOMETHING_ELSE".into(),
                    is_dry_run: true,
                    created_at: Some(at("2026-12-30T10:00:00.123456Z")),
                    triggered_by: None,
                },
                Row {
                    deployment_id: "d-2".into(),
                    ..Default::default()
                },
            ]
        );
        assert_eq!(decode_history(b"null"), Ok(vec![]));
        for body in [&b""[..], &b"[1]"[..], &b"x"[..]] {
            assert_eq!(
                decode_history(body),
                Err("the deployment history is not a JSON object".to_string())
            );
        }
    }

    #[test]
    fn newest_row_is_the_last_created() {
        let rows = [
            row("d-1", "SUCCESS", "2026-01-01T00:00:00Z"),
            row("d-2", "SUCCESS", "2026-03-01T00:00:00Z"),
            row("d-3", "SUCCESS", "2026-02-01T00:00:00Z"),
        ];
        assert_eq!(newest_row(&rows).unwrap().deployment_id, "d-2");
        assert_eq!(newest_row(&[]), None);
    }

    fn minute(m: u32) -> DateTime<Utc> {
        at(&format!("2026-12-30T12:{m:02}:00Z"))
    }

    #[test]
    fn own_new_deployment() {
        let baseline_row = Row {
            created_at: Some(minute(0)),
            ..row("d-old", "SUCCESS", OLD)
        };
        let baseline = Baseline {
            newest: Some(baseline_row.clone()),
            server_time: Some(minute(10)),
        };
        let own = Row {
            is_dry_run: true,
            created_at: Some(minute(10)),
            ..row("d-new", "ONGOING", OLD)
        };
        let is_own = |r: &Row, b: &Baseline, posted_at: DateTime<Utc>, by: &str| {
            is_own_new_deployment(r, b, posted_at, true, by)
        };

        assert!(is_own(&own, &baseline, minute(10), "user-1"));
        assert!(
            is_own(&own, &baseline, minute(10), ""),
            "triggered_by not learnt yet"
        );
        let without_user = Row {
            triggered_by: None,
            ..own.clone()
        };
        assert!(
            is_own(&without_user, &baseline, minute(10), "user-1"),
            "row with no triggered_by"
        );
        let empty_history = Baseline {
            newest: None,
            server_time: Some(minute(10)),
        };
        assert!(
            is_own(&own, &empty_history, minute(10), "user-1"),
            "empty history before the start"
        );

        let others = [
            (
                "the baseline",
                Row {
                    deployment_id: "d-old".into(),
                    created_at: Some(minute(11)),
                    ..own.clone()
                },
            ),
            (
                "no deployment id",
                Row {
                    deployment_id: String::new(),
                    ..own.clone()
                },
            ),
            (
                "created before the baseline",
                Row {
                    created_at: Some(minute(9)),
                    ..own.clone()
                },
            ),
            (
                "no created_at",
                Row {
                    created_at: None,
                    ..own.clone()
                },
            ),
            (
                "a delete",
                Row {
                    trigger_action: "DELETE".into(),
                    ..own.clone()
                },
            ),
            (
                "a stop",
                Row {
                    trigger_action: "STOP".into(),
                    ..own.clone()
                },
            ),
            (
                "the other mode",
                Row {
                    is_dry_run: false,
                    ..own.clone()
                },
            ),
            (
                "someone else",
                Row {
                    triggered_by: Some("user-2".into()),
                    ..own.clone()
                },
            ),
        ];
        for (name, other) in others {
            assert!(!is_own(&other, &baseline, minute(10), "user-1"), "{name}");
        }

        // with no Date header: newer than the baseline row and no earlier than the start less a minute
        let no_server_time = Baseline {
            newest: Some(baseline_row),
            server_time: None,
        };
        let created = |m: u32| Row {
            created_at: Some(minute(m)),
            ..own.clone()
        };
        assert!(is_own(&own, &no_server_time, minute(10), "user-1"));
        assert!(!is_own(&created(0), &no_server_time, minute(0), "user-1"));
        assert!(!is_own(&created(8), &no_server_time, minute(10), "user-1"));
        assert!(is_own(&created(9), &no_server_time, minute(10), "user-1"));
    }

    #[test]
    fn own_new_deployment_is_the_oldest_match() {
        let created = |id: &str, m: u32| Row {
            created_at: Some(minute(m)),
            ..row(id, "ONGOING", OLD)
        };
        let rows = [
            created("d-3", 13),
            created("d-2", 12),
            Row {
                trigger_action: "STOP".into(),
                ..created("d-stop", 11)
            },
        ];
        let baseline = Baseline {
            newest: None,
            server_time: Some(minute(10)),
        };
        assert_eq!(
            find_own_new_deployment(&rows, &baseline, minute(10), false, "")
                .unwrap()
                .deployment_id,
            "d-2"
        );
        assert_eq!(
            find_own_new_deployment(&rows[2..], &baseline, minute(10), false, ""),
            None
        );
    }

    const OLD: &str = "2026-01-01T00:00:00Z";
    /// After the server time of every history read: a row created after the read before the start.
    const NEW: &str = "2099-01-01T00:00:00Z";
    const SERVER_TIME: &str = "2026-12-30T12:00:00Z";

    fn at(t: &str) -> DateTime<Utc> {
        DateTime::parse_from_rfc3339(t).unwrap().with_timezone(&Utc)
    }

    /// A real deployment (not a dry run) triggered by user-1.
    fn row(id: &str, action_status: &str, created_at: &str) -> Row {
        Row {
            deployment_id: id.into(),
            status: "DEPLOYED".into(),
            action_status: action_status.into(),
            trigger_action: "DEPLOY".into(),
            is_dry_run: false,
            created_at: Some(at(created_at)),
            triggered_by: Some("user-1".into()),
        }
    }

    fn history(rows: Vec<Row>) -> Result<History, HistoryError> {
        Ok(History {
            rows,
            server_time: Some(at(SERVER_TIME)),
        })
    }

    fn baseline() -> Result<History, HistoryError> {
        history(vec![row("d-old", "SUCCESS", OLD)])
    }

    struct FakeClock {
        now: std::cell::Cell<Instant>,
    }

    impl Clock for FakeClock {
        fn now(&self) -> Instant {
            self.now.get()
        }
        fn sleep(&self, d: Duration) {
            self.now.set(self.now.get() + d);
        }
    }

    type Histories = Vec<Result<History, HistoryError>>;

    /// Serves the cluster statuses (always DEPLOYED), each cluster's history reads (`histories` in turn, the last one
    /// repeating) and the starts (`starts`, started with no id when absent). A status read runs out of its time when
    /// `status_hangs`. Records each request, and the timeout of each read.
    #[derive(Default)]
    struct FakeApi {
        histories: BTreeMap<String, Histories>,
        starts: BTreeMap<String, Start>,
        status_hangs: bool,
        reads: BTreeMap<String, usize>,
        requests: Vec<String>,
        status_timeouts: Vec<Duration>,
        history_timeouts: Vec<Duration>,
    }

    impl FakeApi {
        fn new(histories: Vec<(&str, Histories)>, starts: Vec<(&str, Start)>) -> FakeApi {
            FakeApi {
                histories: histories
                    .into_iter()
                    .map(|(c, h)| (c.to_string(), h))
                    .collect(),
                starts: starts
                    .into_iter()
                    .map(|(c, s)| (c.to_string(), s))
                    .collect(),
                ..Default::default()
            }
        }

        fn requests_of(&self, cluster_id: &str) -> Vec<&str> {
            let suffix = format!(" {cluster_id}");
            self.requests
                .iter()
                .filter(|r| r.ends_with(&suffix))
                .map(String::as_str)
                .collect()
        }
    }

    impl DeployApi for FakeApi {
        fn refresh(&mut self) -> Result<(), String> {
            Ok(())
        }
        fn status(
            &mut self,
            cluster: &ClusterDetails,
            timeout: Duration,
        ) -> Result<Result<String, String>, String> {
            self.requests.push(format!("status {}", cluster.cluster_id));
            self.status_timeouts.push(timeout);
            if self.status_hangs {
                return Ok(Err("Get \"x\": context deadline exceeded".to_string()));
            }
            Ok(Ok("DEPLOYED".to_string()))
        }
        fn history(
            &mut self,
            cluster: &ClusterDetails,
            timeout: Duration,
        ) -> Result<Result<History, HistoryError>, String> {
            self.requests
                .push(format!("history {}", cluster.cluster_id));
            self.history_timeouts.push(timeout);
            let bodies = &self.histories[&cluster.cluster_id];
            let read = self.reads.entry(cluster.cluster_id.clone()).or_default();
            let body = bodies[(*read).min(bodies.len() - 1)].clone();
            *read += 1;
            Ok(body)
        }
        fn deploy(&mut self, cluster_id: &str, _dry_run_disabled: bool) -> Result<Start, String> {
            self.requests.push(format!("deploy {cluster_id}"));
            Ok(self
                .starts
                .get(cluster_id)
                .cloned()
                .unwrap_or(Start::Started(String::new())))
        }
        fn upgrade(&mut self, cluster_id: &str) -> Result<Start, String> {
            self.requests.push(format!("upgrade {cluster_id}"));
            Ok(Start::Started(String::new()))
        }
    }

    /// A deployment (not a dry run) checked every 5 minutes.
    fn service(
        parallel_run: i64,
        execution_mode: &str,
        timeout_minutes: u64,
        max_duration_minutes: u64,
    ) -> DeployService {
        DeployService::new(
            true,
            parallel_run,
            300,
            execution_mode,
            "",
            true,
            Duration::from_secs(timeout_minutes * 60),
            Duration::from_secs(max_duration_minutes * 60),
        )
        .unwrap()
    }

    fn upgrade_service(dry_run_disabled: bool) -> DeployService {
        DeployService::new(
            dry_run_disabled,
            1,
            300,
            "batch",
            "1.36",
            true,
            Duration::from_secs(3600),
            Duration::ZERO,
        )
        .unwrap()
    }

    fn deploy(service: &DeployService, api: &mut FakeApi, ids: &[&str]) -> DeployResult {
        let clusters: Vec<ClusterDetails> = ids
            .iter()
            .map(|id| ClusterDetails {
                organization_id: "org-1".into(),
                cluster_id: id.to_string(),
                cluster_name: id.to_string(),
                ..Default::default()
            })
            .collect();
        let clock = FakeClock {
            now: std::cell::Cell::new(Instant::now()),
        };
        service.deploy_with(&clusters, api, &clock).unwrap()
    }

    fn statuses(clusters: &[ClusterDetails]) -> Vec<String> {
        clusters
            .iter()
            .map(|c| format!("{}={}", c.cluster_id, c.current_status))
            .collect()
    }

    fn started(id: &str) -> Start {
        Start::Started(id.to_string())
    }

    fn no_answer() -> Start {
        Start::Unconfirmed("Post \"x\": EOF".to_string())
    }

    #[test]
    fn a_cluster_ends_by_its_row_whatever_its_status() {
        for (action_status, expected) in [
            ("SUCCESS", "DEPLOYED"),
            ("ERROR", "DEPLOYMENT_ERROR"),
            ("CANCELED", "CANCELED"),
        ] {
            let mut api = FakeApi::new(
                vec![(
                    "c-1",
                    vec![
                        baseline(),
                        history(vec![
                            row("d-new", "ONGOING", NEW),
                            row("d-old", "SUCCESS", OLD),
                        ]),
                        history(vec![
                            row("d-new", action_status, NEW),
                            row("d-old", "SUCCESS", OLD),
                        ]),
                    ],
                )],
                vec![("c-1", started("d-new"))],
            );
            let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
            assert_eq!(statuses(&result.processed), vec![format!("c-1={expected}")]);
            assert!(result.without_result.is_empty());
            assert_eq!(
                api.requests_of("c-1"),
                vec![
                    "status c-1",
                    "history c-1",
                    "deploy c-1",
                    "history c-1",
                    "history c-1"
                ],
                "the cluster status is read before the start only"
            );
        }
    }

    #[test]
    fn a_never_run_deployment_has_no_result() {
        let mut api = FakeApi::new(
            vec![(
                "c-1",
                vec![baseline(), history(vec![row("d-new", "NEVER", NEW)])],
            )],
            vec![("c-1", started("d-new"))],
        );
        let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
        assert!(result.processed.is_empty());
        assert_eq!(
            statuses(&result.without_result),
            vec!["c-1=RESULT_UNAVAILABLE"]
        );
    }

    #[test]
    fn a_lost_row_has_no_result() {
        let missing_twice = vec![
            baseline(),
            history(vec![row("d-new", "ONGOING", NEW)]),
            baseline(),
            history(vec![]),
            history(vec![row("d-new", "SUCCESS", NEW)]),
        ];
        let gone = |status: &str| vec![baseline(), Err(HistoryError::Gone(status.to_string()))];
        for histories in [missing_twice, gone("403 Forbidden"), gone("404 Not Found")] {
            let mut api = FakeApi::new(vec![("c-1", histories)], vec![("c-1", started("d-new"))]);
            let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
            assert!(result.processed.is_empty());
            assert_eq!(
                statuses(&result.without_result),
                vec!["c-1=RESULT_UNAVAILABLE"]
            );
        }
    }

    fn someone_elses() -> Vec<Row> {
        vec![
            Row {
                trigger_action: "STOP".into(),
                ..row("d-stop", "ONGOING", NEW)
            },
            Row {
                trigger_action: "DELETE".into(),
                ..row("d-delete", "ONGOING", NEW)
            },
            Row {
                is_dry_run: true,
                ..row("d-dry-run", "ONGOING", NEW)
            },
            row("d-before", "SUCCESS", "2026-06-01T00:00:00Z"),
        ]
    }

    #[test]
    fn a_start_with_no_id_follows_its_own_new_row() {
        let with = |own: Row| {
            let mut rows = vec![own];
            rows.extend(someone_elses());
            history(rows)
        };
        let mut api = FakeApi::new(
            vec![(
                "c-1",
                vec![
                    baseline(),
                    with(row("d-own", "ONGOING", NEW)),
                    with(row("d-own", "ERROR", NEW)),
                ],
            )],
            vec![],
        );
        let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
        assert_eq!(statuses(&result.processed), vec!["c-1=DEPLOYMENT_ERROR"]);

        let mut api = FakeApi::new(
            vec![("c-1", vec![baseline(), history(someone_elses())])],
            vec![],
        );
        let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
        assert!(result.processed.is_empty());
        assert_eq!(
            statuses(&result.without_result),
            vec!["c-1=RESULT_UNAVAILABLE"]
        );
        assert_eq!(
            api.reads["c-1"], 3,
            "the read before the start, then two reads with no matching row"
        );
    }

    #[test]
    fn a_start_with_no_answer_follows_its_own_new_row() {
        let mut api = FakeApi::new(
            vec![(
                "c-1",
                vec![
                    baseline(),
                    history(vec![
                        row("d-own", "ONGOING", NEW),
                        row("d-old", "SUCCESS", OLD),
                    ]),
                    history(vec![
                        row("d-own", "SUCCESS", NEW),
                        row("d-old", "SUCCESS", OLD),
                    ]),
                ],
            )],
            vec![("c-1", no_answer())],
        );
        let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
        assert_eq!(statuses(&result.processed), vec!["c-1=DEPLOYED"]);
        assert!(result.without_result.is_empty());
    }

    #[test]
    fn a_start_answered_with_a_5xx_follows_its_own_new_row_or_is_unconfirmed() {
        let own = history(vec![
            row("d-own", "SUCCESS", NEW),
            row("d-old", "SUCCESS", OLD),
        ]);
        for (after_the_start, expected_processed, expected_without_result, expected_reads) in [
            (own, vec!["c-1=DEPLOYED"], vec![], 2),
            (baseline(), vec![], vec!["c-1=START_UNCONFIRMED"], 3),
        ] {
            let gateway_timeout = Start::not_accepted(
                504,
                "could not deploy cluster : 504 Gateway Timeout. body".to_string(),
            );
            let mut api = FakeApi::new(
                vec![("c-1", vec![baseline(), after_the_start])],
                vec![("c-1", gateway_timeout)],
            );
            let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
            assert_eq!(statuses(&result.processed), expected_processed);
            assert_eq!(statuses(&result.without_result), expected_without_result);
            assert_eq!(api.reads["c-1"], expected_reads);
            assert_eq!(
                api.requests_of("c-1")
                    .iter()
                    .filter(|r| r.starts_with("deploy "))
                    .count(),
                1,
                "the start is never sent again"
            );
        }
    }

    #[test]
    fn a_start_with_no_answer_matches_a_row_by_the_date_of_the_read_before_the_start() {
        // the start is now: with no Date header, a row from a minute before it on would be followed
        for (server_time, row_time, expected_processed, expected_without_result) in [
            (
                "2099-01-02T00:00:00Z",
                NEW,
                vec![],
                vec!["c-1=START_UNCONFIRMED"],
            ),
            (
                "2026-06-01T00:00:00Z",
                "2026-06-01T00:00:00Z",
                vec!["c-1=DEPLOYED"],
                vec![],
            ),
        ] {
            let read = |action_status: &str| {
                Ok(History {
                    rows: vec![
                        row("d-own", action_status, row_time),
                        row("d-old", "SUCCESS", OLD),
                    ],
                    server_time: Some(at(server_time)),
                })
            };
            let before_the_start = Ok(History {
                rows: vec![row("d-old", "SUCCESS", OLD)],
                server_time: Some(at(server_time)),
            });
            let mut api = FakeApi::new(
                vec![(
                    "c-1",
                    vec![before_the_start, read("ONGOING"), read("SUCCESS")],
                )],
                vec![("c-1", no_answer())],
            );
            let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
            assert_eq!(
                statuses(&result.processed),
                expected_processed,
                "{server_time}"
            );
            assert_eq!(
                statuses(&result.without_result),
                expected_without_result,
                "{server_time}"
            );
        }
    }

    #[test]
    fn a_failed_read_is_not_a_miss_for_a_start_with_no_id() {
        let failed = || Err(HistoryError::Failed("unexpected status 500".to_string()));
        let mut api = FakeApi::new(
            vec![(
                "c-1",
                vec![
                    baseline(),
                    failed(),
                    failed(),
                    history(vec![
                        row("d-own", "SUCCESS", NEW),
                        row("d-old", "SUCCESS", OLD),
                    ]),
                ],
            )],
            vec![],
        );
        let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
        assert_eq!(statuses(&result.processed), vec!["c-1=DEPLOYED"]);
        assert!(result.without_result.is_empty());
    }

    #[test]
    fn each_history_read_is_bounded_by_30s_and_by_the_budget_left() {
        let mut api = FakeApi::new(
            vec![(
                "c-1",
                vec![baseline(), history(vec![row("d-1", "ONGOING", NEW)])],
            )],
            vec![("c-1", started("d-1"))],
        );
        let service = DeployService::new(
            true,
            1,
            300,
            "on-the-fly",
            "",
            true,
            Duration::from_secs(3600),
            Duration::from_secs(10 * 60 + 10),
        )
        .unwrap();
        let result = deploy(&service, &mut api, &["c-1"]);
        assert_eq!(statuses(&result.without_result), vec!["c-1=TIMED_OUT"]);
        let s = Duration::from_secs;
        assert_eq!(
            api.history_timeouts,
            vec![s(30), s(30), s(10)],
            "the read before the start and the checks at 5 and 10 minutes, the last one with 10 s of budget left"
        );
    }

    #[test]
    fn a_hung_status_read_before_the_start_ends_at_the_budget() {
        let mut api = FakeApi {
            status_hangs: true,
            ..FakeApi::new(vec![("c-1", vec![baseline()])], vec![])
        };
        let service = DeployService::new(
            true,
            1,
            300,
            "batch",
            "",
            true,
            Duration::from_secs(3600),
            Duration::from_secs(10),
        )
        .unwrap();
        let result = deploy(&service, &mut api, &["c-1"]);
        assert_eq!(statuses(&result.without_result), vec!["c-1=NOT_STARTED"]);
        assert_eq!(api.status_timeouts, vec![Duration::from_secs(10)]);
        assert_eq!(api.requests_of("c-1"), vec!["status c-1"]);
    }

    #[test]
    fn a_start_with_no_answer_never_takes_someone_elses_row() {
        let others = [
            (
                "another user",
                Row {
                    triggered_by: Some("user-2".into()),
                    ..row("d-x", "ONGOING", NEW)
                },
            ),
            (
                "a delete",
                Row {
                    trigger_action: "DELETE".into(),
                    ..row("d-x", "ONGOING", NEW)
                },
            ),
            (
                "a stop",
                Row {
                    trigger_action: "STOP".into(),
                    ..row("d-x", "ONGOING", NEW)
                },
            ),
            (
                "the other mode",
                Row {
                    is_dry_run: true,
                    ..row("d-x", "ONGOING", NEW)
                },
            ),
            (
                "created before the baseline",
                row("d-x", "ONGOING", "2026-06-01T00:00:00Z"),
            ),
            ("no deployment id", row("", "ONGOING", NEW)),
        ];
        for (name, other) in others {
            // c-1's start gives an id: its row teaches the run's user, user-1
            let mut api = FakeApi::new(
                vec![
                    (
                        "c-1",
                        vec![baseline(), history(vec![row("d-1", "SUCCESS", NEW)])],
                    ),
                    (
                        "c-2",
                        vec![
                            baseline(),
                            history(vec![other, row("d-old", "SUCCESS", OLD)]),
                        ],
                    ),
                ],
                vec![("c-1", started("d-1")), ("c-2", no_answer())],
            );
            let result = deploy(&service(2, "batch", 60, 0), &mut api, &["c-1", "c-2"]);
            assert_eq!(statuses(&result.processed), vec!["c-1=DEPLOYED"], "{name}");
            assert_eq!(
                statuses(&result.without_result),
                vec!["c-2=START_UNCONFIRMED"],
                "{name}"
            );
        }
    }

    #[test]
    fn a_start_with_no_id_matches_only_rows_of_the_user_learnt_from_a_start_with_an_id() {
        let another_users = Row {
            triggered_by: Some("user-2".into()),
            ..row("d-2", "ONGOING", NEW)
        };
        let mut api = FakeApi::new(
            vec![
                (
                    "c-1",
                    vec![baseline(), history(vec![row("d-1", "ONGOING", NEW)])],
                ),
                ("c-2", vec![baseline(), history(vec![another_users])]),
            ],
            vec![("c-1", started("d-1"))],
        );
        let result = deploy(&service(2, "on-the-fly", 20, 0), &mut api, &["c-1", "c-2"]);
        assert_eq!(
            statuses(&result.without_result),
            vec!["c-2=RESULT_UNAVAILABLE", "c-1=TIMED_OUT"]
        );
    }

    #[test]
    fn a_real_upgrade_follows_its_own_new_row() {
        let upgrade_row = Row {
            triggered_by: None,
            ..row("d-up", "SUCCESS", NEW)
        };
        let mut api = FakeApi::new(
            vec![("c-1", vec![baseline(), history(vec![upgrade_row])])],
            vec![],
        );
        let result = deploy(&upgrade_service(true), &mut api, &["c-1"]);
        assert_eq!(statuses(&result.processed), vec!["c-1=DEPLOYED"]);
        assert_eq!(
            api.requests_of("c-1"),
            vec!["status c-1", "history c-1", "upgrade c-1", "history c-1"]
        );
    }

    #[test]
    fn every_upgrade_is_skipped_in_dry_run() {
        let mut api = FakeApi::default();
        let result = deploy(&upgrade_service(false), &mut api, &["c-1", "c-2"]);
        assert!(result.processed.is_empty());
        assert_eq!(
            statuses(&result.without_result),
            vec!["c-1=UPGRADE_SKIPPED", "c-2=UPGRADE_SKIPPED"]
        );
        assert!(api.requests.is_empty());
    }

    #[test]
    fn a_busy_cluster_by_history_is_not_triggered() {
        let running = Row {
            is_dry_run: true,
            ..row("d-running", "ONGOING", OLD)
        };
        let mut api = FakeApi::new(
            vec![("c-1", vec![history(vec![running])])],
            vec![("c-1", started("d-new"))],
        );
        let result = deploy(&service(1, "batch", 60, 0), &mut api, &["c-1"]);
        assert_eq!(statuses(&result.pending), vec!["c-1="]);
        assert_eq!(api.requests_of("c-1"), vec!["status c-1", "history c-1"]);
    }

    #[test]
    fn a_timed_out_cluster_keeps_its_slot_until_its_row_ends() {
        let ongoing = || history(vec![row("d-1", "ONGOING", NEW)]);
        let mut api = FakeApi::new(
            vec![
                (
                    "c-1",
                    vec![
                        baseline(),
                        ongoing(),
                        ongoing(),
                        ongoing(),
                        history(vec![row("d-1", "SUCCESS", NEW)]),
                    ],
                ),
                (
                    "c-2",
                    vec![baseline(), history(vec![row("d-2", "SUCCESS", NEW)])],
                ),
            ],
            vec![("c-1", started("d-1")), ("c-2", started("d-2"))],
        );
        // a check every 5 minutes: c-1 times out at the second one and ends at the fourth
        let result = deploy(&service(1, "on-the-fly", 10, 0), &mut api, &["c-1", "c-2"]);
        assert_eq!(
            statuses(&result.processed),
            vec!["c-1=DEPLOYED", "c-2=DEPLOYED"]
        );
        assert!(result.without_result.is_empty());
        assert_eq!(api.reads["c-1"], 5);
    }

    #[test]
    fn timed_out_clusters_are_not_waited_for_once_nothing_is_left_to_start() {
        let mut api = FakeApi::new(
            vec![(
                "c-1",
                vec![baseline(), history(vec![row("d-1", "ONGOING", NEW)])],
            )],
            vec![("c-1", started("d-1"))],
        );
        let result = deploy(&service(1, "batch", 10, 0), &mut api, &["c-1"]);
        assert!(result.processed.is_empty());
        assert_eq!(statuses(&result.without_result), vec!["c-1=TIMED_OUT"]);
        assert_eq!(
            api.reads["c-1"], 3,
            "the read before the start, then the checks at 5 and 10 minutes"
        );
    }

    #[test]
    fn the_budget_ends_the_running_clusters_and_leaves_the_others_not_started() {
        for timeout_minutes in [10, 60] {
            let mut api = FakeApi::new(
                vec![
                    (
                        "c-1",
                        vec![baseline(), history(vec![row("d-1", "ONGOING", NEW)])],
                    ),
                    ("c-2", vec![baseline()]),
                    ("c-3", vec![baseline()]),
                ],
                vec![("c-1", started("d-1"))],
            );
            let result = deploy(
                &service(1, "on-the-fly", timeout_minutes, 30),
                &mut api,
                &["c-1", "c-2", "c-3"],
            );
            assert!(result.processed.is_empty());
            assert_eq!(
                statuses(&result.without_result),
                vec!["c-1=TIMED_OUT", "c-2=NOT_STARTED", "c-3=NOT_STARTED"]
            );
            assert_eq!(
                api.reads["c-1"], 6,
                "the read before the start, then a check every 5 minutes up to the budget"
            );
            assert!(api.requests_of("c-2").is_empty());
        }
    }

    #[test]
    fn status_colors() {
        // port of TestClusterStatusColor (colors are disabled when stdout is not a tty)
        for (status, attr) in [
            ("DEPLOYED", fatih::Attr::FgGreen),
            ("READY", fatih::Attr::FgGreen),
            ("RESTARTED", fatih::Attr::FgGreen),
            ("DEPLOYMENT_ERROR", fatih::Attr::FgRed),
            ("BUILD_ERROR", fatih::Attr::FgRed),
            ("INTERNAL_ERROR", fatih::Attr::FgRed),
            ("INVALID_CREDENTIALS", fatih::Attr::FgRed),
            ("CANCELED", fatih::Attr::FgYellow),
            ("STOPPED", fatih::Attr::FgYellow),
            ("DELETED", fatih::Attr::FgYellow),
        ] {
            assert_eq!(
                cluster_status_color(status, "x"),
                fatih::sprint(&[attr], "x"),
                "{status}"
            );
        }
    }
}
