//! Tool evidence belongs to a matched call, never to arbitrary JSON in a command's output.

use super::{Evidence, Item, Lock, Value};
use crate::projection_input::embedded_fields;
use crate::state::utc_timestamp;
use serde::Deserialize;

pub(super) struct Call<'a> {
    name: &'a str,
    urgent: bool,
    action: bool,
    dispatcher: bool,
    incomplete_close: bool,
    input: &'a Value,
    incomplete: bool,
}

pub(crate) fn bare(name: &str) -> &str {
    // PersonaToolName accepts both generations, but not an identically named tool on another server.
    let namespaces = crate::compat::message_namespaces();
    if let Some((server, tool)) = name
        .strip_prefix("mcp__")
        .and_then(|s| s.rsplit_once("__"))
        .or_else(|| name.split_once('.'))
        && namespaces.contains(&server.strip_prefix("plugin_").unwrap_or(server))
    {
        return tool;
    }
    let scoped = |s: &str| (8..=16).contains(&s.len()) && s.bytes().all(|b| b.is_ascii_hexdigit());
    let candidate = name.trim();
    let candidate = candidate.strip_prefix("default_api:").unwrap_or(candidate);
    if let Some((server, rest)) = candidate.strip_prefix("mcp_").and_then(|s| s.split_once('_'))
        && namespaces.contains(&server)
        && !rest.starts_with("a2a_")
    {
        return rest
            .split_once('_')
            .filter(|(scope, _)| scoped(scope))
            .map_or(rest, |(_, tool)| tool);
    }
    if let Some((server, tool)) = candidate
        .strip_prefix("mcp(")
        .and_then(|s| s.strip_suffix(')'))
        .and_then(|s| s.split_once('/'))
        && (namespaces.contains(&server)
            || server
                .split_once('_')
                .is_some_and(|(ns, suffix)| namespaces.contains(&ns) && scoped(suffix)))
    {
        return tool;
    }
    name
}

// Unlike a failed shell command, these outcomes need an intact action receipt. The hub
// checks generic approval names as written (or the inner dispatch name), before the error flag.
fn approval(name: &str) -> bool {
    matches!(name, "approve" | "ui_confirm" | "request_plan" | "plan_start")
        || name.contains("approval")
        || name.contains("decision")
}

fn clipped(value: &Value) -> bool {
    match value {
        Value::Object(fields) => fields.contains_key("zz_persona_clipped") || fields.values().any(clipped),
        Value::Array(values) => values.iter().any(clipped),
        Value::String(s) => s == "zz_persona_clipped",
        _ => false,
    }
}

/// One level of dispatch only. Return the inner name as written for approval matching.
pub(crate) fn inner<'a>(name: &str, input: &'a Value) -> Result<(&'a str, &'a Value), &'static str> {
    let envelope = input.as_object().ok_or("invalid tool envelope")?;
    if envelope.keys().any(|s| {
        !matches!(s.as_str(), "name" | "arguments") && !(name == "persona_call" && s == "query" && input[s].is_string())
    }) {
        return Err("unexpected tool envelope field");
    }
    let inner = input["name"]
        .as_str()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .ok_or("invalid inner tool")?;
    let arguments = &input["arguments"];
    if !(arguments.is_null() || arguments.is_object()) || matches!(bare(inner), "persona_tool_call" | "persona_call") {
        return Err("invalid inner call");
    }
    Ok((inner, arguments))
}

impl<'a> Call<'a> {
    pub(super) fn read(item: &'a Item) -> Result<Self, &'static str> {
        let name = item
            .tool_name
            .as_deref()
            .filter(|s| !s.trim().is_empty())
            .ok_or("missing tool name")?;
        // isUrgentCallTool receives the outer name only, unlike the review/finish readers.
        let urgent = name == "urgent_call";
        let mut action = approval(name);
        let mut name = bare(name);
        let mut input = item.tool_input.as_ref().unwrap_or(&Value::Null);
        let incomplete = item.incomplete() || clipped(input);
        let dispatcher = matches!(name, "persona_tool_call" | "persona_call");
        // A direct schedule call is incomplete for HasOwnerAlertAttempt only when storage
        // lost bytes. A clipped finish argument itself also vetoes silent completion.
        let incomplete_close =
            (name == "supervision_finish" && incomplete) || (name == "schedule_run_quiet" && item.incomplete());
        if dispatcher {
            let (inner, arguments) = inner(name, input)?;
            action |= approval(inner);
            name = bare(inner);
            input = arguments;
        }
        action |= matches!(name, "task_review" | "ask_user" | "ask_escalate" | "task_plan");
        Ok(Self {
            name,
            urgent,
            action,
            dispatcher,
            incomplete_close,
            input,
            incomplete,
        })
    }

    pub(super) fn closes_round(&self) -> bool {
        matches!(self.name, "supervision_finish" | "schedule_run_quiet" | "message_react")
    }

    pub(super) fn observe(&self, facts: &mut Evidence) {
        // A clipped dispatcher cannot prove its inner call was harmless. Veto both kinds of
        // quiet evidence even if the result never arrives or the visible inner tool is ordinary.
        if self.dispatcher && self.incomplete {
            facts.promoted_or_failed = true;
            facts.quiet_schedule = Some(false);
        }
        if self.urgent {
            facts.block(Lock::FailureOrAlert);
        } else if self.input["owner_quote"].as_str().is_some_and(|s| !s.trim().is_empty())
            || self.name == "supervision_finish" && self.input["visibility"] == "user"
        {
            facts.block(Lock::OwnerContent);
            facts.promoted_or_failed = true;
        }
        facts.promoted_or_failed |=
            self.incomplete_close || matches!(self.name, "ask_user" | "notify_user" | "urgent_call");
    }

    pub(super) fn unpaired(&self, facts: &mut Evidence) {
        facts.block(Lock::Unknown);
        // HasOwnerAlertAttempt needs a receipt to rule out escalation, even before a later silent finish.
        facts.promoted_or_failed |= matches!(self.name, "task_review" | "task_plan" | "ask_escalate");
        // All quiet calls need a successful receipt, even when another one already closed.
        if self.name == "schedule_run_quiet" {
            facts.quiet_schedule = Some(false);
        }
    }

    pub(super) fn settle(&self, result: &Item, index: usize, facts: &mut Evidence) {
        let failed = result.is_error == Some(true);
        let incomplete = self.incomplete || result.incomplete();
        facts.promoted_or_failed |= failed;
        if self.action && (incomplete || result.text().contains("\"zz_persona_clipped\"")) {
            facts.block(Lock::Unknown);
            facts.promoted_or_failed = true;
            return;
        }
        let body = receipt_body(result.text());
        match self.name {
            "supervision_finish" | "interaction_answer" => {
                let Some(receipt) = Finish::read(body) else {
                    return;
                };
                if receipt.visibility == "user" && (!failed || self.name == "supervision_finish") {
                    facts.block(Lock::OwnerContent);
                    facts.promoted_or_failed = true;
                }
                let denied = receipt.noop || receipt.downgraded;
                facts.promoted_or_failed |= denied || incomplete;
                if !failed && !denied && !incomplete && receipt.visibility == "silent" {
                    facts.silent = true;
                    facts.clean_finish = Some(index);
                }
            }
            "schedule_run_quiet" => {
                let quiet = !failed && !incomplete && quiet_receipt(body);
                facts.quiet_schedule = Some(facts.quiet_schedule.unwrap_or(true) && quiet);
            }
            _ if failed => (), // A failed tool is not a failed turn.
            "task_review" => self.review(body, facts),
            // This is alert evidence for silent completion, not a live pending-plan lookup.
            "task_plan" if plan_needs_start(body) => facts.promoted_or_failed = true,
            "notify_user" if self.input["push_level"] != "P1" => facts.block(Lock::Pending),
            "ask_escalate" if !internal_escalation(body) => {
                facts.block(Lock::Pending);
                facts.promoted_or_failed = true;
            }
            _ => (),
        }
    }

    fn review(&self, body: &str, facts: &mut Evidence) {
        // An explicit escalation is positive evidence even when another receipt key is repeated.
        // Proof of an internal close is stricter: never let a duplicate grant permission to hide it.
        let strict = strict_object(body);
        let ambiguous = strict.is_none();
        let receipt = strict.unwrap_or_else(|| serde_json::from_str(body).unwrap_or_default());
        let escalated = receipt["needs_user"] == true
            || receipt["owner_action"] == true
            || receipt["verdict"] == "needs_user"
            || [
                "The owner was asked whether to postpone it",
                "waits for the user",
                "started on the next model candidate",
            ]
            .iter()
            .any(|s| body.contains(s));
        match self.input["verdict"].as_str() {
            Some("accepted") if self.input["user_check"] == true => facts.block(Lock::Pending),
            Some("accepted") => {
                if !matches!(self.input["user_check"], Value::Bool(_) | Value::Null) {
                    facts.block(Lock::Unknown);
                }
                facts.promoted_or_failed |= ambiguous || receipt["background"] != true || !no_error(&receipt);
            }
            Some("parked" | "rework") if !escalated => (),
            Some("needs_user" | "parked" | "rework") => facts.block(Lock::Pending),
            _ => facts.block(Lock::Unknown),
        }
        facts.promoted_or_failed |= escalated || facts.lock.is_some();
    }
}

#[derive(Default)]
struct Finish {
    visibility: String,
    noop: bool,
    downgraded: bool,
}

impl Finish {
    fn read(body: &str) -> Option<Self> {
        // The hub can acknowledge a no-op without emitting visibility. Missing and null
        // fields leave Go's zero values intact; a conflicting duplicate cannot prove silence.
        let mut receipt = Self::default();
        let mut seen = std::collections::BTreeSet::new();
        embedded_fields(body, |key, value| {
            if matches!(key, "visibility" | "noop" | "downgraded") && !seen.insert(key.to_owned()) {
                receipt.noop = true;
            }
            if value.is_null() {
                return Some(());
            }
            match key {
                "visibility" => receipt.visibility = value.as_str()?.to_owned(),
                "noop" => receipt.noop |= value.as_bool()?,
                "downgraded" => receipt.downgraded |= value.as_bool()?,
                _ => (),
            }
            Some(())
        })?;
        Some(receipt)
    }
}

// Runtime timestamps wrap the receipt. Do not treat an embedded JSON example as a receipt.
pub(crate) fn receipt_body(mut text: &str) -> &str {
    let mut wrapped = false;
    while let Some((created, rest)) = text.strip_prefix("Created At: ").and_then(|s| s.split_once('\n'))
        && let Some((completed, tail)) = rest.strip_prefix("Completed At: ").and_then(|s| s.split_once('\n'))
        && utc_timestamp(created.trim_end_matches('\r')).is_some()
        && utc_timestamp(completed.trim_end_matches('\r')).is_some()
    {
        text = tail;
        wrapped = true;
    }
    if wrapped {
        text = text
            .strip_prefix("Output:\n")
            .or_else(|| text.strip_prefix("Output:\r\n"))
            .unwrap_or(text);
    }
    text
}

// Successful close receipts must be whole objects. In particular, deserializing to Value first
// would lose duplicate keys, including unknown ones that a future peer might act on.
fn strict_object(body: &str) -> Option<Value> {
    struct Fields;
    impl<'de> serde::de::Visitor<'de> for Fields {
        type Value = Value;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("a receipt object with unique keys")
        }

        fn visit_map<A: serde::de::MapAccess<'de>>(self, mut map: A) -> Result<Value, A::Error> {
            let mut fields = serde_json::Map::new();
            while let Some((k, v)) = map.next_entry::<String, Value>()? {
                if fields.insert(k, v).is_some() {
                    return Err(serde::de::Error::custom("duplicate receipt key"));
                }
            }
            Ok(Value::Object(fields))
        }
    }
    use serde::Deserializer;
    let mut decoder = serde_json::Deserializer::from_str(body);
    let value = decoder.deserialize_map(Fields).ok()?;
    decoder.end().ok()?;
    Some(value)
}

fn plan_needs_start(body: &str) -> bool {
    let body = body.trim();
    if body.starts_with("Plan ") && body.contains(" needs the user's Start") {
        return true;
    }
    body.starts_with('{')
        && serde_json::from_str::<Value>(body).is_ok_and(|r| r["needs_start"] == true || r["state"] == "open")
}

// Capture the original argument object before Value can collapse duplicate dispatcher keys.
// Non-object arguments still need the old unknown-verdict path for direct review calls.
pub(crate) fn tool_input<'de, D: serde::Deserializer<'de>>(d: D) -> Result<Option<Value>, D::Error> {
    use serde::de::Error;
    let Some(raw) = Option::<Box<serde_json::value::RawValue>>::deserialize(d)? else {
        return Ok(None);
    };
    let value = if raw.get().starts_with('{') {
        strict_object(raw.get()).ok_or_else(|| D::Error::custom("ambiguous tool input"))?
    } else {
        serde_json::from_str(raw.get()).map_err(|_| D::Error::custom("invalid tool input"))?
    };
    Ok(Some(value))
}

fn no_error(receipt: &Value) -> bool {
    receipt
        .get("error")
        .is_none_or(|v| v.as_str().is_some_and(|s| s.trim().is_empty()))
}

fn quiet_receipt(body: &str) -> bool {
    strict_object(body.trim()).is_some_and(|r| {
        r["quiet"] == true
            && no_error(&r)
            && r.get("ok").is_none_or(|ok| ok == true)
            && r.get("status").is_none_or(|v| {
                v.as_str()
                    .is_some_and(|s| s.trim().eq_ignore_ascii_case("ok") || s.trim().eq_ignore_ascii_case("quiet"))
            })
    })
}

// Historical receipts predate the structured background flag. Match the entire sentence, not
// just the phrase: an appended owner request must never count as an internal escalation.
fn internal_escalation(body: &str) -> bool {
    if body.trim_start().starts_with('{') {
        return strict_object(body.trim()).is_some_and(|r| {
            r["background"] == true
                && r.as_object().is_some_and(|fields| {
                    fields
                        .iter()
                        .all(|(k, v)| k == "background" || (k == "message" && v.is_string()))
                })
        });
    }
    let valid = |s: &str, delimiter| !s.is_empty() && !s.contains(delimiter) && !s.contains(char::is_whitespace);
    if let Some(id) = body
        .strip_prefix("The card went one level up its custody chain, to ")
        .and_then(|s| s.strip_suffix('.'))
    {
        return valid(id, '.');
    }
    let Some((count, rest)) = body.split_once(" card(s) of task ") else {
        return false;
    };
    let Some((task, rest)) = rest.split_once(" went one level up, to ") else {
        return false;
    };
    let Some(chat) = rest.strip_suffix(", with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.") else { return false };
    !count.is_empty()
        && !count.starts_with('0')
        && count.bytes().all(|c| c.is_ascii_digit())
        && valid(task, ',')
        && valid(chat, ',')
}

#[cfg(test)]
mod tests {
    use super::bare;

    #[test]
    fn legacy_tool_namespaces_are_exact_and_survive_scoped_registration() {
        let servers = crate::compat::message_namespaces();
        assert_ne!(servers[0], servers[1]);
        for server in servers {
            let input = serde_json::json!({"items":[
                {"id":"u", "seq":1, "ts":"2026-02-28T08:00:00Z", "role":"user", "kind":"text", "source":{"kind":"supervision"}},
                {"id":"c", "seq":2, "role":"assistant", "kind":"tool_use", "tool_use_id":"a", "tool_name":format!("mcp__{server}__supervision_finish")},
                {"id":"r", "seq":3, "role":"user", "kind":"tool_result", "tool_use_id":"a", "text":r#"{"visibility":"user"}"#}
            ]});
            let output = crate::background_fold::project_json(&input.to_string()).unwrap();
            assert_eq!(
                serde_json::from_str::<serde_json::Value>(&output).unwrap(),
                serde_json::json!({"folds":false,"lock":"owner_content"})
            );
            for tool in ["supervision_finish", "task_review", "persona_tool_call"] {
                for name in [
                    format!("mcp__{server}__{tool}"),
                    format!("mcp__plugin_{server}__{tool}"),
                    format!("{server}.{tool}"),
                    format!("plugin_{server}.{tool}"),
                    format!("mcp_{server}_{tool}"),
                    format!("mcp_{server}_01234567_{tool}"),
                    format!("default_api:mcp({server}_01234567/{tool})"),
                ] {
                    assert_eq!(bare(&name), tool, "{name}");
                }
                for other in [
                    format!("mcp__{server}_a2a__{tool}"),
                    format!("mcp_{server}_a2a_{tool}"),
                    format!("mcp__{server}__other__{tool}"),
                ] {
                    assert_ne!(bare(&other), tool);
                }
            }
        }
    }
}
