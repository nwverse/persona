//! Only a paired, successful decision card can establish an owner answer. Promotion
//! of a supervision round and classification of a decision are independent signals.

use super::{Block, ReceiptReader};
use crate::background_fold::tools::{bare, inner, receipt_body};
use crate::projection_input::embedded_fields;
use serde_json::Value;

#[derive(Default)]
pub(super) struct Evidence {
    pub decision: bool,
    pub promoted: bool,
    pub silent: bool,
}

#[derive(PartialEq)]
enum Card {
    Ask,
    QuestionOrPlan,
}

#[derive(Default, PartialEq)]
enum Visibility {
    User,
    Silent,
    #[default]
    Unknown,
}

#[derive(Default)]
struct Answer {
    visibility: Visibility,
    background: bool,
    noop: bool,
    downgraded: bool,
    dismiss: bool,
    cancel: bool,
    cancelled: bool,
    pending: bool,
    remembered: bool,
    auto_started: bool,
    defaulted: bool,
    has_by: bool,
    has_answered_by: bool,
    cancel_action: bool,
    dismissed_reason: bool,
    dismissed_status: bool,
}

impl Answer {
    // Each field can be overwritten independently. Combine the final predicates only
    // after decoding: clearing `by` must not clear `answered_by`, for example.
    fn unanswered(&self) -> bool {
        self.dismiss
            || self.cancel
            || self.cancelled
            || self.pending
            || self.remembered
            || self.auto_started
            || self.defaulted
            || self.has_by
            || self.has_answered_by
            || self.cancel_action
            || self.dismissed_reason
            || self.dismissed_status
    }
}

fn dismissed(value: &str, reader: ReceiptReader) -> bool {
    match value.trim().to_ascii_lowercase().as_str() {
        "unreadable" => reader == ReceiptReader::Hub,
        "withdrawn" | "cleared" | "expired" | "replied_in_chat" | "cancelled" | "canceled" | "dismissed"
        | "pending" | "open" | "defaulted" | "auto_started" => true,
        _ => false,
    }
}

fn receipt(body: &str, reader: ReceiptReader) -> Option<Answer> {
    let mut answer = Answer::default();
    let mut assign = |name: &str, value: &Value| {
        if value.is_null() {
            return Some(());
        }
        let flag = || match reader {
            ReceiptReader::Hub => value.as_bool(),
            ReceiptReader::Harmony => Some(value == true),
        };
        let text = || match reader {
            ReceiptReader::Hub => value.as_str(),
            ReceiptReader::Harmony => Some(value.as_str().unwrap_or_default()),
        };
        match name {
            "visibility" => {
                answer.visibility = match text()? {
                    "user" => Visibility::User,
                    "silent" => Visibility::Silent,
                    _ => Visibility::Unknown,
                }
            }
            // The older TypeScript finish reader considers only visibility.
            "noop" if reader == ReceiptReader::Hub => answer.noop = flag()?,
            "downgraded" if reader == ReceiptReader::Hub => answer.downgraded = flag()?,
            "background" => answer.background = flag()?,
            "dismiss" => answer.dismiss = flag()?,
            "cancel" => answer.cancel = flag()?,
            "cancelled" => answer.cancelled = flag()?,
            "pending" => answer.pending = flag()?,
            "remembered" => answer.remembered = flag()?,
            "auto_started" => answer.auto_started = flag()?,
            "defaulted" => answer.defaulted = flag()?,
            "by" => answer.has_by = !text()?.trim().is_empty(),
            "answered_by" => answer.has_answered_by = !text()?.trim().is_empty(),
            "action" => answer.cancel_action = text()?.trim().eq_ignore_ascii_case("cancel"),
            "reason" => answer.dismissed_reason = dismissed(text()?, reader),
            "status" => answer.dismissed_status = dismissed(text()?, reader),
            _ => (),
        }
        Some(())
    };
    match reader {
        // The Go struct sees every occurrence in order, even an earlier type error.
        ReceiptReader::Hub => embedded_fields(body, assign)?,
        // JSON.parse keeps only the last value of each exact key, including null.
        ReceiptReader::Harmony => {
            let fields: serde_json::Map<String, Value> = serde_json::from_str(body).ok()?;
            for (name, value) in &fields {
                assign(name, value)?;
            }
        }
    }
    Some(answer)
}

// i18n-ignore: exact historical agent result text, not localized UI strings.
fn answered(body: &str, card: Card) -> bool {
    let lower = body.to_lowercase();
    if lower.starts_with("the user answered:") {
        return true;
    }
    card == Card::QuestionOrPlan
        && !body.is_empty()
        && ![
            "the designated supervisor answered",
            "the assistant answered your questions",
            "answered by the assistant",
            "answered_by_assistant",
            "助手按我的规则先替我答了",
            "アシスタントが私のルールに従って先に回答しました",
            "taken by default",
            "answered_by_default",
            "automatic start",
            "for dispatch without asking",
            "withdrawn",
            "expired without",
            "cleared before answer",
            "closed this question without answering",
            "was cancelled",
            "was canceled",
            "did not answer",
            "did not pick an option",
            "nobody answered",
            "分钟内没有人回答",
            "分以内に誰も回答しませんでした",
            "did not wait for the answer",
            "no longer holds this turn",
            "ended without a supervisor answer",
        ]
        .iter()
        .any(|needle| lower.contains(needle))
}

fn body(text: &str, reader: ReceiptReader) -> &str {
    match reader {
        ReceiptReader::Hub => receipt_body(text).trim(),
        ReceiptReader::Harmony => {
            let text = receipt_body(text.trim());
            text.strip_prefix('[')
                .and_then(|s| s.split_once(']'))
                .map_or(text, |(_, tail)| tail)
                .trim()
        }
    }
}

pub(super) fn evidence(call: &Block, result: &Block, reader: ReceiptReader) -> Evidence {
    let mut out = Evidence::default();
    // A scoped decision namespace is not enough to promote a supervision round. The
    // single-underscore and call-style MCP adapters accept lower-case tool names only.
    let raw = call.tool_name.as_str();
    let mut name = bare(raw);
    let mut input = call.tool_input.as_ref().unwrap_or(&Value::Null);
    let folded = matches!(name, "persona_tool_call" | "persona_call");
    if folded {
        let Ok((tool, arguments)) = inner(name, input) else {
            return out;
        };
        name = bare(tool);
        input = arguments;
    }
    let body = body(&result.text, reader);
    let parsed = if body.starts_with('{') {
        receipt(body, reader)
    } else {
        None
    };
    match name {
        "ask_user" | "notify_user" | "urgent_call" => out.promoted = true,
        "supervision_finish" | "interaction_answer" => {
            if let Some(ref answer) = parsed {
                out.promoted = answer.visibility == Visibility::User;
                out.silent = answer.visibility == Visibility::Silent && !answer.noop && !answer.downgraded;
            }
        }
        "task_review" => {
            out.promoted = input["verdict"] == "needs_user"
                || input["verdict"] == "accepted"
                    && (input["user_check"] == true || !parsed.as_ref().is_some_and(|a| a.background))
        }
        _ => (),
    }
    // Decision cards also use scoped server names. Only ask_user is a dispatchable decision tool.
    let direct = if raw.starts_with("mcp__persona_") {
        raw.rsplit("__").next().unwrap_or(raw)
    } else {
        raw
    };
    let card = match direct {
        _ if name == "ask_user" || direct == "ask_user" => Card::Ask,
        "AskUserQuestion" | "ExitPlanMode" if !folded => Card::QuestionOrPlan,
        _ => return out,
    };
    out.decision = parsed.map_or_else(|| answered(body, card), |answer| !answer.unanswered());
    out
}
