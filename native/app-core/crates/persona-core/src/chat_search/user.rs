//! The bubble's words, its separate disclosures, and what the hub can index as the owner's words.

use std::borrow::Cow;

use regex_lite::Captures;
use serde_json::Value;

use super::{Group, Message, Projection, lines};
use crate::{
    cache_window::automatic_prompt,
    compat::{CONTEXT_TAGS, message_namespaces},
    turns,
};

pub(super) fn project(item: &Message, raw: &str, out: &mut Projection) {
    // Reuse the core's exact old-hub templates. Without a display line, never use model prose
    // as a fallback. A protected paste or client-authored input is not an injection.
    if item.client_msg_id.as_deref().unwrap_or_default().is_empty()
        && item.from.as_deref().unwrap_or_default().is_empty()
        && automatic_prompt(raw)
        && !turns::protects_user(raw)
    {
        return;
    }
    let text = pattern!(r"(?s)<persona-view-errors\b[^>]*>.*?</persona-view-errors>\s*").replace_all(raw, "");
    let mut parts = Parts::default();
    let text = parts.contexts(&text);
    let files = pattern!(&format!(
        r"<(?:{0})-file\b([^>]*?)/?>(?:\s*</(?:{0})-file>)?",
        message_namespaces().join("|")
    ));
    let text = files.replace_all(&text, |m: &Captures<'_>| {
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
    });
    let text = pattern!(r"(?s)<pasted_content\b[^>]*>(.*?)</pasted_content>").replace_all(&text, "$1");
    let text = pattern!(r"(?s)<attached_images>.*?</attached_images>").replace_all(&text, "");
    let text = pattern!(r"\[Image #\d+\]\s?").replace_all(&text, "");
    let text = without_anchors(&text);
    let text = pattern!(r"<persona-side-conversation\s*/>[^\S\n]*\n?").replace_all(&text, "");
    let words = text.trim();
    let mut visible = words;
    let mut index = words;
    // The index strips the wire shape. The clients also check the payload before hiding a
    // last line: a user-typed example with a different JSON shape stays visible as prose.
    if let Some(tag) =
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
        out.add(Group::Quoted, &quote);
    }
    for name in parts.files {
        out.add(Group::Text, &name);
    }
    if item.from.as_deref().unwrap_or_default().is_empty() && item.source.is_none() && !parts.delivered {
        out.keep(index.to_owned());
    }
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
    pattern!(r"(?m)(?:^|\r?\n\r?\n)<!-- persona-inline-v1 \[[^\r\n]*").replace_all(text, "")
}

fn unescape_tags(text: &str) -> Cow<'_, str> {
    // Restore escaped literal tags only after extracting real wrappers.
    pattern!(&format!(
        r"(?i)&lt;(\s*/?\s*(?:{}|attached_images)\b)",
        CONTEXT_TAGS.join("|")
    ))
    .replace_all(text, "<$1")
}

#[derive(Default)]
struct Parts {
    quoted: Vec<String>,
    files: Vec<String>,
    delivered: bool,
}

impl Parts {
    fn contexts<'a>(&mut self, text: &'a str) -> Cow<'a, str> {
        let open = pattern!(&format!(
            r#"<(?:{})(\s(?:[^<>"']|"[^"]*"|'[^']*')*)?>"#,
            CONTEXT_TAGS.join("|")
        ));
        let mut outside = String::new();
        let mut from = 0;
        let mut source_seen = false;
        for m in open.captures_iter(text) {
            let tag = m.get(0).unwrap();
            if tag.start() < from || tag.as_str().ends_with("/>") {
                continue;
            }
            let rest = &text[tag.end()..];
            let Some((close, end)) = turns::find_balanced_context_end(rest) else {
                break;
            };
            outside.push_str(&text[from..tag.start()]);
            let attrs = Attributes::parse(m.get(1).map_or("", |a| a.as_str()));
            let body = rest[..close].trim();
            if attrs.kind == "message-source" {
                // Only the first leading source counts. An owner mark protects pasted envelopes.
                if !source_seen && outside.trim().is_empty() {
                    source_seen = true;
                    self.delivered = serde_json::from_str::<Value>(body).is_ok_and(|meta| {
                        meta["author"] != "user" && meta["kind"].as_str().is_some_and(|k| !k.is_empty())
                    });
                }
            } else if !attrs.hidden() {
                if !source_seen && outside.trim().is_empty() && attrs.is_relay(body) {
                    self.delivered = true;
                }
                let body = unescape_tags(body);
                self.quoted.push(lines(&[&attrs.title, &without_anchors(&body)]));
            }
            from = text.len() - rest[end..].trim_start_matches(|c: char| c.is_ascii_whitespace()).len();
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

    /// A matching title alone is not provenance. Check the complete persisted envelope and
    /// require the destination of the reply to match the sender (prompts.ParseRelaySource).
    fn is_relay(&self, body: &str) -> bool {
        // i18n-ignore: protocol text from server/internal/prompts/assistant/relay.md.
        if self.kind != "context" || !self.title.starts_with("来自对话「") || !self.title.ends_with('」') {
            return false;
        }
        // i18n-ignore: match both versions of the relay template, never ordinary quoted prose.
        let relay = pattern!(&format!(
            concat!(
                r"^这条消息不是用户本人发的，是 (?:{}) 的另一段对话（([^\s（）]+)）用 [a-z][a-z0-9_]* 发来的，第 [0-9]+ 跳（最多 [0-9]+ 跳）。\n",
                r"按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 ([^\s；]+)；只是确认收到就不要回，免得两段对话来回发。$"
            ),
            crate::compat::relay_products().join("|")
        ));
        relay.captures(body).is_some_and(|m| m[1] == m[2])
    }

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
