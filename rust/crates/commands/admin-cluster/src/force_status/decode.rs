//! `json.Unmarshal` into the Go structs of `cmd/admin_cluster_force_status.go`: a value of the wrong type fails
//! with Go's message instead of falling back to a default that could let the command write.

use super::{ForceResult, Preview, Refusal};
use serde::de::{Deserialize, Deserializer, MapAccess, Visitor};
use serde_json::value::RawValue;
use std::fmt;

/// Object entries in document order, duplicates kept: Go fails on the first wrong type, even when a later
/// duplicate is valid. Keys are read raw: serde refuses a lone surrogate escape in a key as in a value.
struct Entries(Vec<(String, Box<RawValue>)>);

impl<'de> Deserialize<'de> for Entries {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        struct V;
        impl<'de> Visitor<'de> for V {
            type Value = Entries;
            fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
                f.write_str("a JSON object")
            }
            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Entries, A::Error> {
                let mut entries = Vec::new();
                while let Some((key, value)) = map.next_entry::<Box<RawValue>, Box<RawValue>>()? {
                    entries.push((unquote(key.get()), value));
                }
                Ok(Entries(entries))
            }
        }
        d.deserialize_map(V)
    }
}

/// Where a value goes, as Go names it: only a struct field gets the "Go struct field" prefix.
enum Target {
    Document,
    Field(String),
    Element(String),
}

impl fmt::Display for Target {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        match self {
            Target::Document => f.write_str("Go value"),
            Target::Field(path) => write!(f, "Go struct field {path}"),
            Target::Element(path) => f.write_str(path),
        }
    }
}

fn kind(raw: &RawValue) -> &'static str {
    match raw.get().trim_start().as_bytes().first() {
        Some(b'{') => "object",
        Some(b'[') => "array",
        Some(b'"') => "string",
        Some(b't' | b'f') => "bool",
        Some(b'n') => "null",
        _ => "number",
    }
}

fn type_error(raw: &RawValue, target: &Target, go_type: &str) -> String {
    let kind = kind(raw);
    format!("json: cannot unmarshal {kind} into {target} of type {go_type}")
}

fn parse<T: serde::de::DeserializeOwned>(raw: &RawValue) -> Result<T, String> {
    serde_json::from_str(raw.get()).map_err(|e| e.to_string())
}

/// Go's `unquote` of a string literal that `go_json_check_valid` accepted: a lone or mismatched surrogate
/// escape becomes U+FFFD, where serde refuses the whole document.
fn unquote(literal: &str) -> String {
    let literal = literal.trim();
    let mut rest = literal
        .strip_prefix('"')
        .and_then(|l| l.strip_suffix('"'))
        .unwrap_or(literal);
    let mut out = String::with_capacity(rest.len());
    while let Some(i) = rest.find('\\') {
        out.push_str(&rest[..i]);
        let escape = &rest[i + 1..];
        let (c, len) = match escape.bytes().next() {
            Some(b'b') => ('\u{8}', 1),
            Some(b'f') => ('\u{c}', 1),
            Some(b'n') => ('\n', 1),
            Some(b'r') => ('\r', 1),
            Some(b't') => ('\t', 1),
            Some(b'u') => unicode_escape(escape),
            Some(other) => (char::from(other), 1),
            None => break,
        };
        out.push(c);
        rest = escape.get(len..).unwrap_or_default();
    }
    out.push_str(rest);
    out
}

/// The character of the `\uXXXX` escape that `escape` starts (at its `u`), joined with a following `\uXXXX`
/// when the two form a surrogate pair, and the length it takes in `escape`.
fn unicode_escape(escape: &str) -> (char, usize) {
    let hex = |s: &str| {
        let digits = s.get(..4)?;
        if !digits.bytes().all(|b| b.is_ascii_hexdigit()) {
            return None;
        }
        u32::from_str_radix(digits, 16).ok()
    };
    let Some(first) = escape.get(1..).and_then(hex) else {
        return ('\u{FFFD}', 1);
    };
    let second = escape
        .get(5..)
        .and_then(|s| s.strip_prefix("\\u"))
        .and_then(hex);
    if let Some(second) = second
        && (0xD800..0xDC00).contains(&first)
        && (0xDC00..0xE000).contains(&second)
    {
        let pair = 0x10000 + ((first - 0xD800) << 10) + (second - 0xDC00);
        return (char::from_u32(pair).unwrap_or('\u{FFFD}'), 11);
    }
    (char::from_u32(first).unwrap_or('\u{FFFD}'), 5)
}

/// `None` for a null, which leaves a Go `string` unchanged and resets a `*string`.
fn string(raw: &RawValue, target: &Target) -> Result<Option<String>, String> {
    match kind(raw) {
        "null" => Ok(None),
        "string" => Ok(Some(unquote(raw.get()))),
        _ => Err(type_error(raw, target, "string")),
    }
}

fn boolean(raw: &RawValue, target: &Target) -> Result<Option<bool>, String> {
    match kind(raw) {
        "null" => Ok(None),
        "bool" => parse(raw).map(Some),
        _ => Err(type_error(raw, target, "bool")),
    }
}

fn entries(
    raw: &RawValue,
    target: &Target,
    go_type: &str,
) -> Result<Vec<(String, Box<RawValue>)>, String> {
    match kind(raw) {
        "null" => Ok(Vec::new()),
        "object" => parse::<Entries>(raw).map(|e| e.0),
        _ => Err(type_error(raw, target, go_type)),
    }
}

/// The elements of an array field, each with its target.
fn elements(
    raw: &RawValue,
    path: &str,
    go_type: &str,
) -> Result<Vec<(Target, Box<RawValue>)>, String> {
    let items: Vec<Box<RawValue>> = match kind(raw) {
        "null" => Vec::new(),
        "array" => parse(raw)?,
        _ => return Err(type_error(raw, &Target::Field(path.to_string()), go_type)),
    };
    Ok(items
        .into_iter()
        .enumerate()
        .map(|(i, item)| (Target::Element(format!("{path}.{i}")), item))
        .collect())
}

fn strings(raw: &RawValue, path: &str) -> Result<Vec<String>, String> {
    let mut out = Vec::new();
    for (target, item) in elements(raw, path, "[]string")? {
        out.push(string(&item, &target)?.unwrap_or_default());
    }
    Ok(out)
}

fn refusals(raw: &RawValue, path: &str) -> Result<Vec<Refusal>, String> {
    let mut out = Vec::new();
    for (target, item) in elements(raw, path, "[]cmd.forceClusterStatusRefusal")? {
        let mut refusal = Refusal::default();
        for (key, v) in entries(&item, &target, "cmd.forceClusterStatusRefusal")? {
            let field = Target::Field(format!("{path}.{}.{key}", out.len()));
            match key.to_ascii_lowercase().as_str() {
                "code" => set(&mut refusal.code, string(&v, &field)?),
                "message" => set(&mut refusal.message, string(&v, &field)?),
                _ => {}
            }
        }
        out.push(refusal);
    }
    Ok(out)
}

fn set<T>(slot: &mut T, value: Option<T>) {
    if let Some(value) = value {
        *slot = value;
    }
}

fn document(body: &[u8], go_struct: &str) -> Result<Vec<(String, Box<RawValue>)>, String> {
    qovery_log::gojson::go_json_check_valid(body)?;
    // Go replaces the invalid UTF-8 of a string, serde refuses it
    let text = String::from_utf8_lossy(body);
    let raw: Box<RawValue> = serde_json::from_str(&text).map_err(|e| e.to_string())?;
    entries(&raw, &Target::Document, &format!("cmd.{go_struct}"))
}

pub fn preview(body: &[u8]) -> Result<Preview, String> {
    let go_struct = "forceClusterStatusPreview";
    let mut p = Preview::default();
    for (key, v) in document(body, go_struct)? {
        let path = format!("{go_struct}.{key}");
        let field = Target::Field(path.clone());
        match key.to_ascii_lowercase().as_str() {
            "cluster_id" => set(&mut p.cluster_id, string(&v, &field)?),
            "cluster_name" => set(&mut p.cluster_name, string(&v, &field)?),
            "organization_id" => set(&mut p.organization_id, string(&v, &field)?),
            "organization_name" => set(&mut p.organization_name, string(&v, &field)?),
            "deployment_id" => set(&mut p.deployment_id, string(&v, &field)?),
            "current_status" => set(&mut p.current_status, string(&v, &field)?),
            "desired_status" => set(&mut p.desired_status, string(&v, &field)?),
            "is_dry_run" => set(&mut p.is_dry_run, boolean(&v, &field)?),
            "operation" => p.operation = string(&v, &field)?,
            "is_cluster_deployed" => set(&mut p.is_cluster_deployed, boolean(&v, &field)?),
            "dispatched" => set(&mut p.dispatched, boolean(&v, &field)?),
            "last_activity_at" => set(&mut p.last_activity_at, string(&v, &field)?),
            "allowed_after" => set(&mut p.allowed_after, string(&v, &field)?),
            "would_write" => p.would_write = string(&v, &field)?,
            "replay_steps" => p.replay_steps = strings(&v, &path)?,
            "refusals" => p.refusals = refusals(&v, &path)?,
            _ => {}
        }
    }
    Ok(p)
}

/// `problemDetail`'s `json.Unmarshal` into `struct { Detail string }`: `None` when Go's fails.
pub fn detail(body: &[u8]) -> Option<String> {
    let mut detail = String::new();
    for (key, v) in document(body, "problem").ok()? {
        if key.eq_ignore_ascii_case("detail") {
            set(&mut detail, string(&v, &Target::Document).ok()?);
        }
    }
    Some(detail)
}

pub fn result(body: &[u8]) -> Result<ForceResult, String> {
    let go_struct = "forceClusterStatusResult";
    let mut r = ForceResult::default();
    for (key, v) in document(body, go_struct)? {
        let path = format!("{go_struct}.{key}");
        let field = Target::Field(path.clone());
        match key.to_ascii_lowercase().as_str() {
            // not printed, but Go decodes them and fails on a wrong type
            "cluster_id" | "organization_id" => {
                string(&v, &field)?;
            }
            "deployment_id" => set(&mut r.deployment_id, string(&v, &field)?),
            "previous_status" => set(&mut r.previous_status, string(&v, &field)?),
            "status_written" => set(&mut r.status_written, string(&v, &field)?),
            "replayed_steps" => r.replayed_steps = strings(&v, &path)?,
            _ => {}
        }
    }
    Ok(r)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn malformed_previews_fail_like_go() {
        let cases = [
            (
                "<html>",
                "invalid character '<' looking for beginning of value",
            ),
            (r#"{"a": "b"#, "unexpected end of JSON input"),
            (
                "[]",
                "json: cannot unmarshal array into Go value of type cmd.forceClusterStatusPreview",
            ),
            (
                r#""text""#,
                "json: cannot unmarshal string into Go value of type cmd.forceClusterStatusPreview",
            ),
            (
                "42",
                "json: cannot unmarshal number into Go value of type cmd.forceClusterStatusPreview",
            ),
            (
                "true",
                "json: cannot unmarshal bool into Go value of type cmd.forceClusterStatusPreview",
            ),
            (
                r#"{"refusals": "none"}"#,
                "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.refusals of type []cmd.forceClusterStatusRefusal",
            ),
            (
                r#"{"refusals": {}}"#,
                "json: cannot unmarshal object into Go struct field forceClusterStatusPreview.refusals of type []cmd.forceClusterStatusRefusal",
            ),
            (
                r#"{"refusals": [null, "x"]}"#,
                "json: cannot unmarshal string into forceClusterStatusPreview.refusals.1 of type cmd.forceClusterStatusRefusal",
            ),
            (
                r#"{"refusals": [{"code": 1}]}"#,
                "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.refusals.0.code of type string",
            ),
            (
                r#"{"refusals": [{"message": []}]}"#,
                "json: cannot unmarshal array into Go struct field forceClusterStatusPreview.refusals.0.message of type string",
            ),
            (
                r#"{"is_cluster_deployed": "false"}"#,
                "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.is_cluster_deployed of type bool",
            ),
            (
                r#"{"is_dry_run": 0}"#,
                "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.is_dry_run of type bool",
            ),
            (
                r#"{"dispatched": {}}"#,
                "json: cannot unmarshal object into Go struct field forceClusterStatusPreview.dispatched of type bool",
            ),
            (
                r#"{"cluster_id": false}"#,
                "json: cannot unmarshal bool into Go struct field forceClusterStatusPreview.cluster_id of type string",
            ),
            (
                r#"{"operation": 1}"#,
                "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.operation of type string",
            ),
            (
                r#"{"would_write": []}"#,
                "json: cannot unmarshal array into Go struct field forceClusterStatusPreview.would_write of type string",
            ),
            (
                r#"{"replay_steps": "x"}"#,
                "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.replay_steps of type []string",
            ),
            (
                r#"{"replay_steps": ["x", 2]}"#,
                "json: cannot unmarshal number into forceClusterStatusPreview.replay_steps.1 of type string",
            ),
            (
                r#"{"Refusals": "none"}"#,
                "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.Refusals of type []cmd.forceClusterStatusRefusal",
            ),
            (
                r#"{"refusals": "none", "refusals": []}"#,
                "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.refusals of type []cmd.forceClusterStatusRefusal",
            ),
            (
                r#"{"dispatched": 1, "cluster_id": 2}"#,
                "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.dispatched of type bool",
            ),
        ];
        for (body, error) in cases {
            assert_eq!(preview(body.as_bytes()).unwrap_err(), error, "{body}");
        }
    }

    #[test]
    fn malformed_results_fail_like_go() {
        let cases = [
            (
                "[]",
                "json: cannot unmarshal array into Go value of type cmd.forceClusterStatusResult",
            ),
            (
                r#"{"cluster_id": 1}"#,
                "json: cannot unmarshal number into Go struct field forceClusterStatusResult.cluster_id of type string",
            ),
            (
                r#"{"organization_id": 1}"#,
                "json: cannot unmarshal number into Go struct field forceClusterStatusResult.organization_id of type string",
            ),
            (
                r#"{"status_written": true}"#,
                "json: cannot unmarshal bool into Go struct field forceClusterStatusResult.status_written of type string",
            ),
            (
                r#"{"replayed_steps": [1]}"#,
                "json: cannot unmarshal number into forceClusterStatusResult.replayed_steps.0 of type string",
            ),
        ];
        for (body, error) in cases {
            assert_eq!(result(body.as_bytes()).unwrap_err(), error, "{body}");
        }
    }

    #[test]
    fn every_field_is_decoded() {
        let p = preview(
            br#"{"cluster_id": "c", "cluster_name": "n", "organization_id": "o", "organization_name": "on",
                 "deployment_id": "d", "current_status": "DEPLOYING", "desired_status": "RUNNING", "is_dry_run": true,
                 "operation": "CLUSTER", "is_cluster_deployed": true, "dispatched": true, "last_activity_at": "l",
                 "allowed_after": "a", "would_write": "FAILED", "replay_steps": ["s", null],
                 "refusals": [{"code": "C", "message": "m", "other": 1}, null], "unknown": {"x": [1]}}"#,
        )
        .unwrap();
        let refusal = Refusal {
            code: "C".to_string(),
            message: "m".to_string(),
        };
        let expected = Preview {
            cluster_id: "c".to_string(),
            cluster_name: "n".to_string(),
            organization_id: "o".to_string(),
            organization_name: "on".to_string(),
            deployment_id: "d".to_string(),
            current_status: "DEPLOYING".to_string(),
            desired_status: "RUNNING".to_string(),
            is_dry_run: true,
            operation: Some("CLUSTER".to_string()),
            is_cluster_deployed: true,
            dispatched: true,
            last_activity_at: "l".to_string(),
            allowed_after: "a".to_string(),
            would_write: Some("FAILED".to_string()),
            replay_steps: vec!["s".to_string(), String::new()],
            refusals: vec![refusal, Refusal::default()],
        };
        assert_eq!(p, expected);

        let r = result(
            br#"{"cluster_id": "c", "organization_id": "o", "deployment_id": "d",
                 "previous_status": "p", "STATUS_WRITTEN": "w", "replayed_steps": ["s"]}"#,
        )
        .unwrap();
        let expected = ForceResult {
            deployment_id: "d".to_string(),
            previous_status: "p".to_string(),
            status_written: "w".to_string(),
            replayed_steps: vec!["s".to_string()],
        };
        assert_eq!(r, expected);
    }

    #[test]
    fn strings_decode_like_go() {
        let cases = [
            (r#""\ud800""#, "\u{FFFD}"),
            (r#""\udc00""#, "\u{FFFD}"),
            (
                r#""a\ud800b\udc00c\ud83d\ude80d""#,
                "a\u{FFFD}b\u{FFFD}c🚀d",
            ),
            (r#""\ud800\ud83d\ude80""#, "\u{FFFD}🚀"),
            (r#""\udc00\ud800""#, "\u{FFFD}\u{FFFD}"),
            (r#""\ud800\u0041""#, "\u{FFFD}A"),
            (r#""\ud800\\u0041""#, "\u{FFFD}\\u0041"),
            (r#""\uDBFF\uDFFF""#, "\u{10FFFF}"),
            (r#""\"\\\/\b\f\n\r\t é\u00e9""#, "\"\\/\u{8}\u{c}\n\r\t éé"),
        ];
        for (literal, expected) in cases {
            let body = format!(
                r#"{{"cluster_name": {literal}, "replay_steps": [{literal}], "refusals": [{{"message": {literal}}}]}}"#
            );
            let p = preview(body.as_bytes()).unwrap();
            assert_eq!(p.cluster_name, expected, "{literal}");
            assert_eq!(p.replay_steps, [expected], "{literal}");
            assert_eq!(p.refusals[0].message, expected, "{literal}");
            let r = result(format!(r#"{{"status_written": {literal}}}"#).as_bytes()).unwrap();
            assert_eq!(r.status_written, expected, "{literal}");
        }
    }

    #[test]
    fn keys_are_unquoted_like_go() {
        let p = preview(br#"{"cluster_n\u0061me": "x", "cluster_\ud800name": 1, "refusals": [{"co\udc00de": 1}]}"#)
            .unwrap();
        assert_eq!(p.cluster_name, "x");
        assert_eq!(p.refusals, [Refusal::default()]);
    }

    #[test]
    fn problem_details_decode_like_go() {
        let cases = [
            (
                r#"{"detail": "Cluster \ud800 not found"}"#,
                Some("Cluster \u{FFFD} not found"),
            ),
            (r#"{"detail": "a", "DETAIL": "b"}"#, Some("b")),
            (r#"{"detail": null}"#, Some("")),
            (r#"{"status": 500}"#, Some("")),
            (r#"{"detail": 5}"#, None),
            (r#"["detail"]"#, None),
            ("forbidden", None),
        ];
        for (body, expected) in cases {
            assert_eq!(detail(body.as_bytes()).as_deref(), expected, "{body}");
        }
    }

    #[test]
    fn a_null_keeps_the_zero_value() {
        let body = br#"{"cluster_id": null, "is_dry_run": null, "refusals": null}"#;
        assert_eq!(preview(body).unwrap(), Preview::default());
    }
}
