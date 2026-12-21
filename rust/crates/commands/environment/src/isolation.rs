//! `environment isolation` (`cmd/environment_isolation.go`).

use qovery_api::models::{Environment, null_as_default};
use qovery_api::{Client, Method};
use qovery_cobra::{ArgsRule, Command, Ctx, Flag};
use qovery_core::find::find_by_name;
use qovery_core::resources::organization_project_ids;
use qovery_core::{client, exit, telemetry};
use qovery_log::gofmt::go_json;
use qovery_log::{println_error_to_stderr, println_info_to_stderr};
use qovery_services::path_escape;
use serde::Deserialize;
use serde_json::Value;

/// Go `networkIsolationStatus`: state and reason as plain strings, so a value newer than this CLI still prints.
#[derive(Debug, Clone, Default, PartialEq, Deserialize)]
pub(crate) struct NetworkIsolationStatus {
    #[serde(default, deserialize_with = "null_as_default")]
    pub isolated: bool,
    #[serde(default, deserialize_with = "null_as_default")]
    pub state: String,
    #[serde(default)]
    pub reason: Option<String>,
}

const NO_NETWORK_ISOLATION_STATUS: &str = "the API returned no network isolation status";

fn state_words(state: &str) -> Option<&'static str> {
    Some(match state {
        "APPLIED" => "applied",
        "PENDING_REDEPLOY" => "waiting for a redeploy",
        "NOT_APPLIED" => "not applied",
        "UNKNOWN" => "unknown",
        _ => return None,
    })
}

fn reason_sentence(reason: &str) -> Option<&'static str> {
    Some(match reason {
        "BASE_POLICY_ONLY" => {
            "the environment's rules are applied, not the cluster's allowed namespaces and address ranges (catalog-managed cluster)"
        }
        "ISOLATION_OFF" => "isolation is off and nothing is left to remove",
        "KILL_SWITCH_ON" => {
            "the cluster's kill switch network.isolation.disable_all_policies is on"
        }
        "CLUSTER_NOT_SUPPORTED" => "this cluster's kind doesn't support network isolation",
        "ARGOCD_DISCOVERED" => {
            "the environment has apps discovered by ArgoCD, which isolation can't reach"
        }
        "NEVER_DEPLOYED" => "the environment was never deployed: deploy it to apply isolation",
        "SETTINGS_CHANGED" => {
            "the settings changed since the last deploy or restart: redeploy the environment to apply them"
        }
        "LAST_DEPLOYMENT_FAILED" => {
            "the last deploy or restart failed: redeploy the environment to apply isolation"
        }
        "ENGINE_OUTDATED" => {
            "the last deploy ran on an engine that doesn't apply isolation: update the engine, then redeploy (the deployment log says how)"
        }
        "ENGINE_VERSION_UNKNOWN" => "Qovery can't compare the engine version of the last deploy",
        _ => return None,
    })
}

/// Go `renderNetworkIsolationStatus`: the three lines, without a trailing newline.
pub(crate) fn render_network_isolation_status(status: &NetworkIsolationStatus) -> String {
    let isolation = if status.isolated { "on" } else { "off" };
    let state = state_words(&status.state)
        .unwrap_or("this CLI version doesn't know this state: run qovery upgrade");
    let why = match &status.reason {
        None if status.state == "APPLIED" => {
            "the last deploy or restart applied every rule.".to_string()
        }
        None => "no reason given.".to_string(),
        Some(reason) => format!(
            "{} ({reason})",
            reason_sentence(reason)
                .unwrap_or("this CLI version doesn't know this reason: run qovery upgrade")
        ),
    };
    format!(
        "Network isolation: {isolation}\nStatus: {state} ({})\nWhy: {why}",
        status.state
    )
}

/// Go `json.Marshal(networkIsolationStatus)`: keys in the struct's order, not sorted.
fn network_isolation_status_json(status: &NetworkIsolationStatus) -> String {
    let reason = match &status.reason {
        Some(reason) => go_json(&Value::String(reason.clone())),
        None => "null".to_string(),
    };
    format!(
        "{{\"isolated\":{},\"state\":{},\"reason\":{reason}}}",
        status.isolated,
        go_json(&Value::String(status.state.clone()))
    )
}

/// Go `lenientNetworkIsolationStatus`: a 200 body decodes whatever its content type, `null` or empty is no status.
fn decode_network_isolation_status(body: &[u8]) -> Result<NetworkIsolationStatus, String> {
    if body.is_empty() {
        return Err(NO_NETWORK_ISOLATION_STATUS.to_string());
    }
    serde_json::from_slice::<Option<NetworkIsolationStatus>>(body)
        .map_err(|e| e.to_string())?
        .ok_or_else(|| NO_NETWORK_ISOLATION_STATUS.to_string())
}

/// Go `getNetworkIsolationStatus`; an API error carries its `detail` (`utils.WithAPIErrorDetail`).
pub(crate) fn get_network_isolation_status(
    client: &Client,
    environment_id: &str,
) -> Result<NetworkIsolationStatus, String> {
    let res = client
        .execute(
            Method::GET,
            &format!(
                "/environment/{}/networkIsolationStatus",
                path_escape(environment_id)
            ),
            &[],
            None,
        )
        .map_err(|e| qovery_api::with_api_error_detail(&e.message, &e.body))?;
    decode_network_isolation_status(&res.body)
}

pub(crate) fn isolation() -> Command {
    Command::new("isolation")
        .short("Show whether network isolation is applied to an environment")
        .args(ArgsRule::NoArgs)
        .flag(Flag::string("organization", "Organization Name").short('o'))
        .flag(Flag::string("project", "Project Name").short('p'))
        .flag(Flag::string("environment", "Environment Name").short('e'))
        .flag(Flag::bool("json", "JSON output"))
        .run(run_isolation)
}

fn run_isolation(ctx: &Ctx) {
    telemetry::capture(ctx);
    let client = match client::get_client() {
        Ok(c) => c,
        Err(e) => fail_stderr(e),
    };
    let (_, project_id) = match organization_project_ids(
        &client,
        &ctx.string("organization"),
        &ctx.string("project"),
    ) {
        Ok(ids) => ids,
        Err(e) => fail_stderr(e),
    };

    let environments: Vec<Environment> = match client.list(&format!(
        "/project/{}/environment",
        path_escape(&project_id)
    )) {
        Ok(v) => v,
        Err(e) => fail_stderr(e),
    };

    let environment_name = ctx.string("environment");
    let Some(env) = find_by_name(&environments, &environment_name) else {
        println_error_to_stderr(format!("environment {environment_name} not found"));
        println_info_to_stderr("You can list all environments with: qovery environment list");
        exit(1);
    };

    let status = match get_network_isolation_status(&client, &env.id) {
        Ok(status) => status,
        Err(e) => fail_stderr(e),
    };

    if ctx.bool("json") {
        qovery_log::println(network_isolation_status_json(&status));
        return;
    }
    qovery_log::println(render_network_isolation_status(&status));
}

fn fail_stderr(e: impl std::fmt::Display) -> ! {
    println_error_to_stderr(e);
    exit(1)
}

#[cfg(test)]
mod tests {
    use super::*;

    const REASONS: [(&str, &str); 10] = [
        (
            "BASE_POLICY_ONLY",
            "the environment's rules are applied, not the cluster's allowed namespaces and address ranges (catalog-managed cluster)",
        ),
        (
            "ISOLATION_OFF",
            "isolation is off and nothing is left to remove",
        ),
        (
            "KILL_SWITCH_ON",
            "the cluster's kill switch network.isolation.disable_all_policies is on",
        ),
        (
            "CLUSTER_NOT_SUPPORTED",
            "this cluster's kind doesn't support network isolation",
        ),
        (
            "ARGOCD_DISCOVERED",
            "the environment has apps discovered by ArgoCD, which isolation can't reach",
        ),
        (
            "NEVER_DEPLOYED",
            "the environment was never deployed: deploy it to apply isolation",
        ),
        (
            "SETTINGS_CHANGED",
            "the settings changed since the last deploy or restart: redeploy the environment to apply them",
        ),
        (
            "LAST_DEPLOYMENT_FAILED",
            "the last deploy or restart failed: redeploy the environment to apply isolation",
        ),
        (
            "ENGINE_OUTDATED",
            "the last deploy ran on an engine that doesn't apply isolation: update the engine, then redeploy (the deployment log says how)",
        ),
        (
            "ENGINE_VERSION_UNKNOWN",
            "Qovery can't compare the engine version of the last deploy",
        ),
    ];

    fn status(isolated: bool, state: &str, reason: Option<&str>) -> NetworkIsolationStatus {
        NetworkIsolationStatus {
            isolated,
            state: state.to_string(),
            reason: reason.map(str::to_string),
        }
    }

    #[test]
    fn renders_every_reason() {
        for (reason, sentence) in REASONS {
            assert_eq!(
                render_network_isolation_status(&status(true, "NOT_APPLIED", Some(reason))),
                format!(
                    "Network isolation: on\nStatus: not applied (NOT_APPLIED)\nWhy: {sentence} ({reason})"
                )
            );
        }
    }

    #[test]
    fn renders_every_state() {
        for (state, words) in [
            ("APPLIED", "applied"),
            ("PENDING_REDEPLOY", "waiting for a redeploy"),
            ("NOT_APPLIED", "not applied"),
            ("UNKNOWN", "unknown"),
            (
                "QUARANTINED",
                "this CLI version doesn't know this state: run qovery upgrade",
            ),
        ] {
            assert_eq!(
                render_network_isolation_status(&status(false, state, Some("ISOLATION_OFF"))),
                format!(
                    "Network isolation: off\nStatus: {words} ({state})\nWhy: isolation is off and nothing is left to remove (ISOLATION_OFF)"
                )
            );
        }
    }

    #[test]
    fn renders_null_and_unknown_reasons() {
        assert_eq!(
            render_network_isolation_status(&status(true, "APPLIED", None)),
            "Network isolation: on\nStatus: applied (APPLIED)\nWhy: the last deploy or restart applied every rule."
        );
        assert_eq!(
            render_network_isolation_status(&status(true, "PENDING_REDEPLOY", Some("NEW_REASON"))),
            "Network isolation: on\nStatus: waiting for a redeploy (PENDING_REDEPLOY)\nWhy: this CLI version doesn't know this reason: run qovery upgrade (NEW_REASON)"
        );
    }

    #[test]
    fn renders_null_reason_without_applied() {
        for (state, words) in [
            ("PENDING_REDEPLOY", "waiting for a redeploy"),
            ("NOT_APPLIED", "not applied"),
            ("UNKNOWN", "unknown"),
            (
                "QUARANTINED",
                "this CLI version doesn't know this state: run qovery upgrade",
            ),
        ] {
            assert_eq!(
                render_network_isolation_status(&status(true, state, None)),
                format!("Network isolation: on\nStatus: {words} ({state})\nWhy: no reason given.")
            );
        }
    }

    #[test]
    fn decodes_known_null_and_unknown_values() {
        let cases = [
            (
                r#"{"isolated":true,"state":"PENDING_REDEPLOY","reason":"SETTINGS_CHANGED"}"#,
                status(true, "PENDING_REDEPLOY", Some("SETTINGS_CHANGED")),
            ),
            (
                r#"{"isolated":true,"state":"APPLIED","reason":null}"#,
                status(true, "APPLIED", None),
            ),
            (
                r#"{"isolated":false,"state":"NOT_APPLIED","reason":"NEW_REASON"}"#,
                status(false, "NOT_APPLIED", Some("NEW_REASON")),
            ),
            (
                r#"{"isolated":true,"state":"QUARANTINED","reason":null}"#,
                status(true, "QUARANTINED", None),
            ),
        ];
        for (body, want) in cases {
            assert_eq!(decode_network_isolation_status(body.as_bytes()), Ok(want));
        }
    }

    #[test]
    fn empty_or_null_body_is_no_status() {
        for body in ["", "null"] {
            assert_eq!(
                decode_network_isolation_status(body.as_bytes()),
                Err(NO_NETWORK_ISOLATION_STATUS.to_string())
            );
        }
    }

    #[test]
    fn json_keeps_the_struct_order() {
        assert_eq!(
            network_isolation_status_json(&status(false, "NOT_APPLIED", Some("NEW_REASON"))),
            r#"{"isolated":false,"state":"NOT_APPLIED","reason":"NEW_REASON"}"#
        );
        assert_eq!(
            network_isolation_status_json(&status(true, "APPLIED", None)),
            r#"{"isolated":true,"state":"APPLIED","reason":null}"#
        );
    }
}
