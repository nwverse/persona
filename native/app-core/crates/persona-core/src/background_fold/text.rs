//! Transcript markers, not localized copy. Match the start of an error or a canonical whole
//! line as in assistantwire.CutOff; a quotation in a progress update is not a failed answer.

use super::{Item, Kind, Role};
use crate::projection_input::{attribute_tails, is_relay, title_marker};
use crate::turns::leading_context;

pub(super) struct Opening<'a> {
    pub body: &'a str,
    pub source: Option<&'a str>,
    pub relay: bool,
    pub quoted: bool,
}

/// Only the block immediately after the first complete relay can carry the owner's own words.
pub(super) fn opening(text: &str) -> Opening<'_> {
    let mut opening = Opening {
        body: text,
        source: None,
        relay: false,
        quoted: false,
    };
    while let Some((attrs, body, rest)) = leading_context(opening.body) {
        if opening.source.is_none() && attribute_tails(attrs, r#"kind="message-source""#).next().is_some() {
            opening.source = Some(body);
        }
        if !opening.relay && is_relay(attrs, body.trim()) {
            opening.relay = true;
            opening.quoted = leading_context(rest).is_some_and(|(attrs, _, _)| owner_quote(attrs));
        }
        opening.body = rest;
    }
    opening.body = opening.body.trim();
    opening
}

fn owner_quote(attrs: &str) -> bool {
    let Some(rest) = attrs.trim_ascii().strip_prefix(r#"kind="owner-request""#) else {
        return false;
    };
    rest.starts_with(|c: char| c.is_ascii_whitespace())
        && rest
            .trim_ascii_start()
            .strip_prefix("message_id=\"")
            .and_then(|s| s.strip_suffix('"'))
            .is_some_and(|id| !id.is_empty() && !id.contains('"'))
}

/// Only the distinctions from prompts.ParseInjected needed for a settled background round.
#[derive(Clone, Copy, Eq, PartialEq)]
pub(super) enum Prompt {
    User,
    Supervision,
    Followup,
    Continuation,
    Other,
}

impl Item {
    pub(super) fn prompt(&self, body: &str) -> Option<Prompt> {
        if let Some(injected) = &self.injected {
            return Some(match (injected.kind.as_deref(), injected.state.as_deref()) {
                _ if injected.level.as_deref() == Some("user") => Prompt::User,
                (_, Some("limit_continue" | "limit_fallback" | "wake")) => Prompt::Continuation,
                (Some("system"), Some("supervise")) => Prompt::Supervision,
                (Some("followup"), _) => Prompt::Followup,
                _ => Prompt::Other,
            });
        }
        let (head, rest) = body.split_once('\n').unwrap_or((body, ""));
        if crate::turns::supervision_template(body) {
            // The first exact level belongs to the digest. A task may quote another one later.
            for line in rest.split('\n') {
                match line.trim_end_matches([' ', '\t', '\r']) {
                    r#"<persona-supervision level="user" />"# => return Some(Prompt::User),
                    r#"<persona-supervision level="info" />"# | r#"<persona-supervision level="triage" />"# => break,
                    _ => (),
                }
            }
            return Some(Prompt::Supervision);
        }
        if !rest.trim().is_empty()
            && (matches!(head, "<persona-limit-continue />" | "<persona-limit-fallback />")
                || head.starts_with("<persona-wake>") && title_marker(head, "wake"))
        {
            return Some(Prompt::Continuation);
        }
        // i18n-ignore: historical usage-limit, wake and scheduled-run templates.
        if head.starts_with("⏰（Persona 叫你接着做）订阅的用量额度已经重置了") {
            return Some(Prompt::Continuation);
        }
        if head.starts_with('⏰') && crate::cache_window::automatic_prompt(body) {
            return Some(if head.starts_with("⏰（") {
                Prompt::Continuation
            } else {
                Prompt::Followup
            });
        }
        None
    }
}

const INTERRUPTED: &str = "已中断"; // i18n-ignore: transcript.InterruptedNotice
const API_NOTICE: &str = "API 错误："; // i18n-ignore: transcript.APIErrorPrefix
const RETRYING: &str = "（正在重试）"; // i18n-ignore: transcript.APIRetrying

impl Item {
    fn answer(&self) -> bool {
        self.role == Role::Assistant && self.kind == Kind::Text && self.narration != Some(true)
    }

    pub(super) fn interrupt(&self) -> bool {
        self.kind == Kind::Notice && self.text() == INTERRUPTED
    }

    pub(super) fn failure(&self) -> bool {
        if self.model_refusal.is_some() {
            return true;
        }
        if self.answer() {
            return self.is_error == Some(true) || cut_off(self.text());
        }
        if self.kind != Kind::Notice || self.task.is_some() || self.wake == Some(true) {
            return false;
        }
        let text = self.text().trim_end_matches([' ', '\t', '\r', '\n']);
        text == INTERRUPTED || (text.starts_with(API_NOTICE) && !text.ends_with(RETRYING)) || cut_off(text)
    }

    pub(super) fn formal_reply(&self) -> bool {
        let text = self.text().trim();
        if !self.answer() || self.codex_heartbeat_quiet == Some(true) || text.is_empty() || self.failure() {
            return false;
        }
        let words = text.trim_end_matches(['.', '。', '!', '！', ' ']); // i18n-ignore: runtime placeholders
        self.full_size.unwrap_or_default() > 0
            || !["no response requested", "(no content)", "no content", "[no content]"]
                .iter()
                .any(|s| words.eq_ignore_ascii_case(s))
    }

    // Only after a completed silent supervision round. Never suppress a refusal or an interrupt.
    pub(super) fn tail_noise(&self) -> bool {
        if self.model_refusal.is_some() {
            return false;
        }
        let lower = self.text().trim().to_ascii_lowercase();
        let message = lower.strip_prefix("api error:").unwrap_or(&lower).trim();
        lower.is_empty()
            || message.contains("response encountered a generation error")
            || matches!(
                message,
                "no response returned." | "no response returned. please try again."
            )
    }
}

pub(crate) fn cut_off(text: &str) -> bool {
    let text = text.trim();
    const PREFIXES: &[&str] = &[
        "API Error:",
        "There's an issue with the selected model",
        "Failed to authenticate",
        "OAuth token has expired",
        "Invalid API key",
        "Not logged in ·",
        "Request too large",
        "Please run /login",
        "Login expired ·",
        "OAuth token revoked ·",
        "Login reached its time limit ·",
        "Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at ",
    ];
    if PREFIXES.iter().any(|prefix| text.starts_with(prefix))
        || usage_limit(text)
        || context_overflow(text)
        || media_budget(text)
    {
        return true;
    }
    if let Some(rest) = text.strip_prefix("The '")
        && let Some((model, account)) = rest.split_once("' model is not supported when using ")
    {
        return !model.is_empty() && !model.contains('\'') && !account.is_empty() && !text.contains(['\r', '\n']);
    }
    if starts_ascii(text, "this conversation was compacted natively by ") {
        let lower = text.to_ascii_lowercase();
        return lower.contains("compaction is sealed") && lower.contains("to that account");
    }
    text.strip_suffix('.').unwrap_or(text) == "⚠ NOT_FOUND (code 404): Requested entity was not found"
}

fn starts_ascii(text: &str, prefix: &str) -> bool {
    text.get(..prefix.len())
        .is_some_and(|start| start.eq_ignore_ascii_case(prefix))
}

// The limit must be a word in the first clause, at most 40 characters after the prefix.
fn usage_limit(text: &str) -> bool {
    let word = |b: &u8| b.is_ascii_alphanumeric() || *b == b'_';
    if let Some(rest) = text
        .strip_prefix("You've hit your ")
        .or_else(|| text.strip_prefix("You’ve hit your "))
    {
        let clause = rest.split(['·', '\n', '.']).next().unwrap_or_default();
        return clause.char_indices().take(41).any(|(i, _)| {
            clause[i..].starts_with("limit")
                && !clause.as_bytes()[..i].last().is_some_and(word)
                && !clause.as_bytes().get(i + 5).is_some_and(word)
        });
    }
    let text = text.strip_prefix('⚠').map_or(text, |s| {
        s.trim_start_matches('\u{fe0f}').trim_start_matches([' ', '\t'])
    });
    let text = text
        .strip_prefix("RESOURCE_EXHAUSTED:")
        .or_else(|| text.strip_prefix("RESOURCE_EXHAUSTED (code 429):"))
        .map_or(text, |s| s.trim_start_matches([' ', '\t']));
    ["Individual quota reached", "Third-party quota reached"]
        .iter()
        .any(|s| {
            text.strip_prefix(s)
                .is_some_and(|rest| !rest.as_bytes().first().is_some_and(word))
        })
}

fn context_overflow(text: &str) -> bool {
    const PROMPT: &str = "prompt is too long";
    const FAILED: &str = "automatic compaction failed";
    if !starts_ascii(text, PROMPT) {
        return false;
    }
    let rest = &text[PROMPT.len()..];
    if matches!(rest, "" | ".") {
        return true;
    }
    let Some(reason) = rest.trim_start().strip_prefix('·').map(str::trim_start) else {
        return false;
    };
    if !starts_ascii(reason, FAILED) {
        return false;
    }
    let tail = &reason[FAILED.len()..];
    matches!(tail, "" | ".")
        || tail
            .strip_prefix(':')
            .map(str::trim_start)
            .or_else(|| tail.strip_prefix(" - "))
            .or_else(|| tail.trim_start().strip_prefix('('))
            .is_some_and(|s| !s.is_empty() && !s.starts_with(char::is_whitespace) && !s.contains(['\r', '\n']))
}

// assistantwire.InlineMediaBudgetCanonicalLine: a runtime prefix and a budget error in
// the remaining text. A bare explanation or a quote later in the answer is not enough.
fn media_budget(text: &str) -> bool {
    let text = text.strip_prefix(API_NOTICE).unwrap_or(text).trim();
    const REQUEST: &str = "request inline media budget exceeded";
    if !["pre-invocation hook:", "resolving message[", "mediaresolve:", REQUEST]
        .iter()
        .any(|prefix| starts_ascii(text, prefix))
        || text.contains('\n')
    {
        return false;
    }
    let lower = text.to_ascii_lowercase();
    let budget = |s: &str| s.contains("inline media budget exceeded") || s.contains("request media exceeds limit");
    if let Some(rest) = lower.strip_prefix(REQUEST) {
        return !rest
            .as_bytes()
            .first()
            .is_some_and(|c| c.is_ascii_alphanumeric() || *c == b'_')
            && budget(rest);
    }
    let Some((prefix, rest)) = lower.split_once("mediaresolve:") else {
        return false;
    };
    let prefix = prefix.trim_end();
    if let Some(hook) = prefix.strip_prefix("pre-invocation hook:") {
        return hook.ends_with(':') && budget(rest);
    }
    let resolved = prefix
        .strip_prefix("resolving message[")
        .and_then(|s| s.split_once(']'))
        .is_some_and(|(index, suffix)| {
            !index.is_empty()
                && index.bytes().all(|c| c.is_ascii_digit())
                && suffix.starts_with(char::is_whitespace)
                && suffix.trim_start() == "media:"
        });
    (prefix.is_empty() || resolved) && budget(rest)
}
