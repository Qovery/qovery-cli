//! `qovery service switch-source`. Port of `cmd/service_switch_source.go`.

use qovery_api::models::{Application, Container, Job, Resource};
use qovery_api::{Client, Method};
use qovery_cobra::{Command, Ctx, Flag};
use qovery_core::find::trim_name;
use qovery_core::{check_error, client, exit, resources, telemetry};
use qovery_log::pterm::FG_BLUE;
use qovery_services::{
    self as services, ApplicationGitRepositoryRequest, JobRequestSource, JobRequestSourceDocker,
    JobRequestSourceImage, path_escape, state,
};
use serde::de::DeserializeOwned;
use serde_json::{Map, Value, json};

const LONG: &str = "Switch an application, a container, a cronjob or a lifecycle job between a Git repository and a container image.
The service keeps its id and its other settings. The switch does not deploy: the next deployment uses the new source.
Auto-deploy and previews keep their stored values, but auto-deploy is turned off for an application switched to an image.
Choose them in the same switch with --auto-deploy and --auto-preview; turn one off with --auto-deploy=false or --auto-preview=false.";

const EXAMPLE: &str = "  qovery service switch-source --application web --image-registry docker-hub --image-name acme/web --image-tag 1.4.2
  qovery service switch-source --container api --git-repository https://github.com/acme/api --git-branch main --deploy --watch
  qovery service switch-source --cronjob nightly --git-repository https://github.com/acme/jobs --auto-deploy --auto-preview=false";

const IMAGE_FLAGS: [&str; 3] = ["image-registry", "image-name", "image-tag"];
const GIT_FLAGS: [&str; 6] = [
    "git-repository",
    "git-branch",
    "git-root-path",
    "dockerfile-path",
    "git-provider",
    "git-token-id",
];
const TRIGGER_FLAGS: [&str; 2] = ["auto-deploy", "auto-preview"];

pub fn command() -> Command {
    Command::new("switch-source")
        .short("Switch a service between a Git repository and a container image")
        .long(LONG)
        .example(EXAMPLE)
        .flag(Flag::string("organization", "Organization Name"))
        .flag(Flag::string("project", "Project Name"))
        .flag(Flag::string("environment", "Environment Name"))
        .flag(Flag::string("application", "Name of the application to switch"))
        .flag(Flag::string("container", "Name of the container to switch"))
        .flag(Flag::string("cronjob", "Name of the cronjob to switch"))
        .flag(Flag::string("lifecycle", "Name of the lifecycle job to switch"))
        .flag(Flag::string("image-registry", "Name or id of the container registry of the image"))
        .flag(Flag::string("image-name", "Image name"))
        .flag(Flag::string("image-tag", "Image tag"))
        .flag(Flag::string("git-repository", "Git repository URL"))
        .flag(Flag::string("git-branch", "Git branch (default: the repository's default branch)"))
        .flag(Flag::string("git-root-path", "Root path of the service in the Git repository").default_value("/"))
        .flag(Flag::string("dockerfile-path", "Path of the Dockerfile from the root path").default_value("Dockerfile"))
        .flag(Flag::string(
            "git-provider",
            "Git provider: GITHUB, GITLAB or BITBUCKET (default: from the repository host, or the provider the service already uses)",
        ))
        .flag(Flag::string(
            "git-token-id",
            "Id of the Qovery Git token to read the repository (default: the token the service already uses)",
        ))
        .flag(Flag::bool(
            "auto-deploy",
            "Deploy on every push to the branch, or on a new image tag; not available for an application on an image (default: the value the service already has, off for an application switched to an image)",
        ))
        .flag(Flag::bool(
            "auto-preview",
            "Add the service to pull-request preview environments; previews build pull-request code with the environment's secrets (default: the value the service already has)",
        ))
        .flag(Flag::bool("deploy", "Deploy the service with its new source"))
        .flag(Flag::bool("watch", "Watch the deployment until it ends (with --deploy)").short('w'))
        .run(run)
}

fn run(ctx: &Ctx) {
    telemetry::capture(ctx);
    check_error(validate(ctx));
    let client = client::get_client_or_exit();
    let (organization_id, _, env_id) = check_error(resources::ids_from_flags(&client, ctx));
    let target = Target {
        ctx,
        client: &client,
        organization_id: &organization_id,
        env_id: &env_id,
    };

    if !ctx.string("application").is_empty() {
        target.switch_application();
    } else if !ctx.string("container").is_empty() {
        target.switch_container();
    } else if !ctx.string("cronjob").is_empty() {
        target.switch_job("Cronjob", &ctx.string("cronjob"));
    } else {
        target.switch_job("Lifecycle", &ctx.string("lifecycle"));
    }
}

/// `validateSwitchSourceFlags(cmd, args)`.
fn validate(ctx: &Ctx) -> Result<(), String> {
    let services = ["application", "container", "cronjob", "lifecycle"]
        .iter()
        .filter(|name| !ctx.string(name).is_empty())
        .count();
    if services == 0 {
        return Err("name the service to switch with one of --application, --container, --cronjob or --lifecycle".into());
    }
    if services > 1 {
        return Err("use only one of --application, --container, --cronjob or --lifecycle".into());
    }

    let image_flags = IMAGE_FLAGS.iter().filter(|f| ctx.changed(f)).count();
    let git_flags = GIT_FLAGS.iter().filter(|f| ctx.changed(f)).count();
    let provider = ctx.string("git-provider");
    let repository = ctx.string("git-repository");
    if image_flags > 0 && git_flags > 0 {
        Err("use either the image flags (--image-registry, --image-name, --image-tag) or the Git flags (--git-repository, --git-branch, --git-root-path, --dockerfile-path, --git-provider, --git-token-id), not both".into())
    } else if image_flags == 0 && git_flags == 0 {
        Err("give the new source: --image-registry, --image-name and --image-tag, or --git-repository".into())
    } else if image_flags > 0 && IMAGE_FLAGS.iter().any(|f| ctx.string(f).is_empty()) {
        Err(
            "--image-registry, --image-name and --image-tag are all required to switch to an image"
                .into(),
        )
    } else if git_flags > 0 && repository.is_empty() {
        Err("--git-repository is required to switch to Git".into())
    } else if !provider.is_empty()
        && !matches!(provider.as_str(), "GITHUB" | "GITLAB" | "BITBUCKET")
    {
        Err("--git-provider must be GITHUB, GITLAB or BITBUCKET".into())
    } else if ctx.bool("watch") && !ctx.bool("deploy") {
        Err("--watch only applies with --deploy".into())
    } else if let Some(arg) = ctx.args().first()
        && TRIGGER_FLAGS.iter().any(|f| ctx.changed(f))
    {
        Err(format!(
            "unexpected argument {arg}: give a trigger its value with =, as in --auto-deploy=false or --auto-preview=true"
        ))
    } else if !ctx.string("application").is_empty() && image_flags > 0 && ctx.bool("auto-deploy") {
        Err("an application running a registry image cannot have auto-deploy on: deploy a new tag from your CI instead (qovery application deploy --tag)".into())
    } else {
        Ok(())
    }
}

/// `providerFromHost(repositoryUrl)`: "" for a host other than github.com, gitlab.com and bitbucket.org.
fn provider_from_host(repository_url: &str) -> &'static str {
    let host = url::Url::parse(repository_url)
        .ok()
        .and_then(|u| u.host_str().map(str::to_lowercase));
    match host.as_deref() {
        Some("github.com") => "GITHUB",
        Some("gitlab.com") => "GITLAB",
        Some("bitbucket.org") => "BITBUCKET",
        _ => "",
    }
}

/// `switchedGitProvider(...)`: --git-provider, else the provider of a github.com, gitlab.com or bitbucket.org
/// repository, else the stored provider of a service already on Git. The stored token (`Some(None)` for a `null`
/// one) is kept while the provider stays; --git-token-id replaces it.
fn switched_git_provider(
    repository_url: &str,
    flag_provider: &str,
    flag_token_id: &str,
    stored: Option<&Value>,
) -> Result<(String, Option<Option<String>>), String> {
    let stored_provider = stored.map(|git| {
        git.get("provider")
            .and_then(Value::as_str)
            .unwrap_or_default()
    });
    let mut provider = flag_provider.to_string();
    if provider.is_empty() {
        provider = provider_from_host(repository_url).to_string();
    }
    if provider.is_empty() {
        provider = stored_provider.unwrap_or_default().to_string();
    }
    if provider.is_empty() {
        return Err(format!(
            "cannot tell the Git provider of {repository_url}: pass --git-provider GITHUB, GITLAB or BITBUCKET"
        ));
    }

    let mut token = None;
    if stored_provider == Some(provider.as_str()) {
        token = stored
            .and_then(|git| git.get("git_token_id"))
            .map(|t| t.as_str().map(str::to_string));
    }
    if !flag_token_id.is_empty() {
        token = Some(Some(flag_token_id.to_string()));
    }
    Ok((provider, token))
}

/// `switchedSource`: the image (`registry`, `image_name`, `tag`) or the Git repository (`git`) of the service.
struct SwitchedSource {
    registry: Value,
    image_name: String,
    tag: String,
    git: Option<Map<String, Value>>,
}

impl SwitchedSource {
    /// `containerSource()`: the `qovery.ContainerSourceRequest` of an application or a container.
    fn container_source(&self) -> Value {
        match &self.git {
            Some(git) => json!({ "git_repository": git }),
            None => json!({ "image": {
                "registry_id": str_of(&self.registry, "id"),
                "image_name": self.image_name,
                "tag": self.tag,
            }}),
        }
    }

    /// `jobSource()`: the `qovery.JobRequestAllOfSource` with only the key of the new source.
    fn job_source(&self) -> JobRequestSource {
        match &self.git {
            Some(git) => JobRequestSource {
                image: None,
                docker: Some(Some(JobRequestSourceDocker {
                    git_repository: Some(ApplicationGitRepositoryRequest {
                        url: str_of_map(git, "url"),
                        branch: git
                            .get("branch")
                            .and_then(Value::as_str)
                            .map(str::to_string),
                        root_path: git
                            .get("root_path")
                            .and_then(Value::as_str)
                            .map(str::to_string),
                        git_token_id: git
                            .get("git_token_id")
                            .map(|t| t.as_str().map(str::to_string)),
                        provider: str_of_map(git, "provider"),
                    }),
                    dockerfile_path: Some(Some(str_of_map(git, "dockerfile_path"))),
                    ..Default::default()
                })),
            },
            None => JobRequestSource {
                image: Some(Some(JobRequestSourceImage {
                    image_name: Some(self.image_name.clone()),
                    tag: Some(self.tag.clone()),
                    registry_id: Some(str_of(&self.registry, "id").to_string()),
                })),
                docker: None,
            },
        }
    }

    fn label(&self) -> String {
        match &self.git {
            None => format!(
                "the image {}:{} from registry {}",
                self.image_name,
                self.tag,
                str_of(&self.registry, "name")
            ),
            Some(git) => match git.get("branch").and_then(Value::as_str) {
                Some(branch) => format!("Git {} (branch {branch})", str_of_map(git, "url")),
                None => format!("Git {}", str_of_map(git, "url")),
            },
        }
    }

    /// `switchedCommit()`: the newest commit of the new branch for a Git source.
    fn switched_commit(&self) -> &'static str {
        if self.git.is_some() {
            services::LATEST_COMMIT_KEYWORD
        } else {
            ""
        }
    }
}

fn str_of<'a>(v: &'a Value, key: &str) -> &'a str {
    v.get(key).and_then(Value::as_str).unwrap_or_default()
}

fn str_of_map(m: &Map<String, Value>, key: &str) -> String {
    m.get(key)
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

/// `--auto-deploy` or `--auto-preview`: the value the flag gives, or the stored one when the flag is not given.
#[derive(Clone, Copy)]
enum Trigger {
    Stored,
    Given(bool),
}

/// `switchedTriggers`.
#[derive(Clone, Copy)]
struct Triggers {
    auto_deploy: Trigger,
    auto_preview: Trigger,
}

impl Triggers {
    /// `newSwitchedTriggers(cmd)`.
    fn from_flags(ctx: &Ctx) -> Self {
        let trigger = |flag| {
            if ctx.changed(flag) {
                Trigger::Given(ctx.bool(flag))
            } else {
                Trigger::Stored
            }
        };
        Triggers {
            auto_deploy: trigger("auto-deploy"),
            auto_preview: trigger("auto-preview"),
        }
    }

    /// `replaceStored(autoDeploy, autoPreview)`.
    fn replace_stored(self, req: &mut Map<String, Value>) {
        for (key, trigger) in [
            ("auto_deploy", self.auto_deploy),
            ("auto_preview", self.auto_preview),
        ] {
            if let Trigger::Given(value) = trigger {
                req.insert(key.into(), json!(value));
            }
        }
    }
}

/// `applicationSwitchRequest(application, source, triggers)`.
fn application_switch_request(
    app: &Value,
    source: &SwitchedSource,
    triggers: Triggers,
) -> Result<Map<String, Value>, String> {
    let mut req = qovery_cmd_application::application_edit_request(app, "")?;
    req.insert("source".into(), source.container_source());
    req.remove("git_repository");
    req.remove("dockerfile_path");
    if source.git.is_none() {
        req.insert("auto_deploy".into(), json!(false));
    }
    triggers.replace_stored(&mut req);
    if let Some(gpu) = app.get("gpu").filter(|g| !g.is_null()) {
        req.insert("gpu".into(), gpu.clone());
    }
    insert_stored_icon_uri(&mut req, app);
    insert_stored_cpu_architecture(&mut req, app);
    Ok(req)
}

/// `containerSwitchRequest(container, source, triggers)`.
fn container_switch_request(
    container: &Value,
    source: &SwitchedSource,
    triggers: Triggers,
) -> Map<String, Value> {
    let request = qovery_cmd_container::update_request(
        container,
        str_of(container, "image_name"),
        str_of(container, "tag"),
    );
    let mut req = request.as_object().cloned().unwrap_or_default();
    for key in ["registry_id", "image_name", "tag"] {
        req.remove(key);
    }
    if let Some(ports) = stored_ports(container) {
        req.insert("ports".into(), ports);
    }
    req.insert("source".into(), source.container_source());
    triggers.replace_stored(&mut req);
    req.insert(
        "gpu".into(),
        json!(container.get("gpu").and_then(Value::as_i64).unwrap_or(0)),
    );
    insert_stored_icon_uri(&mut req, container);
    insert_stored_cpu_architecture(&mut req, container);
    req
}

/// `jobSwitchRequest(job, source, triggers)`.
fn job_switch_request(job: &Job, source: &SwitchedSource, triggers: Triggers) -> Value {
    let stored = serde_json::to_value(job).unwrap_or(Value::Null);
    let mut req = services::to_job_request(job);
    req.source = Some(source.job_source());
    req.cpu_architecture = stored
        .get("cpu_architecture")
        .and_then(Value::as_str)
        .map(|c| Some(c.to_string()));
    req.gpu = Some(stored.get("gpu").and_then(Value::as_i64).unwrap_or(0));
    req.icon_uri = Some(str_of(&stored, "icon_uri").to_string()).filter(|i| !i.is_empty());
    if let Some(cronjob) = req.schedule.as_mut().and_then(|s| s.cronjob.as_mut()) {
        let timezone = stored
            .pointer("/schedule/cronjob/timezone")
            .and_then(Value::as_str);
        cronjob.timezone = Some(timezone.unwrap_or_default().to_string());
    }
    let mut req = serde_json::to_value(&req).unwrap_or(Value::Null);
    if let Some(req) = req.as_object_mut() {
        triggers.replace_stored(req);
    }
    req
}

/// `storedIconUri(iconUri)`: an icon the API did not return is left out.
fn insert_stored_icon_uri(req: &mut Map<String, Value>, stored: &Value) {
    match str_of(stored, "icon_uri") {
        "" => req.remove("icon_uri"),
        icon_uri => req.insert("icon_uri".into(), json!(icon_uri)),
    };
}

/// `storedPorts(ports)`: each port with its id and public path (`qovery.ServicePortRequestPortsInner`), so q-core
/// keeps the port, the routes pinned to it and its public path. `None` without ports (Go nil slice).
fn stored_ports(container: &Value) -> Option<Value> {
    let ports = container
        .get("ports")
        .and_then(Value::as_array)
        .filter(|p| !p.is_empty())?;
    let request = ports.iter().map(|port| {
        let mut m = Map::new();
        m.insert("id".into(), json!(str_of(port, "id")));
        m.insert(
            "internal_port".into(),
            json!(
                port.get("internal_port")
                    .and_then(Value::as_i64)
                    .unwrap_or(0)
            ),
        );
        m.insert(
            "publicly_accessible".into(),
            json!(
                port.get("publicly_accessible")
                    .and_then(Value::as_bool)
                    .unwrap_or(false)
            ),
        );
        m.insert("protocol".into(), json!(str_of(port, "protocol")));
        for key in [
            "name",
            "external_port",
            "is_default",
            "public_path",
            "public_path_rewrite",
        ] {
            if let Some(v) = port.get(key).filter(|v| !v.is_null()) {
                m.insert(key.into(), v.clone());
            }
        }
        Value::Object(m)
    });
    Some(Value::Array(request.collect()))
}

/// `storedCpuArchitecture(cpuArchitecture)`: copied when set.
fn insert_stored_cpu_architecture(req: &mut Map<String, Value>, stored: &Value) {
    if let Some(cpu_architecture) = stored.get("cpu_architecture").filter(|c| !c.is_null()) {
        req.insert("cpu_architecture".into(), cpu_architecture.clone());
    }
}

/// `triggersReset(...)`: the API answered another `auto_deploy` or `auto_preview` than the one sent. On a switch,
/// q-core takes a value equal to the stored one as left out and turns the trigger off.
fn triggers_reset(sent: &Value, switched: Option<&Value>) -> bool {
    ["auto_deploy", "auto_preview"].iter().any(|key| {
        sent.get(key).and_then(Value::as_bool).is_some_and(|value| {
            switched.and_then(|s| s.get(key)).and_then(Value::as_bool) != Some(value)
        })
    })
}

/// The edit, sent again with the same body when the API reset a trigger.
fn edit_keeping_triggers<T: DeserializeOwned>(
    client: &Client,
    path: &str,
    body: &Value,
) -> Option<T> {
    let mut switched: Option<Value> = check_error(put_decoded(client, path, body));
    if triggers_reset(body, switched.as_ref()) {
        switched = check_error(put_decoded(client, path, body));
    }
    switched.and_then(|v| serde_json::from_value(v).ok())
}

/// The edit request (`PUT`), decoded like the Go client; errors carry the API detail (`utils.WithAPIErrorDetail`).
fn put_decoded<T: DeserializeOwned>(
    client: &Client,
    path: &str,
    body: &Value,
) -> Result<Option<T>, String> {
    let res = client
        .execute(Method::PUT, path, &[], Some(body))
        .map_err(|e| qovery_api::with_api_error_detail(&e.message, &e.body))?;
    services::decode_go_response::<T>(&res)
        .map_err(|e| qovery_api::with_api_error_detail(&e, &res.text()))
}

struct Target<'a> {
    ctx: &'a Ctx<'a>,
    client: &'a Client,
    organization_id: &'a str,
    env_id: &'a str,
}

impl Target<'_> {
    /// `newSwitchedSource(...)`: the registry of the image, or the Git repository with its provider and token.
    fn new_source(&self, stored_git: Option<&Value>) -> SwitchedSource {
        let repository = self.ctx.string("git-repository");
        if repository.is_empty() {
            let name_or_id = self.ctx.string("image-registry");
            let Some(registry) = self.find_container_registry(&name_or_id) else {
                qovery_log::println_error(format!("container registry {name_or_id} not found"));
                qovery_log::println_info(
                    "You can list all container registries with: qovery container registry list",
                );
                exit(1)
            };
            return SwitchedSource {
                registry,
                image_name: self.ctx.string("image-name"),
                tag: self.ctx.string("image-tag"),
                git: None,
            };
        }

        let (provider, token) = check_error(switched_git_provider(
            &repository,
            &self.ctx.string("git-provider"),
            &self.ctx.string("git-token-id"),
            stored_git,
        ));
        let mut git = Map::new();
        git.insert("url".into(), json!(repository));
        let branch = self.ctx.string("git-branch");
        if !branch.is_empty() {
            git.insert("branch".into(), json!(branch));
        }
        git.insert("root_path".into(), json!(self.ctx.string("git-root-path")));
        if let Some(token) = token {
            git.insert("git_token_id".into(), json!(token));
        }
        git.insert("provider".into(), json!(provider));
        git.insert(
            "dockerfile_path".into(),
            json!(self.ctx.string("dockerfile-path")),
        );
        SwitchedSource {
            registry: Value::Null,
            image_name: String::new(),
            tag: String::new(),
            git: Some(git),
        }
    }

    /// `findContainerRegistry(client, organizationId, nameOrId)`.
    fn find_container_registry(&self, name_or_id: &str) -> Option<Value> {
        let path = format!(
            "/organization/{}/containerRegistry",
            path_escape(self.organization_id)
        );
        let registries: Vec<Value> = check_error(self.client.list(&path));
        registries
            .into_iter()
            .find(|r| str_of(r, "id") == name_or_id || str_of(r, "name") == name_or_id)
    }

    /// `printSwitchedSource(kind, name, source)`.
    fn print_switched(&self, kind: &str, name: &str, source: &SwitchedSource) {
        qovery_log::println(format!(
            "{kind} {} switched to {}",
            FG_BLUE.sprint(name),
            source.label()
        ));
        if !self.ctx.bool("deploy") {
            qovery_log::println_info("Not deployed: the next deployment uses the new source");
        }
    }

    /// `deploySwitchedService(...)`.
    fn deploy(
        &self,
        service_id: &str,
        kind: &str,
        name: &str,
        deploy: impl FnOnce() -> Result<(), String>,
    ) {
        let watch = services::new_services_watch(
            self.client,
            self.env_id,
            vec![service_id.to_string()],
            self.ctx.bool("watch"),
        );
        check_error(deploy());
        qovery_log::println(format!(
            "Request to deploy {} {} has been queued..",
            kind.to_lowercase(),
            FG_BLUE.sprint(name)
        ));
        watch.wait(state::DEPLOYED);
    }

    fn switch_application(&self) {
        let application = qovery_cmd_application::find_application_or_exit(
            self.client,
            self.env_id,
            &self.ctx.string("application"),
        );
        let stored = serde_json::to_value(&application).unwrap_or(Value::Null);
        let source = self.new_source(stored.get("git_repository").filter(|g| g.is_object()));

        let triggers = Triggers::from_flags(self.ctx);
        let req = check_error(application_switch_request(&stored, &source, triggers));
        let path = format!("/application/{}", path_escape(&application.id));
        let switched: Option<Application> =
            edit_keeping_triggers(self.client, &path, &Value::Object(req));
        self.print_switched("Application", &application.name, &source);
        if self.ctx.bool("deploy") {
            let switched = switched.unwrap_or(application);
            self.deploy(
                &switched.id.clone(),
                "Application",
                &switched.name.clone(),
                || {
                    services::deploy_applications(
                        self.client,
                        self.env_id,
                        &[switched],
                        source.switched_commit(),
                        "",
                    )
                },
            );
        }
    }

    fn switch_container(&self) {
        let container = qovery_cmd_container::find_container_or_exit(
            self.client,
            self.env_id,
            &self.ctx.string("container"),
        );
        let source = self.new_source(services::get_container_git_repository(&container));

        let triggers = Triggers::from_flags(self.ctx);
        let req = container_switch_request(&container.to_value(), &source, triggers);
        let path = format!("/container/{}", path_escape(&container.id));
        let switched: Option<Container> =
            edit_keeping_triggers(self.client, &path, &Value::Object(req));
        self.print_switched("Container", &container.name, &source);
        if self.ctx.bool("deploy") {
            let switched = switched.unwrap_or(container);
            self.deploy(
                &switched.id.clone(),
                "Container",
                &switched.name.clone(),
                || {
                    if source.git.is_none() {
                        return services::deploy_containers(
                            self.client,
                            self.env_id,
                            &[switched],
                            "",
                        );
                    }
                    let commit_id = services::resolve_latest_container_commit(
                        self.client,
                        &switched.id,
                        &switched.name,
                    )?;
                    services::deploy_containers_at_commit(self.client, &[switched], &commit_id)
                },
            );
        }
    }

    fn switch_job(&self, kind: &str, name: &str) {
        let path = format!("/environment/{}/job", path_escape(self.env_id));
        let jobs: Vec<Job> = check_error(self.client.list(&path).map_err(|e| e.to_string()));
        let is_kind = |j: &Job| {
            if kind == "Cronjob" {
                j.is_cron()
            } else {
                j.is_lifecycle()
            }
        };
        let Some(job) = jobs
            .into_iter()
            .find(|j| is_kind(j) && trim_name(&j.name) == trim_name(name))
        else {
            let command = kind.to_lowercase();
            qovery_log::println_error(format!("{command} {name} not found"));
            qovery_log::println_info(format!(
                "You can list all {command}s with: qovery {command} list"
            ));
            exit(1)
        };
        let stored_git = services::get_job_docker(&job)
            .and_then(|d| d.get("git_repository"))
            .filter(|g| g.is_object());
        let source = self.new_source(stored_git);

        let job_id = services::get_job_id(&job);
        let req = job_switch_request(&job, &source, Triggers::from_flags(self.ctx));
        let switched: Option<Job> =
            edit_keeping_triggers(self.client, &format!("/job/{}", path_escape(&job_id)), &req);
        self.print_switched(kind, name, &source);
        if self.ctx.bool("deploy") {
            let switched = switched.unwrap_or(job);
            self.deploy(&job_id, kind, name, || {
                services::deploy_jobs(
                    self.client,
                    self.env_id,
                    &[switched],
                    source.switched_commit(),
                    "",
                )
            });
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const STORED: Triggers = Triggers {
        auto_deploy: Trigger::Stored,
        auto_preview: Trigger::Stored,
    };

    fn stored_git(provider: &str) -> Value {
        json!({"provider": provider, "url": "u", "git_token_id": "token-1"})
    }

    #[test]
    fn a_trigger_answered_differently_calls_for_a_second_edit() {
        let sent = json!({"auto_deploy": true, "auto_preview": false});
        assert!(triggers_reset(
            &sent,
            Some(&json!({"auto_deploy": true, "auto_preview": true}))
        ));
        assert!(triggers_reset(&sent, None));
        assert!(!triggers_reset(
            &sent,
            Some(&json!({"auto_deploy": true, "auto_preview": false}))
        ));
        assert!(!triggers_reset(
            &json!({}),
            Some(&json!({"auto_deploy": false}))
        ));
    }

    #[test]
    fn application_switch_request_keeps_the_stored_triggers() {
        let app = json!({"id": "a", "name": "web", "auto_deploy": true, "auto_preview": true, "cpu_architecture": "ARM64",
            "git_repository": {"provider": "GITHUB", "url": "u"}});
        let git = SwitchedSource {
            registry: Value::Null,
            image_name: String::new(),
            tag: String::new(),
            git: Some(Map::new()),
        };
        let image = SwitchedSource {
            registry: json!({"id": "registry-1"}),
            image_name: "nginx".into(),
            tag: "1".into(),
            git: None,
        };
        let to_git = application_switch_request(&app, &git, STORED).unwrap();
        assert_eq!(
            (
                to_git["auto_deploy"].clone(),
                to_git["auto_preview"].clone()
            ),
            (json!(true), json!(true))
        );
        let to_image = application_switch_request(&app, &image, STORED).unwrap();
        assert_eq!(
            (
                to_image["auto_deploy"].clone(),
                to_image["auto_preview"].clone()
            ),
            (json!(false), json!(true))
        );
        assert_eq!(to_image["cpu_architecture"], json!("ARM64"));
    }

    fn git_source() -> SwitchedSource {
        SwitchedSource {
            registry: Value::Null,
            image_name: String::new(),
            tag: String::new(),
            git: Some(Map::new()),
        }
    }

    fn image_source() -> SwitchedSource {
        SwitchedSource {
            registry: json!({"id": "registry-1"}),
            image_name: "nginx".into(),
            tag: "1".into(),
            git: None,
        }
    }

    fn stored_job(job_type: &str, source: Value) -> Job {
        let schedule = match job_type {
            "CRON" => json!({"cronjob": {"scheduled_at": "0 3 * * *", "timezone": "Etc/UTC"}}),
            _ => json!({"on_start": {"arguments": []}}),
        };
        serde_json::from_value(
            json!({"id": "j", "name": "n", "job_type": job_type, "auto_deploy": true,
            "auto_preview": true, "source": source, "schedule": schedule}),
        )
        .unwrap()
    }

    /// The switch request of each kind, to an image and to Git. Every stored trigger is on, but the `auto_deploy` of
    /// the image application.
    fn switch_requests(triggers: Triggers) -> Vec<(&'static str, Value)> {
        let git_app = json!({"id": "a", "name": "web", "auto_deploy": true, "auto_preview": true,
            "git_repository": {"provider": "GITHUB", "url": "u"}});
        let image_app =
            json!({"id": "a", "name": "web", "auto_deploy": false, "auto_preview": true});
        let container =
            json!({"id": "c", "name": "api", "auto_deploy": true, "auto_preview": true});
        let git_job = json!({"docker": {"git_repository": {"provider": "GITHUB", "url": "u"}}});
        let image_job = json!({"image": {"image_name": "nginx", "tag": "1", "registry_id": "r"}});
        let application =
            |app, source| Value::Object(application_switch_request(app, source, triggers).unwrap());
        let container_request =
            |source| Value::Object(container_switch_request(&container, source, triggers));
        let job = |job_type, stored: &Value, source| {
            job_switch_request(&stored_job(job_type, stored.clone()), source, triggers)
        };
        vec![
            (
                "application to image",
                application(&git_app, &image_source()),
            ),
            ("application to Git", application(&image_app, &git_source())),
            ("container to image", container_request(&image_source())),
            ("container to Git", container_request(&git_source())),
            ("cronjob to image", job("CRON", &git_job, &image_source())),
            ("cronjob to Git", job("CRON", &image_job, &git_source())),
            (
                "lifecycle to image",
                job("LIFECYCLE", &git_job, &image_source()),
            ),
            (
                "lifecycle to Git",
                job("LIFECYCLE", &image_job, &git_source()),
            ),
        ]
    }

    #[test]
    fn the_stored_triggers_are_sent_when_no_flag_gives_them() {
        for (name, req) in switch_requests(STORED) {
            let auto_deploy = !name.starts_with("application");
            assert_eq!(
                (req["auto_deploy"].clone(), req["auto_preview"].clone()),
                (json!(auto_deploy), json!(true)),
                "{name}"
            );
        }
    }

    #[test]
    fn the_given_triggers_replace_the_stored_ones_for_each_kind() {
        let trigger = [Trigger::Stored, Trigger::Given(true), Trigger::Given(false)];
        for auto_deploy in trigger {
            for auto_preview in trigger {
                let given = switch_requests(Triggers {
                    auto_deploy,
                    auto_preview,
                });
                for ((name, mut expected), (_, req)) in
                    switch_requests(STORED).into_iter().zip(given)
                {
                    if let Trigger::Given(value) = auto_deploy {
                        expected["auto_deploy"] = json!(value);
                    }
                    if let Trigger::Given(value) = auto_preview {
                        expected["auto_preview"] = json!(value);
                    }
                    assert_eq!(req, expected, "{name}");
                }
            }
        }
    }

    #[test]
    fn a_given_trigger_answered_as_stored_calls_for_a_second_edit() {
        let container =
            json!({"id": "c", "name": "api", "auto_deploy": true, "auto_preview": false});
        let triggers = Triggers {
            auto_deploy: Trigger::Given(false),
            auto_preview: Trigger::Given(true),
        };
        let sent = Value::Object(container_switch_request(
            &container,
            &image_source(),
            triggers,
        ));
        assert!(triggers_reset(&sent, Some(&container)));
        assert!(!triggers_reset(
            &sent,
            Some(&json!({"auto_deploy": false, "auto_preview": true}))
        ));
    }

    #[test]
    fn container_switch_request_keeps_the_ports_and_cpu_architecture() {
        let container = json!({"id": "c", "name": "api", "cpu_architecture": "ARM64", "ports": [{"id": "port-1", "name": "p80",
            "internal_port": 80, "external_port": 443, "publicly_accessible": true, "is_default": true, "protocol": "HTTP",
            "public_path": "/api", "public_path_rewrite": "/"}]});
        let source = SwitchedSource {
            registry: json!({"id": "r"}),
            image_name: "nginx".into(),
            tag: "1".into(),
            git: None,
        };
        let req = container_switch_request(&container, &source, STORED);
        assert_eq!(
            req["ports"],
            json!([{"id": "port-1", "name": "p80", "internal_port": 80, "external_port": 443,
            "publicly_accessible": true, "is_default": true, "protocol": "HTTP", "public_path": "/api", "public_path_rewrite": "/"}])
        );
        assert_eq!(req["cpu_architecture"], json!("ARM64"));
    }

    #[test]
    fn job_switch_request_keeps_the_cpu_architecture() {
        let source = SwitchedSource {
            registry: json!({"id": "r"}),
            image_name: "nginx".into(),
            tag: "1".into(),
            git: None,
        };
        for (job_type, schedule) in [
            (
                "CRON",
                json!({"cronjob": {"scheduled_at": "0 3 * * *", "timezone": "Etc/UTC"}}),
            ),
            ("LIFECYCLE", json!({"on_start": {"arguments": []}})),
        ] {
            let job: Job = serde_json::from_value(json!({"id": "j", "name": "n", "job_type": job_type, "cpu_architecture": "ARM64",
                "source": {"docker": {"git_repository": {"provider": "GITHUB", "url": "u"}}}, "schedule": schedule}))
            .unwrap();
            assert_eq!(
                job_switch_request(&job, &source, STORED)["cpu_architecture"],
                json!("ARM64"),
                "{job_type}"
            );
        }
    }

    #[test]
    fn provider_from_the_host() {
        assert_eq!(provider_from_host("https://GitHub.com/acme/web"), "GITHUB");
        assert_eq!(
            provider_from_host("https://user@bitbucket.org:443/acme/web.git"),
            "BITBUCKET"
        );
        assert_eq!(provider_from_host("https://git.acme.dev/acme/web"), "");
        assert_eq!(provider_from_host("git@github.com:acme/web.git"), "");
    }

    #[test]
    fn git_provider_and_token_like_go() {
        let gitlab = stored_git("GITLAB");
        let ok = |p: &str, t: Option<Option<String>>| Ok((p.to_string(), t));
        let token = |t: &str| Some(Some(t.to_string()));
        assert_eq!(
            switched_git_provider("https://github.com/a/b", "", "", None),
            ok("GITHUB", None)
        );
        assert_eq!(
            switched_git_provider("https://git.acme.dev/a/b", "GITLAB", "token-2", None),
            ok("GITLAB", token("token-2"))
        );
        assert_eq!(
            switched_git_provider("https://github.com/a/b", "", "", Some(&gitlab)),
            ok("GITHUB", None)
        );
        assert_eq!(
            switched_git_provider("https://git.acme.dev/a/b", "", "", Some(&gitlab)),
            ok("GITLAB", token("token-1"))
        );
        assert_eq!(
            switched_git_provider("https://github.com/a/b", "GITLAB", "", Some(&gitlab)),
            ok("GITLAB", token("token-1"))
        );
        assert_eq!(
            switched_git_provider(
                "https://gitlab.com/a/b",
                "",
                "",
                Some(&json!({"provider": "GITLAB", "git_token_id": null}))
            ),
            ok("GITLAB", Some(None))
        );
        assert_eq!(
            switched_git_provider("https://git.acme.dev/a/b", "", "", None),
            Err("cannot tell the Git provider of https://git.acme.dev/a/b: pass --git-provider GITHUB, GITLAB or BITBUCKET".to_string())
        );
    }

    #[test]
    fn container_switch_request_keeps_the_other_fields() {
        let container = json!({"id": "c", "name": "api", "image_name": "nginx", "tag": "1", "registry": {"id": "r"},
            "cpu": 750, "gpu": 1, "auto_deploy": true, "auto_preview": true, "icon_uri": "app://qovery-console/container"});
        let source = SwitchedSource {
            registry: json!({"id": "registry-1", "name": "docker-hub"}),
            image_name: "acme/web".into(),
            tag: "1.4.2".into(),
            git: None,
        };
        let req = container_switch_request(&container, &source, STORED);
        assert_eq!(
            req["source"],
            json!({"image": {"registry_id": "registry-1", "image_name": "acme/web", "tag": "1.4.2"}})
        );
        assert_eq!(
            (req["name"].clone(), req["cpu"].clone(), req["gpu"].clone()),
            (json!("api"), json!(750), json!(1))
        );
        assert_eq!(
            (req["auto_deploy"].clone(), req["auto_preview"].clone()),
            (json!(true), json!(true))
        );
        for key in ["registry_id", "image_name", "tag"] {
            assert!(!req.contains_key(key), "{key} sent");
        }
        assert_eq!(
            source.label(),
            "the image acme/web:1.4.2 from registry docker-hub"
        );
    }
}
