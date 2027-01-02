//! Project a decision's notification fields, not an alert or permission to answer it.
//! The transport still owns delivery, alert fitting and any final removal of actions.

use crate::hub_url::{check_host_name, valid_escapes};
use crate::ids_wire::TodoID;
use crate::projection_input::{Time, embedded_values, encode_sized, escape_json, go_timestamp, record, word};
use crate::turns::timestamp_text;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, value::RawValue};
use std::borrow::Cow;

const INVALID: &str = "todo_push: invalid decision";

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Envelope<'a> {
    #[serde(borrow)]
    owner: Cow<'a, str>,
    #[serde(borrow)]
    todo: &'a RawValue,
}

#[derive(Default, Deserialize)]
#[serde(rename_all = "snake_case")]
enum LockRule {
    #[default]
    #[serde(rename = "")]
    Legacy,
    Answer,
    OpenOnly,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Decision {
    id: TodoID,
    asked_at: String,
    recommend: String,
    #[serde(default)]
    options: Vec<Option<String>>,
    #[serde(rename = "responses")]
    _responses: Option<Vec<Option<String>>>,
    #[serde(default)]
    ask: String,
    #[serde(default, deserialize_with = "word")]
    lockscreen: LockRule,
    #[serde(default)]
    link: String,
}

// Match textfmt.ValidWebURL: the prose filter precedes net/url, not the browser's
// URL parser. The query stays opaque. In particular an escaped host cannot encode
// ASCII and a malformed escape in the path or fragment invalidates the link.
fn web_link(raw: &str) -> Option<&str> {
    let url = raw.trim();
    let rest = url.strip_prefix("https://").or_else(|| url.strip_prefix("http://"))?;
    if rest.contains([
        ' ', '\t', '\n', '\r', '\x0c', '<', '>', '(', ')', '[', ']', '"', '\'', '，', '。', '；', '、', '）',
    ]) {
        return None;
    }
    // net/url.Parse cuts off the fragment before checking the base for control bytes.
    let (base, fragment) = rest.split_once('#').unwrap_or((rest, ""));
    let path = base.split_once('?').map_or(base, |(path, _)| path);
    let (authority, path) = path.split_once('/').unwrap_or((path, ""));
    if base.bytes().any(|b| b.is_ascii_control()) || !valid_escapes(path) || !valid_escapes(fragment) {
        return None;
    }
    let (user, host) = authority.rsplit_once('@').unwrap_or(("", authority));
    if !valid_escapes(user)
        || !user
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b"-._:~!$&*+,;=%@".contains(&b))
    {
        return None;
    }
    // The reference checks Host, not Hostname: a port alone is nonempty too.
    // In Go 1.27.1 (server/go.mod), net/url.Parse checks the port from the first
    // colon in an unbracketed HTTP(S) host, so http://a:1:2/ has invalid port ":1:2".
    if host.is_empty()
        || host
            .split_once(':')
            .is_some_and(|(_, port)| !port.bytes().all(|b| b.is_ascii_digit()))
    {
        return None;
    }
    check_host_name(host)?;
    Some(url)
}

impl Decision {
    // The embedded bus record follows the Go field-name folds: a newer rule
    // spelled LOCKSCREEN must never be mistaken for an older manager. Reject
    // ambiguous duplicate inputs rather than choosing a more permissive value.
    fn parse(raw: &str) -> Option<Self> {
        let mut fields = Map::new();
        embedded_values(raw, |key, value| {
            if matches!(
                key.as_str(),
                "id" | "asked_at" | "recommend" | "options" | "responses" | "ask" | "lockscreen" | "link"
            ) && fields.insert(key, value).is_some()
            {
                return None;
            }
            Some(())
        })?;
        // JSON null leaves optional strings at the manager's zero value.
        // A non-string value is malformed, never a legacy or answer rule.
        fields.retain(|key, value| {
            !value.is_null() || !matches!(key.as_str(), "ask" | "options" | "link" | "lockscreen")
        });
        serde_json::from_value(Value::Object(fields)).ok()
    }

    fn labels(&self) -> Vec<&str> {
        // Look for the recommendation before taking four. Do not synthesize it
        // when it is not an option; the untrimmed string is the answer identity.
        let mut labels = Vec::with_capacity(4);
        if !self.recommend.trim().is_empty() && self.options.iter().flatten().any(|label| label == &self.recommend) {
            labels.push(self.recommend.as_str());
        }
        for label in self.options.iter().flatten() {
            if !label.trim().is_empty() && !labels.contains(&label.as_str()) {
                labels.push(label);
                if labels.len() == 4 {
                    break;
                }
            }
        }
        labels
    }
}

#[derive(Serialize)]
struct ProjectedDecision<'a> {
    category: &'static str,
    mutable_content: bool,
    todo: PushFields<'a>,
}

// Preserve the old JSON map's lexical key order, including the two optional legacy fields.
#[derive(Serialize)]
struct PushFields<'a> {
    #[serde(skip_serializing_if = "Option::is_none")]
    ask: Option<&'a str>,
    asked_at: &'a str,
    id: &'a TodoID,
    #[serde(skip_serializing_if = "Option::is_none")]
    link: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    lockscreen: Option<&'static str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    manager: Option<&'a str>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    options: Vec<&'a str>,
    recommend: &'a str,
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    if input.len() > crate::REPLAY_LIMIT {
        return Err(INVALID);
    }
    let Envelope { owner, todo } = record(input).ok_or(INVALID)?;
    let todo = Decision::parse(todo.get()).ok_or(INVALID)?;
    let (Time(at), _) = go_timestamp(&todo.asked_at).ok_or(INVALID)?;
    let asked_at = timestamp_text(at).ok_or(INVALID)?;
    let (category, lockscreen, options) = match todo.lockscreen {
        LockRule::Legacy => ("TODO_DECIDE", None, Vec::new()),
        LockRule::Answer => ("TODO_DECIDE", Some("answer"), todo.labels()),
        LockRule::OpenOnly | LockRule::Unknown => ("TODO_DECIDE_OPEN", Some("open_only"), Vec::new()),
    };
    let fields = PushFields {
        ask: (lockscreen.is_some() && !todo.ask.is_empty()).then_some(&todo.ask),
        asked_at: &asked_at,
        id: &todo.id,
        link: web_link(&todo.link),
        lockscreen,
        manager: (!owner.is_empty()).then_some(&owner),
        options,
        recommend: &todo.recommend,
    };
    let estimate = 224
        + fields.id.as_str().len()
        + owner.len()
        + fields.ask.map_or(0, str::len)
        + fields.link.map_or(0, str::len)
        + fields.recommend.len()
        + fields.options.iter().map(|s| s.len()).sum::<usize>();
    let result = ProjectedDecision {
        category,
        mutable_content: !fields.options.is_empty(),
        todo: fields,
    };
    encode_sized(&result, estimate).map(escape_json).ok_or(INVALID)
}
