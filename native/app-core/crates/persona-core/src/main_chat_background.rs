//! One opt-in main-chat evidence record, not a transcript splitter or a notification decision.
//! The empty category keeps the round visible. Only explicit routine evidence may detach it.

use serde::{Deserialize, Serialize};

use crate::background_fold::{cut_off, tools};
use crate::projection_input::{embedded_fields, replay_record, word};

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Category {
    #[serde(rename = "")]
    Inline,
    Supervision,
    Conversation,
    Patrol,
    ScheduledTask,
    Extension,
    Notice,
}

#[derive(Default, Deserialize)]
#[serde(rename_all = "snake_case")]
enum Source {
    #[default]
    #[serde(rename = "")]
    Absent,
    Supervision,
    Conversation,
    Patrol,
    Followup,
    ScheduledTask,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Evidence {
    has_items: bool,
    #[serde(default, deserialize_with = "word")]
    source_kind: Source,
    #[serde(default)]
    source_title: String,
    #[serde(default)]
    source_push: String,
    #[serde(default)]
    injected_kind: String,
    #[serde(default)]
    injected_state: String,
    #[serde(default)]
    supervision_level: String,
    #[serde(default)]
    quiet_scheduled_run: bool,
    #[serde(default)]
    owner_subscribed: bool,
    #[serde(default)]
    owner_quoted: bool,
    #[serde(default)]
    owner_request_context: bool,
    #[serde(default)]
    historical_card_answer: bool,
    #[serde(default)]
    absorbed_owner_message: bool,
    #[serde(default)]
    waiting_on_owner: bool,
    #[serde(default)]
    needs_attention: bool,
    #[serde(default)]
    supervision_user: bool,
    #[serde(default)]
    wake: bool,
    #[serde(default)]
    has_ask_user: bool,
    #[serde(default)]
    has_urgent_call: bool,
    #[serde(default)]
    has_notify_user: bool,
    #[serde(default)]
    has_user_facing_task_review: bool,
    #[serde(default)]
    has_user_facing_ask_escalate: bool,
    #[serde(default)]
    has_terminal_error_or_refusal: bool,
    #[serde(default)]
    notice_error_text: String,
    #[serde(default)]
    reply_text: String,
    #[serde(default)]
    owner_alert: String,
    #[serde(default)]
    unrecovered_error: String,
    #[serde(default)]
    legacy_fold_tool_names: Vec<String>,
    #[serde(default)]
    ask_escalate_receipt: String,
    #[serde(default)]
    task_plan_receipt: String,
    #[serde(default)]
    task_review_verdict: String,
    #[serde(default)]
    task_review_receipt: String,
}

// Go reads the escalation fields into a struct, but requires a separate, duplicate-free
// whole-object proof to hide an accepted review. Keep the two decoders distinct.
fn escalated(body: &str) -> bool {
    if [
        "The owner was asked whether to postpone it",
        "waits for the user",
        "started on the next model candidate",
    ]
    .iter()
    .any(|marker| body.contains(marker))
    {
        return true;
    }
    let (mut needs, mut owner, mut verdict) = (false, false, false);
    embedded_fields(body, |key, value| {
        if !value.is_null() {
            match key {
                "needs_user" => needs = value.as_bool()?,
                "owner_action" => owner = value.as_bool()?,
                "verdict" => verdict = value.as_str()? == "needs_user",
                _ => (),
            }
        }
        Some(())
    })
    .is_some()
        && (needs || owner || verdict)
}

fn plan_needs_start(body: &str) -> bool {
    if body.starts_with("Plan ") && body.contains(" needs the user's Start") {
        return true;
    }
    let (mut needs, mut open) = (false, false);
    embedded_fields(body, |key, value| {
        if !value.is_null() {
            match key {
                "needs_start" => needs = value.as_bool()?,
                "state" => open = value.as_str()? == "open",
                _ => (),
            }
        }
        Some(())
    })
    .is_some()
        && (needs || open)
}

impl Evidence {
    fn fold_veto(&self) -> bool {
        if !matches!(self.owner_alert.as_str(), "" | "none") || !matches!(self.unrecovered_error.as_str(), "" | "none")
        {
            return true;
        }
        let names = &self.legacy_fold_tool_names;
        if names.is_empty() || self.owner_alert == "none" {
            return false;
        }
        // The legacy fixture encodes a fold with one error. Even an explicit recovery cannot
        // vouch for an incomplete tool inventory or rule out a hidden owner alert.
        self.unrecovered_error.is_empty()
            || names.len() >= 10
            || names.iter().any(|name| {
                matches!(
                    tools::bare(name),
                    "notify_user"
                        | "phone_notify"
                        | "ask_user"
                        | "urgent_call"
                        | "ask_escalate"
                        | "task_review"
                        | "supervision_finish"
                        | "interaction_answer"
                        | "task_plan"
                        | "persona_call"
                        | "persona_tool_call"
                )
            })
    }

    fn receipt_veto(&self) -> bool {
        if !self.ask_escalate_receipt.is_empty()
            && !tools::internal_escalation(tools::receipt_body(&self.ask_escalate_receipt))
        {
            return true;
        }
        if !self.task_plan_receipt.is_empty() && plan_needs_start(tools::receipt_body(&self.task_plan_receipt).trim()) {
            return true;
        }
        let body = tools::receipt_body(&self.task_review_receipt).trim();
        self.task_review_verdict == "needs_user"
            || (!body.is_empty() && escalated(body))
            || self.task_review_verdict == "accepted"
                && !tools::strict_object(body).is_some_and(|obj| obj["background"] == true && tools::no_error(&obj))
    }

    fn category(&self) -> Category {
        if !self.has_items
            || self.waiting_on_owner
            || self.needs_attention
            || self.owner_request_context
            || self.historical_card_answer
            || self.owner_subscribed
            || self.owner_quoted
            || self.absorbed_owner_message
            || self.wake
            || self.supervision_user
            || self.supervision_level == "user"
            || self.has_ask_user
            || self.has_urgent_call
            || self.has_notify_user
            || self.has_user_facing_task_review
            || self.has_user_facing_ask_escalate
            || self.has_terminal_error_or_refusal
            || !self.notice_error_text.is_empty()
            || matches!(
                self.injected_state.as_str(),
                "limit_continue" | "limit_fallback" | "wake"
            )
            || cut_off(&self.reply_text)
            || self.fold_veto()
            || self.receipt_veto()
        {
            return Category::Inline;
        }
        let state = if self.injected_state.is_empty() && !self.supervision_level.is_empty() {
            "supervise"
        } else {
            &self.injected_state
        };
        match (self.injected_kind.as_str(), state) {
            ("task_notice", "done") => return Category::Notice,
            ("extension_event", "info") => return Category::Extension,
            ("task_notice" | "extension_event", _) => return Category::Inline,
            _ => (),
        }
        let titled = !self.source_title.trim().is_empty();
        let routine = self.source_push == "asked" || self.quiet_scheduled_run;
        match self.source_kind {
            Source::Supervision => Category::Supervision,
            Source::Conversation => Category::Conversation,
            Source::ScheduledTask => Category::ScheduledTask,
            Source::Patrol if routine => Category::Patrol,
            Source::Followup if titled && routine => Category::Patrol,
            // Only a missing source can fall back to SourceFromInjected. A future source cannot.
            Source::Absent if self.injected_kind == "followup" => {
                if self.quiet_scheduled_run && (titled || matches!(state, "daily" | "interval")) {
                    Category::Patrol
                } else {
                    Category::Inline
                }
            }
            Source::Absent if state == "supervise" => Category::Supervision,
            _ => Category::Inline,
        }
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "main_chat_background: invalid input";
    let evidence: Evidence = replay_record(json).ok_or(INVALID)?;
    serde_json::to_string(&evidence.category()).map_err(|_| INVALID)
}
