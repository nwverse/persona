//! Replay `sessioncache.ResolveInfo` from an already scoped snapshot. No list lookup,
//! deletion, manager call or clock read is performed here.

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use serde_json::{Value, json, value::RawValue};

use super::{Code, INVALID, Object, Reader, Status, deleted, matches_target, object, read_only_caps};
use crate::ids_wire::SessionID;
use crate::projection_input::{Record, SessionKey, Time, record};
use crate::state::utc_timestamp;

#[derive(Deserialize)]
#[serde(transparent)]
struct ManagerId(String);

#[derive(Deserialize)]
struct CallError {
    code: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request<'a> {
    target: Record<SessionKey>,
    owner: ManagerId,
    listed: bool,
    #[serde(borrow)]
    row: Option<&'a RawValue>,
    #[serde(default, borrow, deserialize_with = "supplied_body")]
    raw_body: Option<&'a RawValue>,
    call_error: Option<Record<CallError>>,
    #[serde(default)]
    deleted_ledger: BTreeMap<SessionID, Time>,
}

// An explicit JSON null is a real, non-object node reply. Only omission means
// that the RPC failed before producing a body.
fn supplied_body<'de, D: serde::Deserializer<'de>>(d: D) -> Result<Option<&'de RawValue>, D::Error> {
    <&RawValue>::deserialize(d).map(Some)
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Outcome {
    Deleted,
    Hidden,
    IdentityMismatch,
    RpcError,
    Passthrough,
    ArchivedSnapshot,
    ArchivedOverlay,
    SynthesizedUnlisted,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum MappedCode {
    ConversationDeleted,
    SessionHidden,
    InvalidSessionInfo,
}

#[derive(Serialize)]
struct Response<T> {
    outcome: Outcome,
    http_status: u16,
    #[serde(flatten)]
    payload: T,
}

#[derive(Serialize)]
struct Refusal {
    code: MappedCode,
}

#[derive(Serialize)]
struct Reply<T> {
    body: T,
}

fn encode(payload: impl Serialize) -> Result<String, &'static str> {
    serde_json::to_string(&payload).map_err(|_| INVALID)
}

fn refuse(code: MappedCode) -> Result<String, &'static str> {
    let (outcome, http_status) = match code {
        MappedCode::ConversationDeleted => (Outcome::Deleted, 410),
        MappedCode::SessionHidden => (Outcome::Hidden, 404),
        MappedCode::InvalidSessionInfo => (Outcome::IdentityMismatch, 502),
    };
    encode(Response {
        outcome,
        http_status,
        payload: Refusal { code },
    })
}

fn reply(outcome: Outcome, body: impl Serialize) -> Result<String, &'static str> {
    encode(Response {
        outcome,
        http_status: 200,
        payload: Reply { body },
    })
}

fn yes(obj: &Object, key: &str) -> bool {
    obj.get(key).is_some_and(|v| v == true)
}

fn instant(obj: &Object, key: &str) -> Option<Time> {
    utc_timestamp(obj.get(key)?.as_str()?).map(Time)
}

// A blocked external terminal with no answerable work is also finished for
// SessionHiddenByDeletion. A future status must not be mistaken for "unknown".
fn finished(row: &Object) -> bool {
    match Status::read(row) {
        Status::Offline | Status::Finished => true,
        Status::Blocked
            if matches!(
                row.get("source_kind").and_then(Value::as_str),
                Some("claude_bg" | "claude_cli")
            ) =>
        {
            let caps = row.get("capabilities").unwrap_or(&Value::Null);
            let any = |key: &str, flag: &str, expected: bool| {
                row.get(key)
                    .and_then(Value::as_array)
                    .is_some_and(|rows| rows.iter().any(|item| (item[flag] == true) == expected))
            };
            caps["approve"] != true
                && caps["terminal"] != true
                && !yes(row, "background_working")
                && !yes(row, "background_waiting")
                && !row.get("state").is_some_and(|v| v == "working")
                && !any("background", "daemon", false)
                && !any("subagents", "running", true)
                && !any("workflows", "running", true)
        }
        _ => false,
    }
}

fn hidden(row: &Object, request: &Request<'_>) -> bool {
    let alias = row.get("agent").is_some_and(|v| v == "agy")
        && row
            .get("pane_id")
            .and_then(Value::as_str)
            .is_some_and(|v| !v.is_empty());
    let id = row
        .get("aliases")
        .filter(|_| alias)
        .and_then(|v| v[0].as_str())
        .map(SessionID::new);
    let Some(&at) = request
        .deleted_ledger
        .get(id.as_ref().unwrap_or(&request.target.session_id))
    else {
        return false;
    };
    !yes(row, "assistant")
        && !yes(row, "starting")
        && row.get("pending_interactions").is_none_or(|v| v == 0)
        && finished(row)
        && ["archive_changed_at", "updated_at"]
            .into_iter()
            .all(|k| instant(row, k).is_none_or(|time| time <= at))
}

fn fill(obj: &mut Object, key: &str, value: &str) {
    if !value.is_empty() && obj.get(key).is_none_or(|v| v.is_null() || v == "") {
        obj.insert(key.into(), value.into());
    }
}

// `proto.Session` encodes its required scalars and zero times even when the
// caller supplied a sparse archived row. Node replies, including overlays, are
// maps and must *not* gain these defaults.
fn snapshot(row: &mut Object, owner: ManagerId) {
    // A sparse list row still serializes the machine's zero value. The client
    // supplies the requested machine only after it has validated the archive.
    if row.get("machine_id").is_none_or(Value::is_null) {
        row.insert("machine_id".into(), "".into());
    }
    row.insert("manager".into(), owner.0.into());
    for key in ["started_by_persona", "assistant"] {
        row.entry(key).or_insert(false.into());
    }
    for key in ["title", "cwd", "status", "state"] {
        row.entry(key).or_insert_with(|| "".into());
    }
    for key in ["seen_at", "state_since", "updated_at"] {
        row.entry(key).or_insert_with(|| "0001-01-01T00:00:00Z".into());
    }
    row.entry("pending_interactions").or_insert(0.into());
}

fn overlay(body: &mut Object, row: &Object, key: &SessionKey) {
    body.insert("archived".into(), true.into());
    fill(body, "machine_id", key.machine_id.as_str());
    fill(body, "session_id", key.session_id.as_str());
    for name in ["title", "read_only_reason"] {
        if let Some(value) = row.get(name).and_then(Value::as_str) {
            fill(body, name, value);
        }
    }
    const GO_ZERO: Time = Time(-62_135_596_800_000_000_000);
    if instant(row, "archive_changed_at").is_some_and(|at| at != GO_ZERO) {
        body.insert("archive_changed_at".into(), row["archive_changed_at"].clone());
    }
    if let Some(source) = row.get("archive_source").and_then(Value::as_object) {
        let mut source = source.clone();
        source.entry("kind").or_insert_with(|| "".into());
        body.insert("archive_source".into(), Value::Object(source));
    }
}

fn verified_history(obj: &Object, key: &SessionKey) -> bool {
    // Go accepts an empty status as unspecified. A live (or ill-typed) status
    // must survive the race with the list index instead of becoming offline.
    matches!(Status::read(obj), Status::Unspecified | Status::Offline)
        && obj
            .get("transcript_path")
            .and_then(Value::as_str)
            .is_some_and(|s| !s.is_empty())
        && obj.get("history_unavailable").is_some_and(|v| v == false)
        && obj.get("session_id").is_some_and(|v| v == key.session_id.as_str())
        && !yes(obj, "archived")
}

pub(super) fn resolve(raw: &str) -> Result<String, &'static str> {
    use MappedCode::*;
    use Outcome::*;
    let request: Request = record(raw).ok_or(INVALID)?;
    let key = &request.target;
    if !key.valid()
        || request.owner.0.trim().is_empty()
        || request.listed != request.row.is_some()
        || request.call_error.is_some() == request.raw_body.is_some()
    {
        return Err(INVALID);
    }
    let mut row = match request.row {
        Some(raw) => {
            let row = object(raw.get()).ok_or(INVALID)?;
            if !matches_target(&row, key, Reader::Client) || !row.contains_key("session_id") {
                return refuse(InvalidSessionInfo);
            }
            row
        }
        None => Object::new(),
    };
    // An authoritative row/RPC tombstone is independent of any node payload.
    let remote = request.call_error.as_ref().map(|err| Code::from_str(&err.code));
    if yes(&row, "deleted") || remote == Some(Code::ConversationDeleted) {
        return refuse(ConversationDeleted);
    }
    let body = match request.raw_body {
        Some(raw) if raw.get().starts_with('{') => {
            let obj = object(raw.get()).ok_or(INVALID)?;
            if !matches_target(&obj, key, Reader::Hub) {
                return refuse(InvalidSessionInfo);
            }
            if deleted(&obj) {
                return refuse(ConversationDeleted);
            }
            Some(obj)
        }
        _ => None,
    };
    if request.listed && hidden(&row, &request) {
        return refuse(SessionHidden);
    }
    let archived = request.listed && yes(&row, "archived") && row.get("assistant").is_none_or(|v| v == false);
    let removed_at = request.deleted_ledger.get(&key.session_id);
    if let Some(err) = request.call_error {
        if archived {
            snapshot(&mut row, request.owner);
            return reply(ArchivedSnapshot, row);
        }
        if !request.listed && removed_at.is_some() && remote == Some(Code::NotFound) {
            return refuse(SessionHidden);
        }
        return encode(json!({"outcome": RpcError, "code": err.code}));
    }
    let passthrough = || reply(Passthrough, request.raw_body);
    let Some(mut obj) = body.filter(|_| !request.listed || archived) else {
        return passthrough();
    };
    if archived {
        overlay(&mut obj, &row, key);
        return reply(ArchivedOverlay, obj);
    }
    if removed_at.is_some_and(|at| instant(&obj, "last_activity").is_none_or(|last| last <= *at)) {
        return refuse(SessionHidden);
    }
    if !verified_history(&obj, key) {
        return passthrough();
    }
    fill(&mut obj, "title", key.session_id.as_str());
    obj.insert("machine_id".into(), json!(key.machine_id));
    obj.insert("manager".into(), request.owner.0.into());
    obj.insert("archived".into(), false.into());
    obj.insert("status".into(), "offline".into());
    obj.insert("state".into(), "offline".into());
    obj.insert("can_fork".into(), false.into());
    obj.insert("capabilities".into(), read_only_caps(Reader::Hub));
    reply(SynthesizedUnlisted, obj)
}
