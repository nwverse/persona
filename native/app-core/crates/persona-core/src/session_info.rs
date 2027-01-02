//! Exact `/info` lookup after a list miss. A client classification is not permission to
//! clear an outbox: only a matching HTTP deletion error can confirm that transition.

#![forbid(unsafe_code)]

mod server;

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json, value::RawValue};

use crate::projection_input::{Record, SessionKey, record, replay_request};

const INVALID: &str = "session_info: invalid input";
type Object = Map<String, Value>;

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Detail,
    Errors,
    Server,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Detail<'a> {
    target: Record<SessionKey>,
    lookup: bool,
    #[serde(borrow)]
    body: &'a RawValue,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Failure<'a> {
    target: Record<SessionKey>,
    status: u16,
    #[serde(borrow)]
    body: std::borrow::Cow<'a, str>,
}

#[derive(Serialize)]
#[serde(tag = "outcome", rename_all = "snake_case")]
enum DetailResult {
    FoundUnlisted { row: Object },
    FoundArchived { row: Object },
    NonDetail,
    Deleted,
}

#[derive(Clone, Copy, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum ErrorOutcome {
    NotFound,
    NonDetail,
    Deleted,
    Error,
}

#[derive(Serialize)]
struct ErrorResult<'a> {
    outcome: ErrorOutcome,
    allow_prefix: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    code: Option<&'a str>,
}

// Keep the original code for the caller, including codes introduced by a newer peer.
// In particular, an explicit null, empty or non-string code is not an absent code.
#[derive(Eq, PartialEq)]
enum Code {
    Missing,
    NotFound,
    SessionHidden,
    ConversationDeleted,
    Unknown,
}

impl Code {
    fn read(value: Option<&Value>) -> Self {
        match value {
            None => Self::Missing,
            Some(Value::String(s)) => Self::from_str(s),
            Some(_) => Self::Unknown,
        }
    }

    fn from_str(s: &str) -> Self {
        match s {
            "not_found" => Self::NotFound,
            "session_hidden" => Self::SessionHidden,
            "conversation_deleted" => Self::ConversationDeleted,
            _ => Self::Unknown,
        }
    }
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum Reader {
    Client,
    Hub,
}

// Do not collapse duplicate identity, tombstone or capability fields to their last
// value. Peers can add metadata; it survives a successful projection unchanged.
fn object(raw: &str) -> Option<Object> {
    unique_fields(raw, true)
}

fn unique_fields(raw: &str, check_capabilities: bool) -> Option<Object> {
    use serde::de::{MapAccess, Visitor};
    struct Fields(bool);
    impl<'de> Visitor<'de> for Fields {
        type Value = Object;
        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("an info object")
        }
        fn visit_map<A: MapAccess<'de>>(self, mut fields: A) -> Result<Object, A::Error> {
            let mut obj = Object::new();
            while let Some(name) = fields.next_key::<String>()? {
                let value = if self.0 && name == "capabilities" {
                    let raw: &RawValue = fields.next_value()?;
                    if raw.get().starts_with('{') {
                        // Only inspect this one nested record; arbitrary user data is not recursively re-parsed.
                        Value::Object(
                            unique_fields(raw.get(), false)
                                .ok_or_else(|| serde::de::Error::custom("invalid capabilities"))?,
                        )
                    } else {
                        serde_json::from_str(raw.get()).map_err(serde::de::Error::custom)?
                    }
                } else {
                    fields.next_value()?
                };
                if obj.insert(name, value).is_some() {
                    return Err(serde::de::Error::custom("duplicate field"));
                }
            }
            Ok(obj)
        }
    }
    let mut de = serde_json::Deserializer::from_str(raw);
    let obj = serde::Deserializer::deserialize_map(&mut de, Fields(check_capabilities)).ok()?;
    de.end().ok()?;
    Some(obj)
}

fn matches_target(obj: &Object, key: &SessionKey, reader: Reader) -> bool {
    // ResolveInfo treats a null session ID as omitted; native detail readers reject it.
    obj.get("session_id")
        .is_none_or(|id| id == key.session_id.as_str() || (reader == Reader::Hub && id.is_null()))
        && obj
            .get("machine_id")
            .is_none_or(|id| id.is_null() || id == "" || id == key.machine_id.as_str())
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum Status {
    Unspecified,
    Offline,
    Finished,
    Blocked,
    Deleted,
    Unknown,
}

impl Status {
    fn read(obj: &Object) -> Self {
        let Some(status) = obj.get("status") else {
            return Self::Unspecified;
        };
        match status.as_str() {
            Some("") => Self::Unspecified,
            Some("offline") => Self::Offline,
            // "unknown" is a known terminal state, not a future peer's unrecognized value.
            Some("done" | "idle" | "unknown" | "interrupted") => Self::Finished,
            Some("blocked") => Self::Blocked,
            Some("deleted") => Self::Deleted,
            _ => Self::Unknown,
        }
    }
}

fn deleted(obj: &Object) -> bool {
    obj.get("deleted").is_some_and(|v| v == true) || Status::read(obj) == Status::Deleted
}

fn read_only(caps: &Value) -> bool {
    caps["read"] == true
        && caps["send"] == false
        && caps.as_object().is_some_and(|fields| {
            fields.iter().all(|(name, value)| {
                name == "read"
                    || value == false
                    || value.is_null()
                    || value.as_array().is_some_and(Vec::is_empty)
                    || value.as_object().is_some_and(Map::is_empty)
            })
        })
}

fn read_only_caps(reader: Reader) -> Value {
    // These optional permissions must be explicit: an old terminal can otherwise
    // acquire controls from missing fields. Never merge untrusted capabilities.
    let mut caps = json!({
        "read": true, "send": false, "interrupt": false, "approve": false, "terminal": false,
        "attach": false, "modes": false, "model": false, "close": false, "rename": false,
        "queue_edit": false, "queue_send_now": false, "rewind": false, "rewind_code": false,
    });
    if reader == Reader::Client {
        caps["edit_in_place"] = false.into();
        caps["answer_questions"] = false.into();
    }
    caps
}

fn detail(request: Detail<'_>) -> DetailResult {
    use DetailResult::*;
    let key = &request.target;
    let Some(mut row) = object(request.body.get()).filter(|obj| matches_target(obj, key, Reader::Client)) else {
        return NonDetail;
    };
    if deleted(&row) {
        return Deleted;
    }
    if !row.contains_key("session_id") {
        return NonDetail;
    }
    if row.get("archived").is_some_and(|v| v == true) {
        if row.get("assistant").is_some_and(|v| v != false) {
            return NonDetail;
        }
        if !row.get("machine_id").is_some_and(|id| id == key.machine_id.as_str()) {
            row.insert("machine_id".into(), json!(key.machine_id));
        }
        return FoundArchived { row };
    }
    if !request.lookup
        || !row.get("machine_id").is_some_and(|v| v == key.machine_id.as_str())
        || !row.get("archived").is_some_and(|v| v == false)
        || Status::read(&row) != Status::Offline
        || !row.get("capabilities").is_some_and(read_only)
    {
        return NonDetail;
    }
    row.insert("unlisted".into(), true.into());
    row.insert("can_fork".into(), false.into());
    row.insert("capabilities".into(), read_only_caps(Reader::Client));
    row.remove("pending_switch");
    FoundUnlisted { row }
}

fn classify(failure: &Failure, obj: Option<&Object>) -> ErrorOutcome {
    use ErrorOutcome::*;
    if matches!(failure.status, 405 | 501) {
        return NonDetail;
    }
    let Some(fields) = obj.filter(|obj| matches_target(obj, &failure.target, Reader::Client)) else {
        return Error;
    };
    match (failure.status, Code::read(fields.get("code"))) {
        (404 | 410, Code::ConversationDeleted) => Deleted,
        (404, Code::SessionHidden) => NonDetail,
        (404, Code::Missing | Code::NotFound) => {
            if fields.get("reason").is_some_and(|v| v == "no_transcript")
                || fields.get("confirmed_missing").is_some_and(|v| v == false)
            {
                NonDetail
            } else {
                NotFound
            }
        }
        _ => Error,
    }
}

/// The HTTP body is text so that empty and unreadable replies cannot become `{}`.
/// The server operation replays the hub decision only; it never authorizes a client write.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let (operation, raw) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Detail => {
            let request: Detail = record(raw).filter(|r: &Detail| r.target.valid()).ok_or(INVALID)?;
            serde_json::to_string(&detail(request))
        }
        Operation::Errors => {
            let request: Failure = record(raw).ok_or(INVALID)?;
            if !request.target.valid() || !(100..=599).contains(&request.status) {
                return Err(INVALID);
            }
            let body = object(&request.body);
            let outcome = classify(&request, body.as_ref());
            let code = body.as_ref().and_then(|b| b.get("code")).and_then(Value::as_str);
            serde_json::to_string(&ErrorResult {
                outcome,
                allow_prefix: outcome == ErrorOutcome::NotFound,
                code,
            })
        }
        Operation::Server => return server::resolve(raw),
    }
    .map_err(|_| INVALID)
}
