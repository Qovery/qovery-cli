//! `environment isolation source list|add|remove` (`cmd/environment_isolation_source*.go`).

use crate::actions::shell_quote;
use crate::isolation::{
    NetworkIsolationStatus, decode_network_isolation_status, network_isolation_status_json,
    render_network_isolation_status, state_words,
};
use qovery_api::models::{Environment, Organization, Project};
use qovery_api::{ApiError, Client, Method};
use qovery_cobra::{ArgsRule, Command, Ctx, Flag};
use qovery_core::context::{current_organization, current_project};
use qovery_core::find::find_by_name;
use qovery_core::{client, exit, telemetry};
use qovery_log::gofmt::go_json;
use qovery_log::{print_table, println_error_to_stderr, println_info_to_stderr};
use qovery_services::path_escape;
use serde_json::{Map, Value, json};
use std::collections::HashMap;

const KIND_ENVIRONMENT: &str = "ENVIRONMENT";
const KIND_PROJECT: &str = "PROJECT";

const SOURCE_ENVIRONMENT_FLAG_HELP: &str =
    "Source environment: name, project/environment or id (repeatable)";
const SOURCE_PROJECT_FLAG_HELP: &str = "Source project: name or id (repeatable)";
const SOURCE_EDIT_LONG_HELP: &str = "The API replaces the whole list. An edit made at the same moment from the Console or another command can overwrite this one: list the sources after editing. Every change is in the audit log, with the list before and after.";

const NO_ALLOWED_TRAFFIC_SOURCES: &str = "the API returned no allowed traffic sources";
const NO_TRAFFIC_SOURCE_CANDIDATES: &str = "the API returned no allowed traffic source candidates";
const UNKNOWN_KIND: &str = "this CLI version doesn't know this kind: run qovery upgrade";

fn reason_sentence(reason: &str) -> Option<&'static str> {
    Some(match reason {
        "NOT_ON_CLUSTER" => "the source has no environment on this cluster: it allows nothing",
        "CHANGED_SINCE_LAST_DEPLOY" => {
            "added or changed since the last deploy or restart: it applies at the next one"
        }
        "ENVIRONMENT_STATUS" => "follows the environment's status above",
        _ => return None,
    })
}

/// Go `allowedTrafficSource`: kind, state and reason as plain strings, so a value newer than this CLI still prints.
#[derive(Debug, Clone, Default, PartialEq)]
pub(crate) struct Source {
    pub kind: String,
    pub id: String,
    pub name: Option<String>,
    pub visible: bool,
    pub project_id: Option<String>,
    pub project_name: Option<String>,
    pub cluster_id: Option<String>,
    pub cluster_name: Option<String>,
    pub environment_count_on_cluster: Option<i64>,
    pub state: String,
    pub reason: Option<String>,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub(crate) struct RemovedSource {
    pub kind: String,
    pub id: String,
    pub name: Option<String>,
    pub visible: bool,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub(crate) struct AllowedTrafficSources {
    pub cluster_id: Option<String>,
    pub cluster_name: Option<String>,
    pub isolation: NetworkIsolationStatus,
    pub sources: Vec<Source>,
    pub removed: Vec<RemovedSource>,
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
struct SourceRef {
    kind: String,
    id: String,
}

impl SourceRef {
    fn new(kind: &str, id: &str) -> Self {
        SourceRef {
            kind: kind.to_string(),
            id: id.to_string(),
        }
    }
}

#[derive(Debug, Clone, Default)]
struct Candidates {
    environments: Vec<EnvironmentCandidate>,
    projects: Vec<ProjectCandidate>,
}

#[derive(Debug, Clone)]
struct EnvironmentCandidate {
    id: String,
    name: String,
    project_name: String,
}

#[derive(Debug, Clone)]
struct ProjectCandidate {
    id: String,
    name: String,
}

/// What a name is matched against, from the list or from the candidates.
#[derive(Debug, Clone, PartialEq)]
struct Entry {
    id: String,
    name: String,
    project: String,
}

#[derive(Debug, Clone, Default)]
struct Values {
    environments: Vec<String>,
    projects: Vec<String>,
}

impl Values {
    fn is_empty(&self) -> bool {
        self.environments.is_empty() && self.projects.is_empty()
    }

    fn has_name(&self) -> bool {
        self.environments
            .iter()
            .chain(&self.projects)
            .any(|v| !is_uuid(v))
    }
}

#[derive(Debug, Clone)]
struct Resolved {
    reference: SourceRef,
    label: String,
    name: String,
    /// Set by remove for a name the candidates know but the list doesn't hold.
    absent: bool,
}

#[derive(Debug, Default, PartialEq)]
struct Plan {
    sources: Vec<SourceRef>,
    labels: Vec<String>,
    changed: Vec<String>,
    notes: Vec<String>,
}

#[derive(Debug, Default)]
struct Outcome {
    sources: AllowedTrafficSources,
    updated: String,
}

/// Go `sourceCommandError`: every line a failed command prints on stderr.
#[derive(Debug, Default, PartialEq)]
struct Failure {
    errs: Vec<String>,
    infos: Vec<String>,
}

impl Failure {
    fn error(message: impl Into<String>) -> Self {
        Failure {
            errs: vec![message.into()],
            ..Failure::default()
        }
    }

    fn with_info(message: impl Into<String>, info: impl Into<String>) -> Self {
        Failure {
            errs: vec![message.into()],
            infos: vec![info.into()],
        }
    }
}

/// Go `sourcesAPIError`: a status and the body of a refused call.
#[derive(Debug, Clone)]
struct SourcesApiError {
    status: Option<u16>,
    message: String,
    body: String,
}

impl SourcesApiError {
    fn text(&self) -> String {
        qovery_api::with_api_error_detail(&self.message, &self.body)
    }
}

impl From<ApiError> for SourcesApiError {
    fn from(e: ApiError) -> Self {
        SourcesApiError {
            status: e.status,
            message: e.message,
            body: e.body,
        }
    }
}

pub(crate) fn source() -> Command {
    Command::new("source")
        .short("Manage the allowed traffic sources of an environment")
        .args(ArgsRule::NoArgs)
        .run(crate::run_group)
        .subcommand(list())
        .subcommand(add())
        .subcommand(remove())
}

fn base_flags(command: Command) -> Command {
    command
        .flag(Flag::string("organization", "Organization Name").short('o'))
        .flag(Flag::string("project", "Project Name").short('p'))
        .flag(Flag::string("environment", "Environment Name").short('e'))
        .flag(Flag::bool("json", "JSON output"))
}

fn edit_flags(command: Command) -> Command {
    base_flags(command)
        .flag(Flag::string_array(
            "source-environment",
            SOURCE_ENVIRONMENT_FLAG_HELP,
        ))
        .flag(Flag::string_array(
            "source-project",
            SOURCE_PROJECT_FLAG_HELP,
        ))
}

fn list() -> Command {
    base_flags(
        Command::new("list")
            .short("List the allowed traffic sources of an environment")
            .args(ArgsRule::NoArgs)
            .run(run_list),
    )
}

fn add() -> Command {
    edit_flags(
        Command::new("add")
            .short("Add allowed traffic sources to an environment")
            .long(SOURCE_EDIT_LONG_HELP)
            .args(ArgsRule::NoArgs)
            .run(run_add),
    )
}

fn remove() -> Command {
    edit_flags(
        Command::new("remove")
            .short("Remove allowed traffic sources from an environment")
            .long(SOURCE_EDIT_LONG_HELP)
            .args(ArgsRule::NoArgs)
            .run(run_remove),
    )
}

fn run_list(ctx: &Ctx) {
    telemetry::capture(ctx);
    exit_on_error(list_sources(ctx));
}

fn run_add(ctx: &Ctx) {
    telemetry::capture(ctx);
    exit_on_error(edit_sources(ctx, true));
}

fn run_remove(ctx: &Ctx) {
    telemetry::capture(ctx);
    exit_on_error(edit_sources(ctx, false));
}

/// Go `exitOnSourceError`.
fn exit_on_error(result: Result<(), Failure>) {
    let Err(failure) = result else {
        return;
    };
    for err in &failure.errs {
        println_error_to_stderr(err);
    }
    for info in &failure.infos {
        println_info_to_stderr(info);
    }
    exit(1);
}

/// Go `lookupError`: the IP restriction gets its own message when the API refuses the very first call.
fn lookup_failure(e: ApiError) -> Failure {
    let message = e.message.clone();
    ip_not_allowed(&SourcesApiError {
        status: Some(403),
        message: e.message,
        body: e.body,
    })
    .unwrap_or_else(|| Failure::error(message))
}

/// Go `getOrganizationProjectContextResourcesIds`, keeping the API error of each lookup.
fn organization_project_id(client: &Client, ctx: &Ctx) -> Result<String, Failure> {
    let organization_name = ctx.string("organization");
    let organization_id = if organization_name.trim().is_empty() {
        current_organization(true).map_err(Failure::error)?.id
    } else {
        let organizations: Vec<Organization> =
            client.list("/organization").map_err(lookup_failure)?;
        find_by_name(&organizations, &organization_name)
            .map(|o| o.id.clone())
            .ok_or_else(|| Failure::error(format!("organization {organization_name} not found")))?
    };
    let project_name = ctx.string("project");
    if project_name.trim().is_empty() {
        return Ok(current_project(true).map_err(Failure::error)?.id);
    }
    if organization_id.trim().is_empty() {
        return Ok(String::new());
    }
    let projects: Vec<Project> = client
        .list(&format!("/organization/{organization_id}/project"))
        .map_err(lookup_failure)?;
    find_by_name(&projects, &project_name)
        .map(|p| p.id.clone())
        .ok_or_else(|| Failure::error(format!("project {project_name} not found")))
}

fn find_environment(client: &Client, ctx: &Ctx) -> Result<Environment, Failure> {
    let project_id = organization_project_id(client, ctx)?;
    let environments: Vec<Environment> = client
        .list(&format!(
            "/project/{}/environment",
            path_escape(&project_id)
        ))
        .map_err(lookup_failure)?;
    let environment_name = ctx.string("environment");
    match find_by_name(&environments, &environment_name) {
        Some(env) => Ok(env.clone()),
        None => Err(Failure::with_info(
            format!("environment {environment_name} not found"),
            "You can list all environments with: qovery environment list",
        )),
    }
}

fn list_sources(ctx: &Ctx) -> Result<(), Failure> {
    let client = client::get_client().map_err(Failure::error)?;
    let env = find_environment(&client, ctx)?;
    let sources = get_allowed_traffic_sources(&client, &env.id).map_err(read_error)?;
    print_allowed_traffic_sources(&sources, ctx.bool("json"));
    Ok(())
}

fn edit_sources(ctx: &Ctx, add: bool) -> Result<(), Failure> {
    let values = Values {
        environments: ctx.strings("source-environment"),
        projects: ctx.strings("source-project"),
    };
    if values.is_empty() {
        return Err(Failure::error(
            "pass at least one --source-environment or --source-project",
        ));
    }
    let client = client::get_client().map_err(Failure::error)?;
    let env = find_environment(&client, ctx)?;
    let json_output = ctx.bool("json");

    let (notes, result) = edit_allowed_traffic_sources(&client, &env.id, add, &values);
    for note in &notes {
        println_info_to_stderr(note);
    }
    let outcome = result?;
    if outcome.updated.is_empty() {
        print_allowed_traffic_sources(&outcome.sources, json_output);
        return Ok(());
    }

    let message = format!("Allowed traffic sources updated: {}", outcome.updated);
    if json_output {
        println_info_to_stderr(message);
    } else {
        qovery_log::println(message);
    }
    print_allowed_traffic_sources(&outcome.sources, json_output);
    println_info_to_stderr(
        "the change applies at the environment's next successful deploy or restart.",
    );
    if !outcome.sources.isolation.isolated {
        println_info_to_stderr(format!(
            "the list is used only while the environment is isolated: {}",
            environment_update_isolated_command(
                &ctx.string("organization"),
                &ctx.string("project"),
                &env.name
            )
        ));
    }
    Ok(())
}

/// Go `environmentUpdateIsolatedCommand`: the organization and project the user gave, each value quoted for a shell.
fn environment_update_isolated_command(
    organization: &str,
    project: &str,
    environment: &str,
) -> String {
    let mut command = "qovery environment update".to_string();
    if !organization.is_empty() {
        command += &format!(" --organization {}", shell_quote(organization));
    }
    if !project.is_empty() {
        command += &format!(" --project {}", shell_quote(project));
    }
    command + " -e " + &shell_quote(environment) + " --isolated=true"
}

fn print_allowed_traffic_sources(sources: &AllowedTrafficSources, json_output: bool) {
    if json_output {
        qovery_log::println(allowed_traffic_sources_json(sources));
        return;
    }
    qovery_log::println(render_network_isolation_status(&sources.isolation));
    qovery_log::println("");
    if sources.sources.is_empty() {
        qovery_log::println("No allowed traffic sources.");
    } else {
        let (headers, rows) = allowed_traffic_source_rows(&sources.sources);
        print_table(&headers, &rows);
    }
    if !sources.removed.is_empty() {
        qovery_log::println("");
        qovery_log::println(
            "Removed since the last deploy (may still connect until the next successful deploy or restart)",
        );
        let (headers, rows) = removed_traffic_source_rows(&sources.removed);
        print_table(&headers, &rows);
    }
}

fn get_allowed_traffic_sources(
    client: &Client,
    environment_id: &str,
) -> Result<AllowedTrafficSources, SourcesApiError> {
    let body = sources_body(client.execute(
        Method::GET,
        &format!(
            "/environment/{}/allowedTrafficSources",
            path_escape(environment_id)
        ),
        &[],
        None,
    ))?;
    decode_allowed_traffic_sources(&body).map_err(decode_error)
}

fn put_allowed_traffic_sources(
    client: &Client,
    environment_id: &str,
    refs: &[SourceRef],
) -> Result<AllowedTrafficSources, SourcesApiError> {
    let sources: Vec<Value> = refs
        .iter()
        .map(|r| json!({"kind": r.kind, "id": r.id}))
        .collect();
    let body = sources_body(client.execute(
        Method::PUT,
        &format!(
            "/environment/{}/allowedTrafficSources",
            path_escape(environment_id)
        ),
        &[],
        Some(&json!({ "sources": sources })),
    ))?;
    decode_allowed_traffic_sources(&body).map_err(decode_error)
}

fn get_traffic_source_candidates(
    client: &Client,
    environment_id: &str,
) -> Result<Candidates, SourcesApiError> {
    let body = sources_body(client.execute(
        Method::GET,
        &format!(
            "/environment/{}/allowedTrafficSourceCandidates",
            path_escape(environment_id)
        ),
        &[],
        None,
    ))?;
    decode_candidates(&body).map_err(decode_error)
}

fn decode_error(message: String) -> SourcesApiError {
    SourcesApiError {
        status: None,
        message,
        body: String::new(),
    }
}

/// Go `sourcesResponseBody`: the raw body of a 2xx, whatever its content type.
fn sources_body(res: Result<qovery_api::Response, ApiError>) -> Result<Vec<u8>, SourcesApiError> {
    res.map(|r| r.body).map_err(SourcesApiError::from)
}

fn field_string(object: &Map<String, Value>, key: &str) -> Result<String, ()> {
    match object.get(key) {
        None | Some(Value::Null) => Ok(String::new()),
        Some(Value::String(s)) => Ok(s.clone()),
        Some(_) => Err(()),
    }
}

fn field_opt_string(object: &Map<String, Value>, key: &str) -> Result<Option<String>, ()> {
    match object.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::String(s)) => Ok(Some(s.clone())),
        Some(_) => Err(()),
    }
}

fn field_bool(object: &Map<String, Value>, key: &str) -> Result<bool, ()> {
    match object.get(key) {
        None | Some(Value::Null) => Ok(false),
        Some(Value::Bool(b)) => Ok(*b),
        Some(_) => Err(()),
    }
}

fn field_opt_int(object: &Map<String, Value>, key: &str) -> Result<Option<i64>, ()> {
    match object.get(key) {
        None | Some(Value::Null) => Ok(None),
        Some(Value::Number(n)) => n.as_i64().map(Some).ok_or(()),
        Some(_) => Err(()),
    }
}

fn decode_source(value: &Value) -> Result<Source, ()> {
    let Value::Object(o) = value else {
        return Err(());
    };
    Ok(Source {
        kind: field_string(o, "kind")?,
        id: field_string(o, "id")?,
        name: field_opt_string(o, "name")?,
        visible: field_bool(o, "visible")?,
        project_id: field_opt_string(o, "project_id")?,
        project_name: field_opt_string(o, "project_name")?,
        cluster_id: field_opt_string(o, "cluster_id")?,
        cluster_name: field_opt_string(o, "cluster_name")?,
        environment_count_on_cluster: field_opt_int(o, "environment_count_on_cluster")?,
        state: field_string(o, "state")?,
        reason: field_opt_string(o, "reason")?,
    })
}

fn decode_removed(value: &Value) -> Result<RemovedSource, ()> {
    let Value::Object(o) = value else {
        return Err(());
    };
    Ok(RemovedSource {
        kind: field_string(o, "kind")?,
        id: field_string(o, "id")?,
        name: field_opt_string(o, "name")?,
        visible: field_bool(o, "visible")?,
    })
}

/// Go `decodeAllowedTrafficSources`: only a JSON object with an isolation and a sources array, keys matched exactly.
fn decode_allowed_traffic_sources(body: &[u8]) -> Result<AllowedTrafficSources, String> {
    decode_sources_value(body).map_err(|()| NO_ALLOWED_TRAFFIC_SOURCES.to_string())
}

fn decode_sources_value(body: &[u8]) -> Result<AllowedTrafficSources, ()> {
    let Ok(Value::Object(fields)) = serde_json::from_slice::<Value>(body) else {
        return Err(());
    };
    let isolation_body = fields.get("isolation").ok_or(())?;
    let isolation =
        decode_network_isolation_status(isolation_body.to_string().as_bytes()).map_err(|_| ())?;
    let Some(Value::Array(raw_sources)) = fields.get("sources") else {
        return Err(());
    };
    let sources = raw_sources
        .iter()
        .map(decode_source)
        .collect::<Result<Vec<_>, _>>()?;
    let removed = match fields.get("removed_since_last_deploy") {
        None | Some(Value::Null) => Vec::new(),
        Some(Value::Array(raw)) => raw
            .iter()
            .map(decode_removed)
            .collect::<Result<Vec<_>, _>>()?,
        Some(_) => return Err(()),
    };
    if sources.iter().any(|s| s.kind.is_empty() || s.id.is_empty())
        || removed.iter().any(|s| s.kind.is_empty() || s.id.is_empty())
    {
        return Err(());
    }
    Ok(AllowedTrafficSources {
        cluster_id: field_opt_string(&fields, "cluster_id")?,
        cluster_name: field_opt_string(&fields, "cluster_name")?,
        isolation,
        sources,
        removed,
    })
}

fn decode_candidates(body: &[u8]) -> Result<Candidates, String> {
    let decode = || -> Result<Candidates, ()> {
        let Ok(Value::Object(fields)) = serde_json::from_slice::<Value>(body) else {
            return Err(());
        };
        let list = |key: &str| -> Result<Vec<Map<String, Value>>, ()> {
            match fields.get(key) {
                None | Some(Value::Null) => Ok(Vec::new()),
                Some(Value::Array(items)) => items
                    .iter()
                    .map(|item| match item {
                        Value::Object(o) => Ok(o.clone()),
                        _ => Err(()),
                    })
                    .collect(),
                Some(_) => Err(()),
            }
        };
        let environments = list("environments")?
            .iter()
            .map(|o| {
                Ok(EnvironmentCandidate {
                    id: field_string(o, "id")?,
                    name: field_string(o, "name")?,
                    project_name: field_string(o, "project_name")?,
                })
            })
            .collect::<Result<Vec<_>, ()>>()?;
        let projects = list("projects")?
            .iter()
            .map(|o| {
                Ok(ProjectCandidate {
                    id: field_string(o, "id")?,
                    name: field_string(o, "name")?,
                })
            })
            .collect::<Result<Vec<_>, ()>>()?;
        Ok(Candidates {
            environments,
            projects,
        })
    };
    decode().map_err(|()| NO_TRAFFIC_SOURCE_CANDIDATES.to_string())
}

fn json_string(s: &str) -> String {
    go_json(&Value::String(s.to_string()))
}

fn json_opt_string(s: &Option<String>) -> String {
    s.as_deref().map_or("null".to_string(), json_string)
}

/// Go `json.Marshal(allowedTrafficSources)`: keys in the struct's order, nulls kept.
fn allowed_traffic_sources_json(sources: &AllowedTrafficSources) -> String {
    let entries: Vec<String> = sources
        .sources
        .iter()
        .map(|s| {
            format!(
                "{{\"kind\":{},\"id\":{},\"name\":{},\"visible\":{},\"project_id\":{},\"project_name\":{},\"cluster_id\":{},\"cluster_name\":{},\"environment_count_on_cluster\":{},\"state\":{},\"reason\":{}}}",
                json_string(&s.kind),
                json_string(&s.id),
                json_opt_string(&s.name),
                s.visible,
                json_opt_string(&s.project_id),
                json_opt_string(&s.project_name),
                json_opt_string(&s.cluster_id),
                json_opt_string(&s.cluster_name),
                s.environment_count_on_cluster
                    .map_or("null".to_string(), |n| n.to_string()),
                json_string(&s.state),
                json_opt_string(&s.reason),
            )
        })
        .collect();
    let removed: Vec<String> = sources
        .removed
        .iter()
        .map(|s| {
            format!(
                "{{\"kind\":{},\"id\":{},\"name\":{},\"visible\":{}}}",
                json_string(&s.kind),
                json_string(&s.id),
                json_opt_string(&s.name),
                s.visible
            )
        })
        .collect();
    format!(
        "{{\"cluster_id\":{},\"cluster_name\":{},\"isolation\":{},\"sources\":[{}],\"removed_since_last_deploy\":[{}]}}",
        json_opt_string(&sources.cluster_id),
        json_opt_string(&sources.cluster_name),
        network_isolation_status_json(&sources.isolation),
        entries.join(","),
        removed.join(",")
    )
}

fn source_kind_words(kind: &str) -> &'static str {
    match kind {
        KIND_ENVIRONMENT => "environment",
        KIND_PROJECT => "project",
        _ => UNKNOWN_KIND,
    }
}

fn source_display_name(visible: bool, name: &Option<String>, id: &str) -> String {
    match name {
        Some(name) if visible => name.clone(),
        _ => format!("(hidden) {id}"),
    }
}

fn allowed_traffic_source_rows(sources: &[Source]) -> ([&'static str; 5], Vec<Vec<String>>) {
    let rows = sources
        .iter()
        .map(|s| {
            let project = match &s.project_name {
                Some(name) if s.kind == KIND_ENVIRONMENT && s.visible => name.clone(),
                _ => String::new(),
            };
            vec![
                source_kind_words(&s.kind).to_string(),
                source_display_name(s.visible, &s.name, &s.id),
                project,
                render_source_state(&s.state),
                render_source_reason(&s.reason),
            ]
        })
        .collect();
    (["Kind", "Name", "Project", "State", "Reason"], rows)
}

fn removed_traffic_source_rows(sources: &[RemovedSource]) -> ([&'static str; 2], Vec<Vec<String>>) {
    let rows = sources
        .iter()
        .map(|s| {
            vec![
                source_kind_words(&s.kind).to_string(),
                source_display_name(s.visible, &s.name, &s.id),
            ]
        })
        .collect();
    (["Kind", "Name"], rows)
}

fn render_source_state(state: &str) -> String {
    let words = state_words(state)
        .unwrap_or("this CLI version doesn't know this state: run qovery upgrade");
    format!("{words} ({state})")
}

fn render_source_reason(reason: &Option<String>) -> String {
    let Some(reason) = reason else {
        return String::new();
    };
    let sentence = reason_sentence(reason)
        .unwrap_or("this CLI version doesn't know this reason: run qovery upgrade");
    format!("{sentence} ({reason})")
}

/// Go `isUUID`.
fn is_uuid(value: &str) -> bool {
    value.len() == 36
        && value.bytes().enumerate().all(|(i, c)| match i {
            8 | 13 | 18 | 23 => c == b'-',
            _ => c.is_ascii_hexdigit(),
        })
}

/// Go `matchSourceName`: entries named exactly `value`, and for an environment value every project/environment split at a "/"; each entry once.
fn match_source_name(kind: &str, value: &str, entries: &[Entry]) -> Vec<Entry> {
    let mut matches: Vec<Entry> = Vec::new();
    let mut keep = |entry: &Entry| {
        if !matches.iter().any(|m| m.id == entry.id) {
            matches.push(entry.clone());
        }
    };
    for entry in entries.iter().filter(|e| e.name == value) {
        keep(entry);
    }
    if kind != KIND_ENVIRONMENT {
        return matches;
    }
    for (i, c) in value.char_indices() {
        if c != '/' {
            continue;
        }
        for entry in entries {
            if entry.project == value[..i] && entry.name == value[i + 1..] {
                keep(entry);
            }
        }
    }
    matches
}

fn describe_source_matches(kind: &str, matches: &[Entry]) -> String {
    matches
        .iter()
        .map(|m| {
            if kind == KIND_ENVIRONMENT {
                format!("{}/{} ({})", m.project, m.name, m.id)
            } else {
                format!("{} ({})", m.name, m.id)
            }
        })
        .collect::<Vec<_>>()
        .join(", ")
}

fn ambiguous_source_error(kind: &str, value: &str, matches: &[Entry]) -> String {
    let described = describe_source_matches(kind, matches);
    if kind == KIND_ENVIRONMENT {
        let hint = if matches
            .iter()
            .any(|m| format!("{}/{}", m.project, m.name) == value)
        {
            "pass the id"
        } else {
            "pass project/environment or the id"
        };
        format!("environment {value} matches several environments: {described}: {hint}")
    } else {
        format!("project {value} matches several projects: {described}: pass the id")
    }
}

fn unknown_source_error(kind: &str, value: &str) -> String {
    format!("source {} {value} not found", source_kind_words(kind))
}

fn candidate_entries(candidates: &Candidates, kind: &str) -> Vec<Entry> {
    if kind == KIND_ENVIRONMENT {
        return candidates
            .environments
            .iter()
            .map(|c| Entry {
                id: c.id.clone(),
                name: c.name.clone(),
                project: c.project_name.clone(),
            })
            .collect();
    }
    candidates
        .projects
        .iter()
        .map(|c| Entry {
            id: c.id.clone(),
            name: c.name.clone(),
            project: String::new(),
        })
        .collect()
}

fn list_entries(sources: &[Source], kind: &str) -> Vec<Entry> {
    sources
        .iter()
        .filter(|s| s.kind == kind && s.visible)
        .filter_map(|s| {
            s.name.as_ref().map(|name| Entry {
                id: s.id.clone(),
                name: name.clone(),
                project: s.project_name.clone().unwrap_or_default(),
            })
        })
        .collect()
}

/// Go `resolveSourceValues`: every value as a pair, or all the errors.
fn resolve_source_values(
    add: bool,
    current: &AllowedTrafficSources,
    candidates: &Candidates,
    values: &Values,
) -> (Vec<Resolved>, Vec<String>) {
    let mut resolved = Vec::new();
    let mut errs = Vec::new();
    for (kind, group) in [
        (KIND_ENVIRONMENT, &values.environments),
        (KIND_PROJECT, &values.projects),
    ] {
        for value in group {
            if is_uuid(value) {
                let id = value.to_lowercase();
                resolved.push(Resolved {
                    reference: SourceRef::new(kind, &id),
                    label: id.clone(),
                    name: id,
                    absent: false,
                });
                continue;
            }
            let matches = if add {
                match_source_name(kind, value, &candidate_entries(candidates, kind))
            } else {
                match_source_name(kind, value, &list_entries(&current.sources, kind))
            };
            if matches.len() > 1 {
                errs.push(ambiguous_source_error(kind, value, &matches));
            } else if let [only] = matches.as_slice() {
                let label = if only.name != *value {
                    format!("{value} ({})", only.name)
                } else {
                    value.clone()
                };
                resolved.push(Resolved {
                    reference: SourceRef::new(kind, &only.id),
                    label,
                    name: only.name.clone(),
                    absent: false,
                });
            } else if !add
                && !match_source_name(kind, value, &candidate_entries(candidates, kind)).is_empty()
            {
                resolved.push(Resolved {
                    reference: SourceRef::new(kind, ""),
                    label: String::new(),
                    name: value.clone(),
                    absent: true,
                });
            } else {
                errs.push(unknown_source_error(kind, value));
            }
        }
    }
    (resolved, errs)
}

/// Go `planSourceEdit`: the list to send, every entry read in its order (hidden ones included), then the additions.
fn plan_source_edit(add: bool, current: &AllowedTrafficSources, resolved: &[Resolved]) -> Plan {
    let mut plan = Plan::default();
    let mut list_names: HashMap<SourceRef, String> = HashMap::new();
    for source in &current.sources {
        list_names.insert(
            SourceRef::new(&source.kind, &source.id),
            source_display_name(source.visible, &source.name, &source.id),
        );
    }

    let mut changing: HashMap<SourceRef, bool> = HashMap::new();
    let mut changed: Vec<Resolved> = Vec::new();
    for target in resolved {
        let mut target = target.clone();
        if target.absent {
            plan.notes.push(format!(
                "{} {} is not on the list",
                source_kind_words(&target.reference.kind),
                target.name
            ));
            continue;
        }
        let on_list = list_names.get(&target.reference);
        if let Some(list_name) = on_list {
            target.name = list_name.clone();
        }
        if changing.contains_key(&target.reference) {
            continue;
        }
        changing.insert(target.reference.clone(), false);
        let words = source_kind_words(&target.reference.kind);
        if add && on_list.is_some() {
            plan.notes
                .push(format!("{words} {} is already on the list", target.name));
        } else if !add && on_list.is_none() {
            plan.notes
                .push(format!("{words} {} is not on the list", target.name));
        } else {
            changing.insert(target.reference.clone(), true);
            plan.changed.push(target.name.clone());
            changed.push(target);
        }
    }

    for source in &current.sources {
        let reference = SourceRef::new(&source.kind, &source.id);
        if !add && changing.get(&reference).copied().unwrap_or(false) {
            continue;
        }
        plan.labels.push(list_names[&reference].clone());
        plan.sources.push(reference);
    }
    if add {
        for target in changed {
            plan.sources.push(target.reference);
            plan.labels.push(target.label);
        }
    }
    plan
}

/// Go `editAllowedTrafficSources`: the notes to print on stderr, and the outcome or what failed.
fn edit_allowed_traffic_sources(
    client: &Client,
    environment_id: &str,
    add: bool,
    values: &Values,
) -> (Vec<String>, Result<Outcome, Failure>) {
    let candidates = if values.has_name() {
        match get_traffic_source_candidates(client, environment_id) {
            Ok(c) => c,
            Err(e) => return (Vec::new(), Err(read_error(e))),
        }
    } else {
        Candidates::default()
    };
    let current = match get_allowed_traffic_sources(client, environment_id) {
        Ok(c) => c,
        Err(e) => return (Vec::new(), Err(read_error(e))),
    };

    let (resolved, errs) = resolve_source_values(add, &current, &candidates, values);
    if !errs.is_empty() {
        return (
            Vec::new(),
            Err(Failure {
                errs,
                ..Failure::default()
            }),
        );
    }
    let plan = plan_source_edit(add, &current, &resolved);
    let notes = plan.notes.clone();
    if plan.changed.is_empty() {
        return (
            notes,
            Ok(Outcome {
                sources: current,
                updated: String::new(),
            }),
        );
    }

    match put_allowed_traffic_sources(client, environment_id, &plan.sources) {
        Err(e) => (notes, Err(write_error(e, &plan.labels))),
        Ok(updated) => {
            let verb = if add { "added" } else { "removed" };
            (
                notes,
                Ok(Outcome {
                    sources: updated,
                    updated: format!("{verb} {}", plan.changed.join(", ")),
                }),
            )
        }
    }
}

/// Go `ipNotAllowed`: a 403 whose body says `IP_NOT_ALLOWED`; any other `error` code is not that.
fn ip_not_allowed(err: &SourcesApiError) -> Option<Failure> {
    if err.status != Some(403) {
        return None;
    }
    let Ok(Value::Object(body)) = serde_json::from_str::<Value>(&err.body) else {
        return None;
    };
    let code = field_string(&body, "error").ok()?;
    let message = field_string(&body, "message").ok()?;
    let client_ip = field_opt_string(&body, "client_ip").ok()?;
    if code != "IP_NOT_ALLOWED" {
        return None;
    }
    let address = client_ip.map_or(String::new(), |ip| format!(" ({ip})"));
    Some(Failure::with_info(
        if message.is_empty() {
            err.text()
        } else {
            message
        },
        format!(
            "the token can't be used from this address{address}: it is outside the token's allowed IP ranges."
        ),
    ))
}

/// Go `sourceReadError`.
fn read_error(err: SourcesApiError) -> Failure {
    ip_not_allowed(&err).unwrap_or_else(|| Failure::error(err.text()))
}

/// Go `sourceWriteError`: a 400 names each refused entry, a 403 is the role or the token's address.
fn write_error(err: SourcesApiError, labels: &[String]) -> Failure {
    if let Some(failure) = ip_not_allowed(&err) {
        return failure;
    }
    if err.status == Some(403) {
        return Failure::with_info(
            err.text(),
            "editing the list needs the MANAGER role on the environment.",
        );
    }
    if err.status == Some(400)
        && let Some(errs) = indexed_errors(&err.body, labels)
    {
        return Failure {
            errs,
            ..Failure::default()
        };
    }
    Failure::error(err.text())
}

/// The `errors[]` of a 400 problem, one line each; `None` when the body has none or can't be read.
fn indexed_errors(body: &str, labels: &[String]) -> Option<Vec<String>> {
    let Ok(Value::Object(problem)) = serde_json::from_str::<Value>(body) else {
        return None;
    };
    let Some(Value::Array(errors)) = problem.get("errors") else {
        return None;
    };
    let mut lines = Vec::new();
    for error in errors {
        let Value::Object(o) = error else {
            return None;
        };
        let code = field_string(o, "code").ok()?;
        let message = field_string(o, "message").ok()?;
        let index = field_opt_int(o, "index").ok()?;
        let line = format!("{message} ({code})");
        let label = index
            .and_then(|i| usize::try_from(i).ok())
            .and_then(|i| labels.get(i));
        lines.push(match label {
            Some(label) => format!("{label}: {line}"),
            None => line,
        });
    }
    if lines.is_empty() { None } else { Some(lines) }
}

#[cfg(test)]
mod tests {
    use super::*;

    const ID_PROD: &str = "11111111-1111-1111-1111-111111111111";
    const ID_PROD_B: &str = "22222222-2222-2222-2222-222222222222";
    const ID_STAGING: &str = "33333333-3333-3333-3333-333333333333";
    const ID_HIDDEN: &str = "44444444-4444-4444-4444-444444444444";
    const ID_PROJECT_A: &str = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa";
    const ID_PROJECT_B: &str = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb";
    const ID_SLASH: &str = "55555555-5555-5555-5555-555555555555";

    fn env(id: &str, name: &str, project: &str) -> Source {
        Source {
            kind: KIND_ENVIRONMENT.into(),
            id: id.into(),
            name: Some(name.into()),
            visible: true,
            project_name: Some(project.into()),
            state: "APPLIED".into(),
            ..Source::default()
        }
    }

    fn project(id: &str, name: &str) -> Source {
        Source {
            kind: KIND_PROJECT.into(),
            id: id.into(),
            name: Some(name.into()),
            visible: true,
            state: "APPLIED".into(),
            ..Source::default()
        }
    }

    fn hidden(kind: &str, id: &str) -> Source {
        Source {
            kind: kind.into(),
            id: id.into(),
            state: "NOT_APPLIED".into(),
            reason: Some("NOT_ON_CLUSTER".into()),
            ..Source::default()
        }
    }

    fn sources_of(sources: Vec<Source>) -> AllowedTrafficSources {
        AllowedTrafficSources {
            isolation: NetworkIsolationStatus {
                isolated: true,
                state: "APPLIED".into(),
                reason: None,
            },
            sources,
            ..AllowedTrafficSources::default()
        }
    }

    fn candidates() -> Candidates {
        let env = |id: &str, name: &str, project: &str| EnvironmentCandidate {
            id: id.into(),
            name: name.into(),
            project_name: project.into(),
        };
        Candidates {
            environments: vec![
                env(ID_PROD, "production", "acme"),
                env(ID_PROD_B, "production", "beta"),
                env(ID_STAGING, "staging", "acme"),
                env(ID_SLASH, "blue/green", "acme"),
            ],
            projects: vec![
                ProjectCandidate {
                    id: ID_PROJECT_A.into(),
                    name: "acme".into(),
                },
                ProjectCandidate {
                    id: ID_PROJECT_B.into(),
                    name: "beta".into(),
                },
            ],
        }
    }

    fn values(environments: &[&str], projects: &[&str]) -> Values {
        Values {
            environments: environments.iter().map(|s| s.to_string()).collect(),
            projects: projects.iter().map(|s| s.to_string()).collect(),
        }
    }

    fn refs(plan: &Plan) -> Vec<String> {
        plan.sources
            .iter()
            .map(|r| format!("{}:{}", r.kind, r.id))
            .collect()
    }

    fn target(kind: &str, id: &str, name: &str) -> Resolved {
        Resolved {
            reference: SourceRef::new(kind, id),
            label: name.into(),
            name: name.into(),
            absent: false,
        }
    }

    #[test]
    fn decodes_newer_enum_values_and_nulls() {
        let body = format!(
            r#"{{"cluster_id":null,"cluster_name":"prod-cluster","isolation":{{"isolated":true,"state":"QUARANTINED","reason":"NEW_REASON"}},
            "sources":[
             {{"kind":"ENVIRONMENT","id":"{ID_PROD}","name":"production","visible":true,"project_id":"p","project_name":"acme","cluster_id":null,"cluster_name":null,"environment_count_on_cluster":null,"state":"APPLIED","reason":null}},
             {{"kind":"TEAM","id":"x","name":null,"visible":false,"state":"NEW_STATE","reason":"NEW_REASON"}}],
            "removed_since_last_deploy":[{{"kind":"PROJECT","id":"y","name":null,"visible":false}}]}}"#
        );
        let sources = decode_allowed_traffic_sources(body.as_bytes()).unwrap();
        assert_eq!(sources.cluster_id, None);
        assert_eq!(sources.cluster_name.as_deref(), Some("prod-cluster"));
        assert_eq!(sources.isolation.state, "QUARANTINED");
        assert_eq!(sources.sources.len(), 2);
        assert_eq!(sources.sources[1].kind, "TEAM");
        assert!(!sources.sources[1].visible);
        assert_eq!(sources.removed.len(), 1);
    }

    #[test]
    fn refuses_an_incomplete_body() {
        let isolation = r#""isolation":{"isolated":true,"state":"APPLIED"}"#;
        let bodies = [
            String::new(),
            "null".into(),
            "[]".into(),
            "{}".into(),
            format!("{{{isolation}}}"),
            format!(r#"{{{isolation},"sources":null}}"#),
            r#"{"sources":[]}"#.into(),
            r#"{"isolation":null,"sources":[]}"#.into(),
            format!(r#"{{{isolation},"sources":"none"}}"#),
            format!(r#"{{{isolation},"sources":[{{"kind":"ENVIRONMENT","visible":true}}]}}"#),
            format!(r#"{{{isolation},"sources":[],"removed_since_last_deploy":[{{"id":"x"}}]}}"#),
            format!(r#"{{{isolation},"sources":[],"cluster_id":3}}"#),
        ];
        for body in bodies {
            assert_eq!(
                decode_allowed_traffic_sources(body.as_bytes()),
                Err(NO_ALLOWED_TRAFFIC_SOURCES.to_string()),
                "body {body:?}"
            );
        }
        assert!(
            decode_allowed_traffic_sources(format!(r#"{{{isolation},"sources":[]}}"#).as_bytes())
                .is_ok()
        );
    }

    #[test]
    fn renders_states_reasons_and_kinds() {
        for (reason, sentence) in [
            (
                "NOT_ON_CLUSTER",
                "the source has no environment on this cluster: it allows nothing",
            ),
            (
                "CHANGED_SINCE_LAST_DEPLOY",
                "added or changed since the last deploy or restart: it applies at the next one",
            ),
            (
                "ENVIRONMENT_STATUS",
                "follows the environment's status above",
            ),
        ] {
            assert_eq!(
                render_source_reason(&Some(reason.into())),
                format!("{sentence} ({reason})")
            );
        }
        assert_eq!(source_kind_words("TEAM"), UNKNOWN_KIND);
        assert_eq!(render_source_reason(&None), "");
        assert_eq!(
            render_source_state("QUARANTINED"),
            "this CLI version doesn't know this state: run qovery upgrade (QUARANTINED)"
        );
        assert_eq!(
            render_source_reason(&Some("NEW".into())),
            "this CLI version doesn't know this reason: run qovery upgrade (NEW)"
        );
        assert_eq!(
            render_source_state("PENDING_REDEPLOY"),
            "waiting for a redeploy (PENDING_REDEPLOY)"
        );
    }

    #[test]
    fn rows_show_hidden_entries_and_projects() {
        let sources = vec![
            env(ID_PROD, "production", "acme"),
            project(ID_PROJECT_A, "acme"),
            hidden(KIND_ENVIRONMENT, ID_HIDDEN),
        ];
        let (headers, rows) = allowed_traffic_source_rows(&sources);
        assert_eq!(headers, ["Kind", "Name", "Project", "State", "Reason"]);
        assert_eq!(
            rows,
            vec![
                vec!["environment", "production", "acme", "applied (APPLIED)", ""],
                vec!["project", "acme", "", "applied (APPLIED)", ""],
                vec![
                    "environment",
                    &format!("(hidden) {ID_HIDDEN}"),
                    "",
                    "not applied (NOT_APPLIED)",
                    "the source has no environment on this cluster: it allows nothing (NOT_ON_CLUSTER)",
                ],
            ]
        );
        let (headers, rows) = removed_traffic_source_rows(&[RemovedSource {
            kind: KIND_PROJECT.into(),
            id: ID_PROJECT_B.into(),
            name: Some("beta".into()),
            visible: true,
        }]);
        assert_eq!(headers, ["Kind", "Name"]);
        assert_eq!(rows, vec![vec!["project", "beta"]]);
    }

    #[test]
    fn json_keeps_the_api_order_and_nulls() {
        let sources = AllowedTrafficSources {
            cluster_name: Some("c".into()),
            isolation: NetworkIsolationStatus {
                isolated: false,
                state: "NOT_APPLIED".into(),
                reason: Some("ISOLATION_OFF".into()),
            },
            sources: vec![hidden(KIND_PROJECT, "p1")],
            removed: vec![RemovedSource {
                kind: KIND_PROJECT.into(),
                id: "p2".into(),
                ..RemovedSource::default()
            }],
            ..AllowedTrafficSources::default()
        };
        assert_eq!(
            allowed_traffic_sources_json(&sources),
            r#"{"cluster_id":null,"cluster_name":"c","isolation":{"isolated":false,"state":"NOT_APPLIED","reason":"ISOLATION_OFF"},"sources":[{"kind":"PROJECT","id":"p1","name":null,"visible":false,"project_id":null,"project_name":null,"cluster_id":null,"cluster_name":null,"environment_count_on_cluster":null,"state":"NOT_APPLIED","reason":"NOT_ON_CLUSTER"}],"removed_since_last_deploy":[{"kind":"PROJECT","id":"p2","name":null,"visible":false}]}"#
        );
    }

    #[test]
    fn add_keeps_every_entry_in_order_and_appends() {
        let current = sources_of(vec![
            project(ID_PROJECT_B, "beta"),
            hidden(KIND_ENVIRONMENT, ID_HIDDEN),
            env(ID_PROD, "production", "acme"),
        ]);
        let plan = plan_source_edit(
            true,
            &current,
            &[
                target(KIND_ENVIRONMENT, ID_STAGING, "staging"),
                target(KIND_PROJECT, ID_PROJECT_A, "acme"),
            ],
        );
        assert_eq!(
            refs(&plan),
            [
                format!("PROJECT:{ID_PROJECT_B}"),
                format!("ENVIRONMENT:{ID_HIDDEN}"),
                format!("ENVIRONMENT:{ID_PROD}"),
                format!("ENVIRONMENT:{ID_STAGING}"),
                format!("PROJECT:{ID_PROJECT_A}"),
            ]
        );
        assert_eq!(
            plan.labels,
            [
                "beta",
                &format!("(hidden) {ID_HIDDEN}"),
                "production",
                "staging",
                "acme"
            ]
        );
        assert_eq!(plan.changed, ["staging", "acme"]);
        assert!(plan.notes.is_empty());
    }

    #[test]
    fn add_already_on_the_list_changes_nothing() {
        let current = sources_of(vec![
            env(ID_PROD, "production", "acme"),
            hidden(KIND_PROJECT, ID_PROJECT_B),
        ]);
        let plan = plan_source_edit(
            true,
            &current,
            &[
                target(KIND_ENVIRONMENT, ID_PROD, "production"),
                target(KIND_PROJECT, ID_PROJECT_B, ID_PROJECT_B),
            ],
        );
        assert!(plan.changed.is_empty());
        assert_eq!(
            plan.notes,
            [
                "environment production is already on the list".to_string(),
                format!("project (hidden) {ID_PROJECT_B} is already on the list"),
            ]
        );
    }

    #[test]
    fn add_twice_the_same_value_adds_it_once() {
        let one = target(KIND_ENVIRONMENT, ID_STAGING, "staging");
        let plan = plan_source_edit(true, &sources_of(vec![]), &[one.clone(), one]);
        assert_eq!(refs(&plan), [format!("ENVIRONMENT:{ID_STAGING}")]);
        assert_eq!(plan.changed, ["staging"]);
    }

    #[test]
    fn remove_drops_only_its_pairs() {
        let current = sources_of(vec![
            env(ID_PROD, "production", "acme"),
            hidden(KIND_ENVIRONMENT, ID_HIDDEN),
            project(ID_PROD, "same id, other kind"),
            project(ID_PROJECT_A, "acme"),
        ]);
        let plan = plan_source_edit(
            false,
            &current,
            &[
                target(KIND_ENVIRONMENT, ID_PROD, ID_PROD),
                target(KIND_ENVIRONMENT, ID_HIDDEN, ID_HIDDEN),
            ],
        );
        assert_eq!(
            refs(&plan),
            [
                format!("PROJECT:{ID_PROD}"),
                format!("PROJECT:{ID_PROJECT_A}")
            ]
        );
        assert_eq!(
            plan.changed,
            ["production".to_string(), format!("(hidden) {ID_HIDDEN}")]
        );
        assert!(plan.notes.is_empty());
    }

    #[test]
    fn remove_not_on_the_list_changes_nothing() {
        let current = sources_of(vec![env(ID_PROD, "production", "acme")]);
        let absent = Resolved {
            reference: SourceRef::new(KIND_ENVIRONMENT, ""),
            label: String::new(),
            name: "staging".into(),
            absent: true,
        };
        let plan = plan_source_edit(
            false,
            &current,
            &[target(KIND_PROJECT, ID_PROD, ID_PROD), absent],
        );
        assert!(plan.changed.is_empty());
        assert_eq!(
            plan.notes,
            [
                format!("project {ID_PROD} is not on the list"),
                "environment staging is not on the list".to_string()
            ]
        );
        assert_eq!(refs(&plan), [format!("ENVIRONMENT:{ID_PROD}")]);
    }

    fn resolve_add(v: &Values) -> (Vec<Resolved>, Vec<String>) {
        resolve_source_values(true, &sources_of(vec![]), &candidates(), v)
    }

    #[test]
    fn resolves_an_id_as_is_in_lowercase() {
        let unknown = "99999999-9999-9999-9999-999999999999";
        let upper = ID_PROJECT_A.to_uppercase();
        let (resolved, errs) = resolve_add(&values(&[unknown], &[&upper]));
        assert!(errs.is_empty());
        assert_eq!(
            resolved[0].reference,
            SourceRef::new(KIND_ENVIRONMENT, unknown)
        );
        assert_eq!(
            resolved[1].reference,
            SourceRef::new(KIND_PROJECT, ID_PROJECT_A)
        );
        assert!(!is_uuid("not-a-uuid"));
        assert!(!is_uuid(&ID_PROD.replacen('1', "g", 1)));
    }

    #[test]
    fn an_uppercase_id_matches_the_listed_entry() {
        let current = sources_of(vec![project(ID_PROJECT_A, "acme")]);
        let upper = ID_PROJECT_A.to_uppercase();
        let (resolved, errs) = resolve_source_values(
            true,
            &current,
            &Candidates::default(),
            &values(&[], &[&upper]),
        );
        assert!(errs.is_empty());
        let plan = plan_source_edit(true, &current, &resolved);
        assert!(plan.changed.is_empty());
        assert_eq!(plan.notes, ["project acme is already on the list"]);
        let plan = plan_source_edit(false, &current, &resolved);
        assert_eq!(plan.changed, ["acme"]);
        assert!(plan.sources.is_empty());
    }

    #[test]
    fn a1_plain_name_unique() {
        let (resolved, errs) = resolve_add(&values(&["staging"], &["beta"]));
        assert!(errs.is_empty());
        assert_eq!(
            resolved[0].reference,
            SourceRef::new(KIND_ENVIRONMENT, ID_STAGING)
        );
        assert_eq!(resolved[0].label, "staging");
        assert_eq!(
            resolved[1].reference,
            SourceRef::new(KIND_PROJECT, ID_PROJECT_B)
        );
    }

    #[test]
    fn a1_plain_name_in_two_projects_is_refused() {
        let (_, errs) = resolve_add(&values(&["production"], &[]));
        assert_eq!(
            errs,
            [format!(
                "environment production matches several environments: acme/production ({ID_PROD}), beta/production ({ID_PROD_B}): pass project/environment or the id"
            )]
        );
    }

    #[test]
    fn a1_project_slash_environment_resolves() {
        let (resolved, errs) = resolve_add(&values(&["beta/production"], &[]));
        assert!(errs.is_empty());
        assert_eq!(
            resolved[0].reference,
            SourceRef::new(KIND_ENVIRONMENT, ID_PROD_B)
        );
        assert_eq!(resolved[0].label, "beta/production (production)");
    }

    #[test]
    fn a1_name_holding_a_slash_resolves() {
        let (resolved, errs) = resolve_add(&values(&["blue/green", "acme/blue/green"], &[]));
        assert!(errs.is_empty());
        assert_eq!(
            resolved[0].reference,
            SourceRef::new(KIND_ENVIRONMENT, ID_SLASH)
        );
        assert_eq!(
            resolved[1].reference,
            SourceRef::new(KIND_ENVIRONMENT, ID_SLASH)
        );

        let ambiguous = Candidates {
            environments: vec![
                EnvironmentCandidate {
                    id: ID_PROD.into(),
                    name: "c/d".into(),
                    project_name: "a/b".into(),
                },
                EnvironmentCandidate {
                    id: ID_PROD_B.into(),
                    name: "b/c/d".into(),
                    project_name: "a".into(),
                },
            ],
            projects: vec![],
        };
        let (_, errs) = resolve_source_values(
            true,
            &sources_of(vec![]),
            &ambiguous,
            &values(&["a/b/c/d"], &[]),
        );
        assert_eq!(
            errs,
            [format!(
                "environment a/b/c/d matches several environments: a/b/c/d ({ID_PROD_B}), a/b/c/d ({ID_PROD}): pass the id"
            )]
        );
    }

    #[test]
    fn a1_literal_name_and_project_form_both_match() {
        let candidates = Candidates {
            environments: vec![
                EnvironmentCandidate {
                    id: ID_PROD.into(),
                    name: "beta/production".into(),
                    project_name: "acme".into(),
                },
                EnvironmentCandidate {
                    id: ID_PROD_B.into(),
                    name: "production".into(),
                    project_name: "beta".into(),
                },
            ],
            projects: vec![],
        };
        let (_, errs) = resolve_source_values(
            true,
            &sources_of(vec![]),
            &candidates,
            &values(&["beta/production"], &[]),
        );
        assert_eq!(
            errs,
            [format!(
                "environment beta/production matches several environments: acme/beta/production ({ID_PROD}), beta/production ({ID_PROD_B}): pass the id"
            )]
        );
        let (resolved, errs) = resolve_source_values(
            true,
            &sources_of(vec![]),
            &candidates,
            &values(&["acme/beta/production"], &[]),
        );
        assert!(errs.is_empty());
        assert_eq!(
            resolved[0].reference,
            SourceRef::new(KIND_ENVIRONMENT, ID_PROD)
        );
    }

    #[test]
    fn a1_literal_name_in_two_projects_asks_for_project_or_id() {
        let env = |id: &str, project: &str| EnvironmentCandidate {
            id: id.into(),
            name: "a/b".into(),
            project_name: project.into(),
        };
        let candidates = Candidates {
            environments: vec![env(ID_PROD, "acme"), env(ID_PROD_B, "beta")],
            projects: vec![],
        };
        let (_, errs) = resolve_source_values(
            true,
            &sources_of(vec![]),
            &candidates,
            &values(&["a/b"], &[]),
        );
        assert_eq!(
            errs,
            [format!(
                "environment a/b matches several environments: acme/a/b ({ID_PROD}), beta/a/b ({ID_PROD_B}): pass project/environment or the id"
            )]
        );
    }

    #[test]
    fn a1_not_found() {
        let (_, errs) = resolve_add(&values(&["nope", "acme/nope", "gamma/staging"], &["nope"]));
        assert_eq!(
            errs,
            [
                "source environment nope not found",
                "source environment acme/nope not found",
                "source environment gamma/staging not found",
                "source project nope not found",
            ]
        );
        let (_, errs) = resolve_add(&values(&[], &["acme/production"]));
        assert_eq!(errs, ["source project acme/production not found"]);
    }

    #[test]
    fn a1_remove_uses_the_same_forms() {
        let current = sources_of(vec![
            env(ID_PROD, "production", "acme"),
            env(ID_PROD_B, "production", "beta"),
        ]);
        let (resolved, errs) = resolve_source_values(
            false,
            &current,
            &Candidates::default(),
            &values(&["beta/production"], &[]),
        );
        assert!(errs.is_empty());
        assert_eq!(
            resolved[0].reference,
            SourceRef::new(KIND_ENVIRONMENT, ID_PROD_B)
        );
    }

    #[test]
    fn a2_name_ambiguous_among_candidates_but_once_on_the_list_is_removed() {
        let current = sources_of(vec![
            env(ID_PROD, "production", "acme"),
            hidden(KIND_ENVIRONMENT, ID_HIDDEN),
        ]);
        let (resolved, errs) = resolve_source_values(
            false,
            &current,
            &candidates(),
            &values(&["production"], &[]),
        );
        assert!(errs.is_empty());
        assert_eq!(
            resolved[0].reference,
            SourceRef::new(KIND_ENVIRONMENT, ID_PROD)
        );
        assert!(!resolved[0].absent);
    }

    #[test]
    fn a2_name_twice_on_the_list_is_refused() {
        let current = sources_of(vec![
            env(ID_PROD, "production", "acme"),
            env(ID_PROD_B, "production", "beta"),
        ]);
        let (_, errs) = resolve_source_values(
            false,
            &current,
            &candidates(),
            &values(&["production"], &[]),
        );
        assert_eq!(
            errs,
            [format!(
                "environment production matches several environments: acme/production ({ID_PROD}), beta/production ({ID_PROD_B}): pass project/environment or the id"
            )]
        );
    }

    #[test]
    fn a2_name_only_among_the_candidates_is_not_on_the_list() {
        let current = sources_of(vec![env(ID_PROD, "production", "acme")]);
        let (resolved, errs) = resolve_source_values(
            false,
            &current,
            &candidates(),
            &values(&["staging"], &["beta"]),
        );
        assert!(errs.is_empty());
        assert!(resolved[0].absent && resolved[1].absent);
        let plan = plan_source_edit(false, &current, &resolved);
        assert!(plan.changed.is_empty());
        assert_eq!(
            plan.notes,
            [
                "environment staging is not on the list",
                "project beta is not on the list"
            ]
        );
    }

    #[test]
    fn a2_unknown_name_is_an_error() {
        let current = sources_of(vec![env(ID_PROD, "production", "acme")]);
        let (_, errs) = resolve_source_values(
            false,
            &current,
            &candidates(),
            &values(&["nope"], &["nope"]),
        );
        assert_eq!(
            errs,
            [
                "source environment nope not found",
                "source project nope not found"
            ]
        );
    }

    fn api_error(status: u16, body: &str) -> SourcesApiError {
        SourcesApiError {
            status: Some(status),
            message: qovery_api::status_line(status),
            body: body.into(),
        }
    }

    const MANAGER_HINT: &str = "editing the list needs the MANAGER role on the environment.";

    #[test]
    fn a3_put_ip_not_allowed_with_and_without_client_ip() {
        let failure = write_error(
            api_error(
                403,
                r#"{"error":"IP_NOT_ALLOWED","message":"your IP is not allowed","client_ip":"203.0.113.7","request_id":"r"}"#,
            ),
            &[],
        );
        assert_eq!(failure.errs, ["your IP is not allowed"]);
        assert_eq!(
            failure.infos,
            [
                "the token can't be used from this address (203.0.113.7): it is outside the token's allowed IP ranges."
            ]
        );
        let failure = write_error(
            api_error(
                403,
                r#"{"error":"IP_NOT_ALLOWED","message":"your IP is not allowed","client_ip":null}"#,
            ),
            &[],
        );
        assert_eq!(
            failure.infos,
            [
                "the token can't be used from this address: it is outside the token's allowed IP ranges."
            ]
        );
    }

    #[test]
    fn a3_put_forbidden_without_ip_code_hints_the_role() {
        for body in [
            "",
            r#"{"error":"SOMETHING_ELSE","message":"no"}"#,
            r#"{"error":{"x":1}}"#,
        ] {
            let failure = write_error(api_error(403, body), &[]);
            assert!(failure.errs[0].starts_with("403 Forbidden"));
            assert_eq!(failure.infos, [MANAGER_HINT]);
        }
    }

    #[test]
    fn a3_lookup_failure_reads_the_ip_restriction() {
        let blocked = ApiError {
            status: Some(403),
            message: "403 Forbidden".into(),
            body: r#"{"error":"IP_NOT_ALLOWED","message":"blocked","client_ip":"198.51.100.2"}"#
                .into(),
        };
        let failure = lookup_failure(blocked);
        assert_eq!(failure.errs, ["blocked"]);
        assert_eq!(failure.infos.len(), 1);
        for body in ["", r#"{"error":"BRAND_NEW","message":"no"}"#] {
            let failure = lookup_failure(ApiError {
                status: Some(403),
                message: "403 Forbidden".into(),
                body: body.into(),
            });
            assert_eq!(failure.errs, ["403 Forbidden"]);
            assert!(failure.infos.is_empty());
        }
    }

    #[test]
    fn a3_read_forbidden() {
        let failure = read_error(api_error(
            403,
            r#"{"error":"IP_NOT_ALLOWED","message":"blocked","client_ip":"198.51.100.2"}"#,
        ));
        assert_eq!(failure.errs, ["blocked"]);
        assert_eq!(failure.infos.len(), 1);
        let failure = read_error(api_error(403, r#"{"error":"NEW_CODE","message":"nope"}"#));
        assert_eq!(
            failure.errs,
            [r#"403 Forbidden: {"error":"NEW_CODE","message":"nope"}"#]
        );
        assert!(failure.infos.is_empty());
    }

    #[test]
    fn a400_names_the_right_entries() {
        let labels: Vec<String> = [
            &format!("(hidden) {ID_HIDDEN}"),
            "production",
            "staging",
            "beta/production (production)",
        ]
        .iter()
        .map(|s| s.to_string())
        .collect();
        let body = r#"{"detail":"x","errors":[
         {"code":"DIFFERENT_CLUSTER","index":2,"message":"not on this cluster"},
         {"code":"SOURCE_NOT_FOUND","index":0,"message":"gone"},
         {"code":"SOURCE_NOT_FOUND","index":3,"message":"added by name"},
         {"code":"TOO_MANY_SOURCES","index":null,"message":"at most 50"},
         {"code":"NOT_AVAILABLE_YET","message":"engine too old"},
         {"code":"NEW_CODE","index":9,"message":"out of range"}]}"#;
        let failure = write_error(api_error(400, body), &labels);
        assert_eq!(
            failure.errs,
            [
                "staging: not on this cluster (DIFFERENT_CLUSTER)".to_string(),
                format!("(hidden) {ID_HIDDEN}: gone (SOURCE_NOT_FOUND)"),
                "beta/production (production): added by name (SOURCE_NOT_FOUND)".to_string(),
                "at most 50 (TOO_MANY_SOURCES)".to_string(),
                "engine too old (NOT_AVAILABLE_YET)".to_string(),
                "out of range (NEW_CODE)".to_string(),
            ]
        );
    }

    #[test]
    fn a400_without_errors_uses_the_detail() {
        for body in [
            r#"{"detail":"the body can't be read"}"#,
            r#"{"detail":"the body can't be read","errors":[]}"#,
        ] {
            let failure = write_error(api_error(400, body), &[]);
            assert_eq!(failure.errs, ["400 Bad Request: the body can't be read"]);
            assert!(failure.infos.is_empty());
        }
    }

    #[test]
    fn other_failures_are_errors() {
        let failure = write_error(api_error(500, "boom"), &[]);
        assert_eq!(failure.errs, ["500 Internal Server Error: boom"]);
    }

    #[test]
    fn update_command_keeps_organization_and_project() {
        assert_eq!(
            environment_update_isolated_command("", "", "my-env"),
            "qovery environment update -e my-env --isolated=true"
        );
        assert_eq!(
            environment_update_isolated_command("my org", "p", "my env"),
            "qovery environment update --organization 'my org' --project p -e 'my env' --isolated=true"
        );
    }
}
