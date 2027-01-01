//! Legacy text fallback only. The caller first checks for unmarked user text without
//! an app message ID or peer sender. Never infer a task ID or newer hub-only markers.

#![forbid(unsafe_code)]

use std::borrow::Cow;

use serde::{Deserialize, Serialize};

use crate::projection_input::{Record, attribute_tails, message_source};
use crate::turns::{leading_context, unprotected_source};

pub const MAX_TEXT_BYTES: usize = 64 * 1024;
// Allow a fully JSON-escaped text field, but bound the decoder's work too.
const MAX_REQUEST_BYTES: usize = 512 * 1024;
const INVALID: &str = "injected: invalid input";

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input<'a> {
    #[serde(borrow)]
    text: Cow<'a, str>,
}

/// The state determines the kind. A task cannot have a wake state, for example.
#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum InjectedKind {
    TaskNotice,
    Followup,
    System,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum InjectedState {
    Done,
    Needs,
    Interrupted,
    Failed,
    Once,
    Daily,
    Interval,
    Wake,
    LostTasks,
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Injected<'a> {
    kind: InjectedKind,
    state: InjectedState,
    #[serde(skip_serializing_if = "str::is_empty")]
    title: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    machine: &'a str,
    line: String,
    #[serde(skip_serializing_if = "str::is_empty")]
    detail: &'a str,
}

// Context attribute values in the protocol escape angle brackets. Never skip a
// possibly truncated tag and thereby discard evidence of user authorship.
fn complete_attributes(attrs: &str) -> bool {
    let mut quote = None;
    for byte in attrs.bytes() {
        match quote {
            None if matches!(byte, b'\'' | b'"') => quote = Some(byte),
            Some(q) if q == byte => quote = None,
            _ => (),
        }
    }
    quote.is_none()
}

// i18n-ignore: exact historical transcript grammar and canonical zh-Hans wire lines, not UI copy.
fn recognize(mut text: &str) -> Option<Injected<'_>> {
    // Only the first top-level source is authoritative. A protected quotation or broken
    // source must not turn into a notice when its enclosing context is stripped.
    let mut saw_source = false;
    while let Some((attrs, body, rest)) = leading_context(text) {
        // A slash immediately after the tag name is not a snapshot. An unmatched quote
        // may mean the scanner stopped at '>' inside an attribute, before a user marker.
        if attrs.starts_with('/') || !complete_attributes(attrs) {
            return None;
        }
        if !saw_source && attribute_tails(attrs, r#"kind="message-source""#).next().is_some() {
            // Both Go's folded keys and the native exact keys must permit inference.
            message_source(body)?;
            let source = unprotected_source(body)?;
            if let Some(author) = source.get("author") {
                author.as_str()?;
            }
            // Apple and Android also protect reactions with a contradictory delivery ID.
            if source["kind"] == "reaction"
                && let Some(relay) = source.get("relay_id")
            {
                let reaction = source.get("reaction_id")?.as_str()?;
                if reaction.trim().is_empty() || relay.as_str()? != reaction {
                    return None;
                }
            }
            saw_source = true;
        }
        text = rest;
    }
    // Every historical header starts with one of these three scalars. For ordinary
    // messages, avoid scanning a long first line or trimming a long whitespace tail.
    let text = text.trim_start();
    if !text.starts_with(['🔔', '⏰', '⚠']) {
        return None;
    }
    let text = text.trim_end();
    let (head, rest) = text.split_once('\n').unwrap_or((text, ""));
    let (state, title, machine) = if let Some(task) = head.strip_prefix("🔔 任务「") {
        if !rest.contains("这是 Persona 的任务通知") {
            return None;
        }
        task_notice(task)?
    } else if let Some(wake) = head.strip_prefix("⏰（Persona 叫醒你，第 ") {
        let (attempt, wait) = wake.split_once(" 次）你上一轮停下时说在等「")?;
        if attempt.is_empty() || !attempt.bytes().all(|b| b.is_ascii_digit()) {
            return None;
        }
        (InjectedState::Wake, wait.split_once('」')?.0, "")
    } else if let Some(run) = head.strip_prefix("⏰ ") {
        let (state, title) = followup(run.strip_suffix('）')?)?;
        (state, title, "")
    } else if head.starts_with("⚠️ 运行你的 node 刚重启过") {
        (InjectedState::LostTasks, "", "")
    } else {
        return None;
    };

    use InjectedKind::{Followup, System, TaskNotice};
    use InjectedState::*;
    let (kind, line, detail) = match state {
        Done => (TaskNotice, format!("任务「{title}」做完了"), ""),
        Needs => (TaskNotice, format!("任务「{title}」在等你"), ""),
        Interrupted => (TaskNotice, format!("任务「{title}」被打断了"), ""),
        Failed => (TaskNotice, format!("任务「{title}」没开起来"), ""),
        Once => (Followup, format!("跟进「{title}」到时间了"), followup_detail(rest)),
        Daily | Interval => (Followup, format!("定时任务「{title}」开始运行"), followup_detail(rest)),
        Wake => (Followup, format!("Persona 叫醒了它：看看「{title}」好了没有"), ""),
        LostTasks => {
            let count = rest.split('\n').filter(|line| line.starts_with("- ")).count();
            let line = if count == 0 {
                "助手所在电脑上的 Persona 重启过，后台任务停了".to_owned()
            } else {
                format!("助手所在电脑上的 Persona 重启过，{count} 个后台任务停了")
            };
            (System, line, "")
        }
    };
    Some(Injected {
        kind,
        state,
        title,
        machine,
        line,
        detail,
    })
}

// Greedy title: the rightmost delimiter with a complete status and optional nonempty
// machine wins. A bare delimiter in a title or machine is not a boundary.
fn task_notice(task: &str) -> Option<(InjectedState, &str, &str)> {
    use InjectedState::*;
    task.rmatch_indices('」').find_map(|(i, delimiter)| {
        let (title, suffix) = task.split_at(i);
        if title.is_empty() {
            return None;
        }
        let suffix = &suffix[delimiter.len()..];
        let (state, tail) = [
            (Done, "做完了"),
            (Needs, "在等用户"),
            (Interrupted, "被模型服务出错打断了"),
            (Failed, "没开起来"),
        ]
        .into_iter()
        .find_map(|(state, word)| Some((state, suffix.strip_prefix(word)?)))?;
        let machine = if tail.is_empty() {
            ""
        } else {
            tail.strip_prefix('（')?.strip_suffix('）').filter(|s| !s.is_empty())?
        };
        Some((state, title, machine))
    })
}

fn followup(run: &str) -> Option<(InjectedState, &str)> {
    let (state, title) = if let Some(title) = run.strip_suffix("（你之前安排的跟进") {
        (InjectedState::Once, title)
    } else if let Some(title) = run.strip_suffix("（定时任务") {
        (InjectedState::Daily, title)
    } else {
        // The interval may contain an opening parenthesis, but never a closing one.
        let (i, marker) = run
            .rmatch_indices("（定时任务，每 ")
            .find(|(i, s)| i + s.len() < run.len())?;
        if run[i + marker.len()..].contains('）') {
            return None;
        }
        (InjectedState::Interval, &run[..i])
    };
    (!title.is_empty()).then_some((state, title))
}

fn followup_detail(rest: &str) -> &str {
    // The separator can start immediately after the header, or after more notes.
    let Some(body) = rest
        .strip_prefix('\n')
        .or_else(|| rest.split_once("\n\n").map(|(_, body)| body))
    else {
        return "";
    };
    let body = body.trim();
    if let Some((prompt, _)) = body.rsplit_once("\n\n（知识库") {
        prompt.trim()
    } else if body.starts_with("（知识库") {
        ""
    } else {
        body
    }
}

/// An ordinary message is a successful `None`. Reject oversize input rather than
/// classifying a truncated prefix and possibly hiding the owner's words.
pub fn parse(text: &str) -> Result<Option<Injected<'_>>, &'static str> {
    if text.len() > MAX_TEXT_BYTES {
        return Err(INVALID);
    }
    Ok(recognize(text))
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > MAX_REQUEST_BYTES {
        return Err(INVALID);
    }
    let input: Record<Input<'_>> = serde_json::from_str(json).map_err(|_| INVALID)?;
    match parse(&input.text)? {
        Some(message) => serde_json::to_string(&message).map_err(|_| "injected: invalid result"),
        None => Ok("null".to_owned()),
    }
}
