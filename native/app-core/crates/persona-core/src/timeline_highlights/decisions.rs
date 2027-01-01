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
    unanswered: bool,
}

fn dismissed(value: &str) -> bool {
    matches!(
        value.trim().to_ascii_lowercase().as_str(),
        "withdrawn"
            | "cleared"
            | "unreadable"
            | "expired"
            | "replied_in_chat"
            | "cancelled"
            | "canceled"
            | "dismissed"
            | "pending"
            | "open"
            | "defaulted"
            | "auto_started"
    )
}

fn receipt(body: &str) -> Option<Answer> {
    let mut answer = Answer::default();
    embedded_fields(body, |name, value| {
        if value.is_null() {
            return Some(());
        }
        match name {
            "visibility" => {
                answer.visibility = match value.as_str()? {
                    "user" => Visibility::User,
                    "silent" => Visibility::Silent,
                    _ => Visibility::Unknown,
                }
            }
            "noop" => answer.noop = value.as_bool()?,
            "downgraded" => answer.downgraded = value.as_bool()?,
            "background" => answer.background = value.as_bool()?,
            "dismiss" | "cancel" | "cancelled" | "pending" | "remembered" | "auto_started" | "defaulted" => {
                answer.unanswered |= value.as_bool()?;
            }
            "by" | "answered_by" => answer.unanswered |= !value.as_str()?.trim().is_empty(),
            "action" => answer.unanswered |= value.as_str()?.trim().eq_ignore_ascii_case("cancel"),
            "reason" | "status" => answer.unanswered |= dismissed(value.as_str()?),
            _ => (),
        }
        Some(())
    })?;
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
    let parsed = if body.starts_with('{') { receipt(body) } else { None };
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
    out.decision = parsed.map_or_else(|| answered(body, card), |answer| !answer.unanswered);
    out
}
