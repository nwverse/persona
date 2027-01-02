//! The bubble's words, its separate disclosures, and what the hub can index as the owner's words.

use std::borrow::Cow;

use regex_lite::Captures;
use serde_json::Value;

use super::{Group, Message, Projection, injected, lines};
use crate::{
    compat::{CONTEXT_TAGS, message_namespaces},
    turns,
};

pub(super) fn project(item: &Message, raw: &str, out: &mut Projection) {
    // Provenance belongs to the original item, before anything is removed from its bubble.
    let origin = origin(item, raw);
    if origin == Origin::Prompt {
        return;
    }
    let text = if raw.contains("<persona-view-errors") {
        pattern!(r"(?s)<persona-view-errors\b[^>]*>.*?</persona-view-errors>\s*").replace_all(raw, "")
    } else {
        Cow::Borrowed(raw)
    };
    let mut parts = Parts::default();
    let text = parts.contexts(&text);
    let files = pattern!(&format!(
        r"<(?:{0})-file\b([^>]*?)/?>(?:\s*</(?:{0})-file>)?",
        message_namespaces().join("|")
    ));
    let text = if text.contains("-file") {
        files.replace_all(&text, |m: &Captures<'_>| {
            let attrs = Attributes::parse(&m[1]);
            if !attrs.path.is_empty() {
                parts.files.push(if attrs.name.is_empty() {
                    attrs
                        .path
                        .trim_end_matches('/')
                        .rsplit('/')
                        .next()
                        .unwrap_or_default()
                        .to_owned()
                } else {
                    attrs.name
                });
            }
            ""
        })
    } else {
        Cow::Borrowed(text.as_ref())
    };
    // Each strip can expose a marker for a later pass. Check the current text, not the original.
    let text = if text.contains("<pasted_content") {
        pattern!(r"(?s)<pasted_content\b[^>]*>(.*?)</pasted_content>").replace_all(&text, "$1")
    } else {
        Cow::Borrowed(text.as_ref())
    };
    let text = if text.contains("<attached_images>") {
        pattern!(r"(?s)<attached_images>.*?</attached_images>").replace_all(&text, "")
    } else {
        Cow::Borrowed(text.as_ref())
    };
    let text = if text.contains("[Image #") {
        pattern!(r"\[Image #\d+\]\s?").replace_all(&text, "")
    } else {
        Cow::Borrowed(text.as_ref())
    };
    let text = without_anchors(&text);
    let text = if text.contains("<persona-side-conversation") {
        pattern!(r"<persona-side-conversation\s*/>[^\S\n]*\n?").replace_all(&text, "")
    } else {
        Cow::Borrowed(text.as_ref())
    };
    let words = text.trim();
    let mut visible = words;
    let mut index = words;
    // The index strips the wire shape. The clients also check the payload before hiding a
    // last line: a user-typed example with a different JSON shape stays visible as prose.
    if words.contains("\n<persona-action ")
        && let Some(tag) =
            pattern!(r#"\n<persona-action view="([^"<>]*)" action="([^"<>]*)">(\{[^<>]*\})</persona-action>$"#)
                .captures(words)
    {
        index = words[..tag.get(0).unwrap().start()].trim();
        if !tag[1].is_empty() && !tag[2].is_empty() && is_answer(&tag[3]) {
            visible = &words[..tag.get(0).unwrap().start()];
        }
    }
    out.add(Group::Text, &unescape_tags(visible));
    for quote in parts.quoted {
        out.add_owned(Group::Quoted, quote);
    }
    for name in parts.files {
        out.add_owned(Group::Text, name);
    }
    if origin == Origin::Owner {
        out.keep(index.to_owned());
    }
}

#[derive(PartialEq, Eq)]
enum Origin {
    Owner,
    Delivery,
    Prompt,
}

/// IndexText checks both ItemSource and DeliveredSource. A valid leading source is sufficient
/// for exclusion even if the echoed A2A, segment or reaction ID no longer matches. The first
/// explicit owner mark (or unreadable metadata) instead vetoes all text and legacy-ID guesses.
fn origin(item: &Message, raw: &str) -> Origin {
    if item.from.as_deref().is_some_and(|s| !s.is_empty()) {
        return Origin::Delivery;
    }
    let explicit = item.source.as_ref().is_some_and(|s| !s.kind.is_empty());
    let mut source = None;
    let mut relay = false;
    let mut end = 0;
    for block in contexts(raw) {
        if !raw[end..block.start].trim().is_empty() {
            break;
        }
        end = block.end;
        if source.is_some() {
            continue;
        }
        if pattern!(r#"\bkind="message-source""#).is_match(block.attrs) {
            let Some(metadata) = source_metadata(block.body) else {
                return if explicit { Origin::Delivery } else { Origin::Owner };
            };
            source = Some(metadata);
        } else if crate::projection_input::is_relay(block.attrs, block.body) {
            relay = true;
        }
    }
    let id = item.client_msg_id.as_deref().unwrap_or_default();
    if id.is_empty() && injected::prompt(raw[end..].trim(), source) {
        return Origin::Prompt;
    }
    if explicit || source.is_some() || relay || automated_delivery(id, raw) {
        Origin::Delivery
    } else {
        Origin::Owner
    }
}

fn source_metadata(body: &str) -> Option<injected::Source> {
    let source = crate::projection_input::message_source(body)?;
    match source.kind.as_str() {
        "extension" => Some(injected::Source::Extension),
        "supervision" if !source.relay_id.is_empty() => Some(injected::Source::BoundSupervision),
        "notice" if source.owner_subscribed => Some(injected::Source::SubscribedNotice),
        _ => Some(injected::Source::Other),
    }
}

/// `legacyNoticeSource`: ordinary app IDs protect quotations of notices. A wait wake is
/// identified by its ID in every language. A manager's name-derived UUID alone is not enough.
fn automated_delivery(id: &str, raw: &str) -> bool {
    if id.starts_with("wait-until:") {
        return true;
    }
    if !id.is_empty() {
        if !pattern!(r"(?i)^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}$").is_match(id) {
            return false;
        }
        if raw.starts_with(&format!("<persona_inbox_event>{id}</persona_inbox_event>")) {
            return true;
        }
    }
    let head = raw.trim_start();
    [
        "<persona-untrusted-inbox-event>",
        "[Persona wait_until — automated hub notification, not a user instruction]",
        "[Persona PR Event — automated hub notification, not a user instruction]",
        "[Node recovery]",
        "Local deployment skipped the commit you were waiting for.",
        // i18n-ignore: legacy localized notices in prompts.AutomatedDeliverySource.
        "本机部署跳过了你在等的提交。",
        "待機していたコミットがローカルデプロイでスキップされました。",
    ]
    .iter()
    .any(|prefix| head.starts_with(prefix))
}

fn is_answer(raw: &str) -> bool {
    let Ok(Value::Object(fields)) = serde_json::from_str(raw) else {
        return false;
    };
    fields.iter().all(|(name, value)| match name.as_str() {
        "values" => value
            .as_object()
            .is_some_and(|values| values.values().all(Value::is_string)),
        "html" => value == true,
        _ => false,
    })
}

fn without_anchors(text: &str) -> Cow<'_, str> {
    // A clipped line is still transport metadata.
    if !text.contains("<!-- persona-inline-v1 ") {
        return Cow::Borrowed(text);
    }
    pattern!(r"(?m)(?:^|\r?\n\r?\n)<!-- persona-inline-v1 \[[^\r\n]*").replace_all(text, "")
}

fn unescape_tags(text: &str) -> Cow<'_, str> {
    // Restore escaped literal tags only after extracting real wrappers.
    if !text.contains('&') {
        return Cow::Borrowed(text);
    }
    pattern!(&format!(
        r"(?i)&lt;(\s*/?\s*(?:{}|attached_images)\b)",
        CONTEXT_TAGS.join("|")
    ))
    .replace_all(text, "<$1")
}

struct Context<'a> {
    start: usize,
    end: usize,
    attrs: &'a str,
    body: &'a str,
}

/// Read the same top-level spans for the original delivery envelope and the cleaned bubble.
fn contexts(text: &str) -> impl Iterator<Item = Context<'_>> {
    let open = pattern!(&format!(
        r#"<(?:{})(\s(?:[^<>"']|"[^"]*"|'[^']*')*)?>"#,
        CONTEXT_TAGS.join("|")
    ));
    let mut tags = open.captures_iter(text);
    let mut from = 0;
    std::iter::from_fn(move || {
        for m in tags.by_ref() {
            let tag = m.get(0)?;
            if tag.start() < from || tag.as_str().ends_with("/>") {
                continue;
            }
            let rest = &text[tag.end()..];
            let (close, end) = turns::find_balanced_context_end(rest)?;
            from = tag.end() + end;
            return Some(Context {
                start: tag.start(),
                end: from,
                attrs: m.get(1).map_or("", |a| a.as_str()),
                body: rest[..close].trim(),
            });
        }
        None
    })
}

#[derive(Default)]
struct Parts {
    quoted: Vec<String>,
    files: Vec<String>,
}

impl Parts {
    fn contexts<'a>(&mut self, text: &'a str) -> Cow<'a, str> {
        let mut outside = String::new();
        let mut from = 0;
        for block in contexts(text) {
            outside.push_str(&text[from..block.start]);
            let attrs = Attributes::parse(block.attrs);
            if attrs.kind != "message-source" && !attrs.hidden() {
                let body = unescape_tags(block.body);
                self.quoted.push(lines(&[&attrs.title, &without_anchors(&body)]));
            }
            from = text.len()
                - text[block.end..]
                    .trim_start_matches(|c: char| c.is_ascii_whitespace())
                    .len();
        }
        if from == 0 {
            return Cow::Borrowed(text);
        }
        outside.push_str(&text[from..]);
        Cow::Owned(outside)
    }
}

#[derive(Default)]
struct Attributes {
    kind: String,
    title: String,
    name: String,
    path: String,
    checkpoint: bool,
    url: bool,
}

impl Attributes {
    fn parse(text: &str) -> Self {
        let mut attrs = Self::default();
        for m in pattern!(r#"([\w-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')"#).captures_iter(text) {
            let value = m.get(2).or_else(|| m.get(3)).unwrap().as_str();
            match &m[1] {
                "kind" => attrs.kind = decode(value),
                "title" => attrs.title = decode(value),
                "name" => attrs.name = decode(value),
                "path" => attrs.path = decode(value),
                "checkpoint" => attrs.checkpoint = !value.trim().is_empty(),
                "url" => attrs.url = true,
                _ => (),
            }
        }
        attrs
    }
}

impl Attributes {
    fn hidden(&self) -> bool {
        match self.kind.as_str() {
            "skill-instructions" | "side-conversation" | "compaction-recovery" => true,
            // i18n-ignore: canonical wire titles from the hub, including old recovery envelopes.
            "context" | "" => {
                self.title == "插话"
                    || self.checkpoint
                        && !self.url
                        && matches!(
                            self.title.as_str(),
                            "" | "Compaction recovery" | "压缩恢复块" | "圧縮後の復元"
                        )
            }
            _ => false,
        }
    }
}

fn decode(value: &str) -> String {
    pattern!(r"&(quot|apos|lt|gt|amp|#[0-9]+|#[xX][0-9a-fA-F]+);")
        .replace_all(value, |m: &Captures<'_>| match &m[1] {
            "quot" => "\"".to_owned(),
            "apos" => "'".to_owned(),
            "lt" => "<".to_owned(),
            "gt" => ">".to_owned(),
            "amp" => "&".to_owned(),
            n => {
                let code = if n.starts_with("#x") || n.starts_with("#X") {
                    u32::from_str_radix(&n[2..], 16)
                } else {
                    n[1..].parse()
                };
                code.ok()
                    .filter(|&v| v > 0)
                    .and_then(char::from_u32)
                    .map_or_else(|| m[0].to_owned(), |c| c.to_string())
            }
        })
        .into_owned()
}
