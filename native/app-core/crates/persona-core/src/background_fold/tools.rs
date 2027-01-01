//! Tool evidence belongs to a matched call, never to arbitrary JSON in a command's output.

use super::{Evidence, Item, Lock, Value};
use crate::projection_input::Record;
use crate::state::utc_timestamp;
use serde::Deserialize;

pub(super) struct Call<'a> {
    name: &'a str,
    input: &'a Value,
    incomplete: bool,
}

fn bare(name: &str) -> &str {
    // A tool of the same name on another server has no authority to close a round.
    for prefix in ["mcp__persona__", "mcp__plugin_persona__", "persona.", "plugin_persona."] {
        if let Some(tool) = name.strip_prefix(prefix) {
            return tool;
        }
    }
    name
}

impl<'a> Call<'a> {
    pub(super) fn read(item: &'a Item) -> Result<Self, &'static str> {
        let name = item
            .tool_name
            .as_deref()
            .filter(|s| !s.trim().is_empty())
            .ok_or("missing tool name")?;
        let mut name = bare(name);
        let mut input = item.tool_input.as_ref().unwrap_or(&Value::Null);
        let mut incomplete = item.incomplete() || input.get("zz_persona_clipped").is_some();
        if matches!(name, "persona_tool_call" | "persona_call") {
            let envelope = input.as_object().ok_or("invalid tool envelope")?;
            if envelope.keys().any(|s| {
                !matches!(s.as_str(), "name" | "arguments")
                    && !(name == "persona_call" && s == "query" && input[s].is_string())
            }) {
                return Err("unexpected tool envelope field");
            }
            name = bare(
                input["name"]
                    .as_str()
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                    .ok_or("invalid inner tool")?,
            );
            input = &input["arguments"];
            if !(input.is_null() || input.is_object()) || matches!(name, "persona_tool_call" | "persona_call") {
                return Err("invalid inner call");
            }
            incomplete |= input.get("zz_persona_clipped").is_some();
        }
        if item.tool_input.as_ref().is_some_and(|v| !v.is_object())
            && matches!(
                name,
                "task_review" | "supervision_finish" | "interaction_answer" | "notify_user" | "schedule_run_quiet"
            )
        {
            return Err("invalid tool arguments");
        }
        Ok(Self {
            name,
            input,
            incomplete,
        })
    }

    pub(super) fn closes_round(&self) -> bool {
        matches!(self.name, "supervision_finish" | "schedule_run_quiet" | "message_react")
    }

    pub(super) fn observe(&self, facts: &mut Evidence) {
        if self.name == "urgent_call" {
            facts.block(Lock::FailureOrAlert);
        } else if self.input["owner_quote"].as_str().is_some_and(|s| !s.trim().is_empty())
            || self.name == "supervision_finish" && self.input["visibility"] == "user"
        {
            facts.block(Lock::OwnerContent);
            facts.promoted_or_failed = true;
        }
        facts.promoted_or_failed |= matches!(self.name, "ask_user" | "notify_user" | "urgent_call");
    }

    pub(super) fn settle(&self, result: &Item, index: usize, facts: &mut Evidence) {
        let failed = result.is_error == Some(true);
        let incomplete = self.incomplete || result.incomplete();
        facts.promoted_or_failed |= failed;
        if matches!(self.name, "task_review" | "ask_user" | "ask_escalate" | "task_plan")
            && (incomplete || result.text().contains("\"zz_persona_clipped\""))
        {
            facts.block(Lock::Unknown);
            facts.promoted_or_failed = true;
            return;
        }
        let body = receipt_body(result.text());
        match self.name {
            "supervision_finish" | "interaction_answer" => {
                let Ok(receipt) = serde_json::from_str::<Record<Finish>>(body) else {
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
            "notify_user" if self.input["push_level"] != "P1" => facts.block(Lock::Pending),
            "ask_escalate" if !serde_json::from_str::<Record<Escalation>>(body).is_ok_and(|r| r.background) => {
                facts.block(Lock::Pending);
                facts.promoted_or_failed = true;
            }
            _ => (),
        }
    }

    fn review(&self, body: &str, facts: &mut Evidence) {
        let receipt = serde_json::from_str::<Value>(body).unwrap_or_default();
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
                facts.promoted_or_failed |=
                    receipt["background"] != true || receipt.get("error").is_some_and(|v| v != "");
            }
            Some("parked" | "rework") if !escalated => (),
            Some("needs_user" | "parked" | "rework") => facts.block(Lock::Pending),
            _ => facts.block(Lock::Unknown),
        }
        facts.promoted_or_failed |= escalated || facts.lock.is_some();
    }
}

#[derive(Deserialize)]
struct Finish {
    visibility: String,
    #[serde(default)]
    noop: bool,
    #[serde(default)]
    downgraded: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Escalation {
    background: bool,
    #[serde(rename = "message")]
    _message: Option<String>,
}

// Runtime timestamps wrap the receipt. Do not treat an embedded JSON example as a receipt.
fn receipt_body(mut text: &str) -> &str {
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
    text.trim()
}

fn quiet_receipt(body: &str) -> bool {
    #[derive(Deserialize)]
    struct Quiet {
        quiet: bool,
        #[serde(default)]
        error: String,
        #[serde(default = "yes")]
        ok: bool,
        #[serde(default = "status_ok")]
        status: String,
    }
    fn yes() -> bool {
        true
    }
    fn status_ok() -> String {
        "ok".into()
    }
    serde_json::from_str::<Record<Quiet>>(body).is_ok_and(|r| {
        r.quiet
            && r.ok
            && r.error.trim().is_empty()
            && matches!(r.status.trim().to_ascii_lowercase().as_str(), "ok" | "quiet")
    })
}
