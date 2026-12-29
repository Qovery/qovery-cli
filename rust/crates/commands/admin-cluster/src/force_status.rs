//! `qovery admin cluster force-status`. Port of `cmd/admin_cluster_force_status.go`.

use crate::common::{HttpResponse, Method, go_field, http_request, validate};
use qovery_cobra::{ArgsRule, Command, Ctx, Flag};
use qovery_log::gofmt::{go_marshal, quote};
use serde::Serialize;
use serde_json::Value;
use std::time::Duration;

const REASON_MAX_LENGTH: usize = 500;
const RELEASE_QUEUED_DEPLOYMENTS_STEP: &str = "RELEASE_QUEUED_DEPLOYMENTS";

const LONG: &str = r#"Force the status of the latest deployment of a cluster stuck in a non-final status, when the engine never finished it.

The command first shows what q-core would do, and stops if q-core refuses to force the status.
Otherwise it asks for confirmation, writes the status and prints the next step.

Prefer --status FAILED. When the cluster was meant to run, redeploy it next with "qovery admin cluster deploy".
When it was being stopped or deleted, FAILED writes STOP_ERROR or DELETE_ERROR: stop or delete it again, never deploy it.
Force RUNNING only when the engine logs show that the deployment succeeded.

The reason is required: one line, at most 500 characters.
It shows in the customer's audit log: write no ticket link, no other customer's name and no secret.

Example:
qovery admin cluster force-status --cluster-id <cluster-id> --status FAILED --reason "engine pod OOM-killed, deployment never finished""#;

pub fn command() -> Command {
    Command::new("force-status")
        .short("Force the status of a cluster deployment stuck in a non-final status")
        .long(LONG)
        .args(ArgsRule::NoArgs)
        .flag(
            Flag::string(
                "cluster-id",
                "ID of the cluster whose latest deployment is stuck",
            )
            .required(),
        )
        .flag(Flag::string("status", "Status to force: FAILED (preferred) or RUNNING").required())
        .flag(
            Flag::string(
                "reason",
                "Why the status is forced, shown in the customer's audit log",
            )
            .required(),
        )
        .run(run)
}

#[derive(Debug, Clone, PartialEq)]
pub struct Input {
    cluster_id: String,
    status: String,
    reason: String,
}

fn is_uuid(s: &str) -> bool {
    let bytes = s.as_bytes();
    bytes.len() == 36
        && bytes.iter().enumerate().all(|(i, b)| match i {
            8 | 13 | 18 | 23 => *b == b'-',
            _ => b.is_ascii_hexdigit(),
        })
}

/// `newForceClusterStatusInput`: q-core's rules, applied before any HTTP call.
pub fn new_input(cluster_id: &str, status: &str, reason: &str) -> Result<Input, String> {
    if !is_uuid(cluster_id) {
        return Err(format!(
            "invalid --cluster-id {}: expected a UUID",
            quote(cluster_id)
        ));
    }
    if status != "RUNNING" && status != "FAILED" {
        return Err(format!(
            "invalid --status {}: expected RUNNING or FAILED",
            quote(status)
        ));
    }
    let reason = reason.trim();
    if reason.is_empty() {
        return Err("--reason is required: say why the status is forced".to_string());
    }
    // Kotlin's String.length, which q-core checks the reason with
    let length = reason.encode_utf16().count();
    if length > REASON_MAX_LENGTH {
        return Err(format!(
            "--reason is too long: {length} characters, at most {REASON_MAX_LENGTH}"
        ));
    }
    if reason.contains(['\r', '\n', '\x1b']) {
        return Err("--reason must be a single line, without CR, LF or ESC".to_string());
    }
    Ok(Input {
        cluster_id: cluster_id.to_string(),
        status: status.to_string(),
        reason: reason.to_string(),
    })
}

#[derive(Debug, Default, Clone, PartialEq)]
pub struct Refusal {
    code: String,
    message: String,
}

#[derive(Debug, Default, Clone, PartialEq)]
pub struct Preview {
    cluster_id: String,
    cluster_name: String,
    organization_id: String,
    organization_name: String,
    deployment_id: String,
    current_status: String,
    desired_status: String,
    is_dry_run: bool,
    operation: Option<String>,
    is_cluster_deployed: bool,
    dispatched: bool,
    last_activity_at: String,
    allowed_after: String,
    would_write: Option<String>,
    replay_steps: Vec<String>,
    refusals: Vec<Refusal>,
}

#[derive(Debug, Default, Clone, PartialEq)]
pub struct ForceResult {
    deployment_id: String,
    previous_status: String,
    status_written: String,
    replayed_steps: Vec<String>,
}

// Go `encoding/json` into a struct: keys match case-insensitively, a null leaves the zero value.
fn string_field(v: &Value, key: &str) -> String {
    go_field(v, key)
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string()
}

fn optional_string_field(v: &Value, key: &str) -> Option<String> {
    go_field(v, key).and_then(Value::as_str).map(str::to_string)
}

fn bool_field(v: &Value, key: &str) -> bool {
    go_field(v, key).and_then(Value::as_bool).unwrap_or(false)
}

fn strings_field(v: &Value, key: &str) -> Vec<String> {
    go_field(v, key)
        .and_then(Value::as_array)
        .map(|items| {
            items
                .iter()
                .map(|i| i.as_str().unwrap_or_default().to_string())
                .collect()
        })
        .unwrap_or_default()
}

fn decode(body: &[u8]) -> Result<Value, String> {
    qovery_log::gojson::go_json_check_valid(body)?;
    serde_json::from_slice(body).map_err(|e| e.to_string())
}

fn decode_preview(body: &[u8]) -> Result<Preview, String> {
    let v = decode(body)?;
    let refusals = go_field(&v, "refusals")
        .and_then(Value::as_array)
        .map(|items| {
            items
                .iter()
                .map(|r| Refusal {
                    code: string_field(r, "code"),
                    message: string_field(r, "message"),
                })
                .collect()
        })
        .unwrap_or_default();
    Ok(Preview {
        cluster_id: string_field(&v, "cluster_id"),
        cluster_name: string_field(&v, "cluster_name"),
        organization_id: string_field(&v, "organization_id"),
        organization_name: string_field(&v, "organization_name"),
        deployment_id: string_field(&v, "deployment_id"),
        current_status: string_field(&v, "current_status"),
        desired_status: string_field(&v, "desired_status"),
        is_dry_run: bool_field(&v, "is_dry_run"),
        operation: optional_string_field(&v, "operation"),
        is_cluster_deployed: bool_field(&v, "is_cluster_deployed"),
        dispatched: bool_field(&v, "dispatched"),
        last_activity_at: string_field(&v, "last_activity_at"),
        allowed_after: string_field(&v, "allowed_after"),
        would_write: optional_string_field(&v, "would_write"),
        replay_steps: strings_field(&v, "replay_steps"),
        refusals,
    })
}

fn decode_result(body: &[u8]) -> Result<ForceResult, String> {
    let v = decode(body)?;
    Ok(ForceResult {
        deployment_id: string_field(&v, "deployment_id"),
        previous_status: string_field(&v, "previous_status"),
        status_written: string_field(&v, "status_written"),
        replayed_steps: strings_field(&v, "replayed_steps"),
    })
}

#[derive(Serialize)]
struct ForceRequest<'a> {
    status: &'a str,
    reason: &'a str,
}

/// `problemDetailOrHint`: [`problem_detail`], or what to do when a 401 or 403 body says nothing.
pub fn problem_detail_or_hint(status: u16, body: &[u8]) -> String {
    let detail = problem_detail(body);
    match status {
        _ if !detail.is_empty() => detail,
        401 => r#"log in again with "qovery auth""#.to_string(),
        403 => "this command needs a Qovery admin account".to_string(),
        _ => detail,
    }
}

/// `problemDetail`: the `detail` of an RFC 9457 problem body, else the whole body.
pub fn problem_detail(body: &[u8]) -> String {
    if let Ok(v) = serde_json::from_slice::<Value>(body)
        && let Some(detail) = go_field(&v, "detail").and_then(Value::as_str)
        && !detail.is_empty()
    {
        return detail.to_string();
    }
    String::from_utf8_lossy(body).trim().to_string()
}

struct Api {
    admin_url: String,
    authorization: String,
}

impl Api {
    fn url(&self, cluster_id: &str) -> String {
        format!(
            "{}/cluster/{}/forceStatus",
            self.admin_url.trim_end_matches('/'),
            qovery_api::gourl::path_escape(cluster_id)
        )
    }

    fn call(
        &self,
        operation: &str,
        method: Method,
        url: &str,
        body: Option<Vec<u8>>,
    ) -> Result<HttpResponse, String> {
        let mut headers = vec![
            ("Authorization", self.authorization.as_str()),
            ("Accept", "application/json"),
        ];
        if body.is_some() {
            headers.push(("Content-Type", "application/json"));
        }
        let res = http_request(method, url, &headers, body, Some(Duration::from_secs(60)))?;
        if !(200..=299).contains(&res.status) {
            let body = &res.body[..res.body.len().min(1 << 20)];
            return Err(format!(
                "{operation} returned {}: {}",
                res.status_line(),
                problem_detail_or_hint(res.status, body)
            ));
        }
        Ok(res)
    }

    fn preview(&self, cluster_id: &str, status: &str) -> Result<Preview, String> {
        let url = format!(
            "{}?status={}",
            self.url(cluster_id),
            qovery_api::gourl::query_escape(status)
        );
        let res = self.call("force-status preview API", Method::GET, &url, None)?;
        decode_preview(&res.body)
    }

    fn force(&self, cluster_id: &str, status: &str, reason: &str) -> Result<ForceResult, String> {
        let body = go_marshal(&ForceRequest { status, reason });
        let res = self.call(
            "force-status API",
            Method::POST,
            &self.url(cluster_id),
            Some(body.into_bytes()),
        )?;
        decode_result(&res.body)
    }
}

fn yes_no(value: bool) -> &'static str {
    if value { "yes" } else { "no" }
}

fn value_or(value: &Option<String>, fallback: &str) -> String {
    match value {
        Some(v) if !v.is_empty() => v.clone(),
        _ => fallback.to_string(),
    }
}

fn steps_or_none(steps: &[String]) -> String {
    if steps.is_empty() {
        "none".to_string()
    } else {
        steps.join(", ")
    }
}

/// `forceClusterStatusNextStep`: the next step, and whether it deploys the cluster. Never after a stop or a
/// delete, since a deploy would undo what the customer asked for.
pub fn next_step(cluster_id: &str, status_written: &str) -> (String, bool) {
    match status_written {
        "RUNNING" | "FAILED" => {
            let current_status = if status_written == "FAILED" {
                "DEPLOYMENT_ERROR"
            } else {
                "DEPLOYED"
            };
            (
                format!(
                    "Next step: qovery admin cluster deploy -f ClusterId={cluster_id} -f CurrentStatus={current_status} --disable-dry-run"
                ),
                true,
            )
        }
        "STOP_ERROR" => (
            "Next step: stop the cluster again, from the Console. Don't deploy it: its last run was a stop.".to_string(),
            false,
        ),
        "DELETE_ERROR" => (
            "Next step: delete the cluster again, from the Console. Don't deploy it: its last run was a delete.".to_string(),
            false,
        ),
        other => (
            format!(
                "Next step: check the cluster in the Console before any deploy: q-core wrote the status {other}."
            ),
            false,
        ),
    }
}

/// `withoutHiddenCharacters`: keeps customer-controlled text from moving the cursor, recoloring the terminal
/// or reordering and hiding what the operator reads (bidi and zero-width format characters).
pub fn without_hidden_characters(text: &str) -> String {
    text.chars()
        .filter(|c| !c.is_control() && !is_hidden_format_character(*c))
        .collect()
}

/// `isHiddenFormatCharacter`.
pub fn is_hidden_format_character(c: char) -> bool {
    matches!(c, '\u{200B}'..='\u{200F}' | '\u{202A}'..='\u{202E}' | '\u{2060}'..='\u{2064}' | '\u{2066}'..='\u{2069}' | '\u{FEFF}')
}

fn line(label: &str, value: &str) -> String {
    format!("{label:<21}{value}")
}

/// `printForceClusterStatusPreview`.
pub fn preview_lines(p: &Preview) -> Vec<String> {
    vec![
        line(
            "Cluster:",
            &format!(
                "{} ({})",
                without_hidden_characters(&p.cluster_name),
                p.cluster_id
            ),
        ),
        line(
            "Organization:",
            &format!(
                "{} ({})",
                without_hidden_characters(&p.organization_name),
                p.organization_id
            ),
        ),
        line("Deployment:", &p.deployment_id),
        line("Current status:", &p.current_status),
        line("Desired status:", &p.desired_status),
        line("Dry run:", yes_no(p.is_dry_run)),
        line("Operation:", &value_or(&p.operation, "unknown")),
        line("Deployed once:", yes_no(p.is_cluster_deployed)),
        line("Reached an engine:", yes_no(p.dispatched)),
        line("Last activity:", &p.last_activity_at),
        line("Force allowed after:", &p.allowed_after),
        line("Status to write:", &value_or(&p.would_write, "none")),
        line("Steps to run:", &steps_or_none(&p.replay_steps)),
    ]
}

/// `forceClusterStatus`.
fn force_cluster_status(api: &Api, input: &Input) -> Result<(), String> {
    let out = qovery_log::println;
    let preview = api.preview(&input.cluster_id, &input.status)?;
    for l in preview_lines(&preview) {
        out(l);
    }

    if !preview.refusals.is_empty() {
        out("q-core refuses to force the status:".to_string());
        for refusal in &preview.refusals {
            out(format!(
                "- {}: {}",
                without_hidden_characters(&refusal.code),
                without_hidden_characters(&refusal.message)
            ));
        }
        return Err(format!(
            "the status of cluster {} was not forced",
            input.cluster_id
        ));
    }

    out(line("Reason:", &input.reason));
    out("Warning: the reason shows in the customer's audit log. It must hold no ticket link, no other customer's name and no secret.".to_string());
    if input.status == "FAILED" && !preview.is_cluster_deployed {
        out("Warning: this cluster was never deployed. Once FAILED, it is a target of \"qovery admin delete-cluster-undeployed-in-error\" and of the failed-cluster owner email until it is redeployed.".to_string());
    }
    out(format!(
        "Do you want to force the status {} on cluster {}?",
        input.status, input.cluster_id
    ));
    if !validate("force status") {
        out("Exiting: Validation failed".to_string());
        return Ok(());
    }

    let result = api.force(&input.cluster_id, &input.status, &input.reason)?;
    out(format!(
        "Status written: {} (was {}) on deployment {}",
        result.status_written, result.previous_status, result.deployment_id
    ));
    out(format!(
        "Steps run: {}",
        steps_or_none(&result.replayed_steps)
    ));
    let (next, deploys) = next_step(&input.cluster_id, &result.status_written);
    let released = |steps: &[String]| steps.iter().any(|s| s == RELEASE_QUEUED_DEPLOYMENTS_STEP);
    if released(&preview.replay_steps) && !released(&result.replayed_steps) {
        let mut warning =
            "Warning: the queued environment deployments of this cluster were not released."
                .to_string();
        if deploys {
            warning.push_str(" Deploying the cluster (next step) releases them.");
        }
        out(warning);
    }
    out(next);
    Ok(())
}

fn run(ctx: &Ctx) {
    qovery_core::telemetry::capture(ctx);
    let input = new_input(
        &ctx.string("cluster-id"),
        &ctx.string("status"),
        &ctx.string("reason"),
    )
    .unwrap_or_else(|e| qovery_core::exit_with_error(e));
    let authorization =
        crate::common::authorization().unwrap_or_else(|e| qovery_core::exit_with_error(e));
    let api = Api {
        admin_url: crate::common::admin_url(),
        authorization,
    };
    if let Err(e) = force_cluster_status(&api, &input) {
        qovery_core::exit_with_error(e);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const CLUSTER_ID: &str = "11111111-1111-1111-1111-111111111111";

    #[test]
    fn new_input_refuses_bad_input() {
        let long = "é".repeat(501);
        let with_path = format!("{CLUSTER_ID}/../x");
        let astral = "🚀".repeat(251);
        let cases: &[(&str, &str, &str, &str)] = &[
            (
                "cluster-1",
                "FAILED",
                "stuck",
                "invalid --cluster-id \"cluster-1\": expected a UUID",
            ),
            (&with_path, "FAILED", "stuck", "expected a UUID"),
            (
                CLUSTER_ID,
                "failed",
                "stuck",
                "invalid --status \"failed\": expected RUNNING or FAILED",
            ),
            (CLUSTER_ID, "STOPPED", "stuck", "expected RUNNING or FAILED"),
            (CLUSTER_ID, "FAILED", "", "--reason is required"),
            (CLUSTER_ID, "RUNNING", " \t ", "--reason is required"),
            (
                CLUSTER_ID,
                "FAILED",
                &long,
                "--reason is too long: 501 characters, at most 500",
            ),
            (
                CLUSTER_ID,
                "FAILED",
                &astral,
                "--reason is too long: 502 characters, at most 500",
            ),
            (
                CLUSTER_ID,
                "FAILED",
                "first\nsecond",
                "--reason must be a single line",
            ),
            (
                CLUSTER_ID,
                "FAILED",
                "first\rsecond",
                "--reason must be a single line",
            ),
            (
                CLUSTER_ID,
                "FAILED",
                "red \x1b[31m",
                "--reason must be a single line",
            ),
        ];
        for (cluster_id, status, reason, error) in cases {
            let err = new_input(cluster_id, status, reason).unwrap_err();
            assert!(err.contains(error), "{err:?} should contain {error:?}");
        }
    }

    #[test]
    fn new_input_trims_the_reason() {
        for reason in ["é".repeat(500), "🚀".repeat(250)] {
            for status in ["RUNNING", "FAILED"] {
                let input = new_input(&CLUSTER_ID.to_uppercase(), status, &format!("  {reason}\n"))
                    .unwrap();
                assert_eq!(input.status, status);
                assert_eq!(input.reason, reason);
            }
        }
    }

    #[test]
    fn problem_details() {
        assert_eq!(
            problem_detail(br#"{"status": 409, "detail": "read the preview again"}"#),
            "read the preview again"
        );
        assert_eq!(problem_detail(br#"{"status": 500}"#), r#"{"status": 500}"#);
        assert_eq!(problem_detail(b" forbidden \n"), "forbidden");
    }

    #[test]
    fn preview_is_printed_with_aligned_labels() {
        let preview = decode_preview(
            br#"{"cluster_id": "c", "cluster_name": "production", "organization_id": "o", "ORGANIZATION_NAME": "acme",
                 "operation": null, "is_cluster_deployed": true, "would_write": "FAILED", "replay_steps": ["A", "B"]}"#,
        )
        .unwrap();
        let lines = preview_lines(&preview);
        assert_eq!(lines[0], "Cluster:             production (c)");
        assert_eq!(lines[1], "Organization:        acme (o)");
        assert_eq!(lines[6], "Operation:           unknown");
        assert_eq!(lines[7], "Deployed once:       yes");
        assert_eq!(lines[11], "Status to write:     FAILED");
        assert_eq!(lines[12], "Steps to run:        A, B");
    }

    #[test]
    fn request_body_escapes_like_go() {
        let body = go_marshal(&ForceRequest {
            status: "FAILED",
            reason: r#"engine "OOM" <killed> & retried, déploiement"#,
        });
        assert_eq!(
            body,
            r#"{"status":"FAILED","reason":"engine \"OOM\" \u003ckilled\u003e \u0026 retried, déploiement"}"#
        );
    }

    #[test]
    fn next_steps() {
        let cases = [
            (
                "RUNNING",
                "Next step: qovery admin cluster deploy -f ClusterId=c -f CurrentStatus=DEPLOYED --disable-dry-run",
                true,
            ),
            (
                "FAILED",
                "Next step: qovery admin cluster deploy -f ClusterId=c -f CurrentStatus=DEPLOYMENT_ERROR --disable-dry-run",
                true,
            ),
            (
                "STOP_ERROR",
                "Next step: stop the cluster again, from the Console. Don't deploy it: its last run was a stop.",
                false,
            ),
            (
                "DELETE_ERROR",
                "Next step: delete the cluster again, from the Console. Don't deploy it: its last run was a delete.",
                false,
            ),
            (
                "CANCELED",
                "Next step: check the cluster in the Console before any deploy: q-core wrote the status CANCELED.",
                false,
            ),
        ];
        for (status, line, deploys) in cases {
            assert_eq!(
                next_step("c", status),
                (line.to_string(), deploys),
                "{status}"
            );
        }
    }

    #[test]
    fn hints_for_empty_401_and_403() {
        assert_eq!(
            problem_detail_or_hint(401, b""),
            r#"log in again with "qovery auth""#
        );
        assert_eq!(
            problem_detail_or_hint(403, b" "),
            "this command needs a Qovery admin account"
        );
        assert_eq!(problem_detail_or_hint(403, b"denied"), "denied");
        assert_eq!(problem_detail_or_hint(404, b""), "");
    }

    #[test]
    fn hidden_characters_are_stripped() {
        assert_eq!(
            without_hidden_characters(
                "ac\u{7}me\u{9b}\x1b[31m\u{202E}x\u{200B}\u{2066}\u{FEFF}\u{2060}"
            ),
            "acme[31mx"
        );
        for c in [
            '\u{200B}', '\u{200F}', '\u{202A}', '\u{202E}', '\u{2060}', '\u{2064}', '\u{2066}',
            '\u{2069}', '\u{FEFF}',
        ] {
            assert!(is_hidden_format_character(c), "{c:?} must be stripped");
        }
        for c in [
            'a', 'é', '\u{200A}', '\u{2010}', '\u{2065}', '\u{206A}', '🚀',
        ] {
            assert!(!is_hidden_format_character(c), "{c:?} must be kept");
        }
    }
}
