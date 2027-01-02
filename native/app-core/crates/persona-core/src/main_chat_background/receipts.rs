//! A tool can prove an internal outcome only with its own receipt, not an arbitrary JSON fragment.

use std::borrow::Cow;
use std::collections::HashSet;

use crate::projection_input::Text;

use serde::de::{Deserializer, MapAccess, Visitor};
use serde_json::value::RawValue;

// StripToolResultTimestampHeaders matches a spelling, not a date: lowercase t/z are not wrappers.
fn body(raw: &str) -> &str {
    if !raw.starts_with("Created At: ") {
        return raw;
    }
    let header = pattern!(concat!(
        r"^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\n",
        r"Completed At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+"
    ));
    let Some(pair) = header.find(raw) else { return raw };
    let rest = &raw[pair.end()..];
    rest.strip_prefix("Output:\n")
        .or_else(|| rest.strip_prefix("Output:\r\n"))
        .unwrap_or(rest)
}

// Keep the original tokens: a nested object must never decode as a boolean through serde_json's
// private RawValue marker. Opaque metadata (even numbers outside f64) needs no conversion.
fn fields<'a>(text: &'a str, read: impl FnMut(Cow<'a, str>, &'a str) -> Option<()>) -> bool {
    struct Read<F>(F);
    impl<'de, F: FnMut(Cow<'de, str>, &'de str) -> Option<()>> Visitor<'de> for Read<F> {
        type Value = bool;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("a receipt object")
        }

        fn visit_map<A: MapAccess<'de>>(mut self, mut map: A) -> Result<bool, A::Error> {
            while let Some((Text(key), value)) = map.next_entry::<Text<'de>, &RawValue>()? {
                if (self.0)(key, value.get()).is_none() {
                    return Ok(false);
                }
            }
            Ok(true)
        }
    }
    let mut decoder = serde_json::Deserializer::from_str(text);
    decoder.deserialize_map(Read(read)).unwrap_or(false) && decoder.end().is_ok()
}

#[derive(Clone, Copy)]
enum Tool {
    Climb,
    Review,
    Plan,
}

// An accepted review tolerates extra metadata, but a custody climb allows only one optional message.
fn internal(text: &str, tool: Tool) -> bool {
    let mut seen = HashSet::new();
    let valid = fields(text, |key, value| {
        match (tool, key.as_ref()) {
            (_, "background") if value == "true" => (),
            (_, "background") => return None,
            (Tool::Climb, "message") if value.starts_with('"') => (),
            (Tool::Climb, _) => return None,
            (Tool::Review, "error") if !serde_json::from_str::<Text>(value).ok()?.0.trim().is_empty() => return None,
            _ => (),
        }
        seen.insert(key).then_some(())
    });
    valid && seen.contains("background")
}

pub(super) fn internal_climb(raw: &str) -> bool {
    let raw = body(raw);
    if raw.trim_start().starts_with('{') {
        return internal(raw.trim(), Tool::Climb);
    }
    // Historical text has to match the entire line, including punctuation and whitespace.
    pattern!(r"^The card went one level up its custody chain, to [^\s.]+\.$").is_match(raw)
        || pattern!(concat!(
            r"^[1-9]\d* card\(s\) of task [^\s,]+ went one level up, to [^\s,]+, with your reason; ",
            r"the owner is not asked\. Tell the main conversation how it ends with conversation_send when that matters\.$"
        )).is_match(raw)
}

// In contrast, the positive owner signals use Go struct decoding: folded field names,
// last non-null value in wire order, and no partial result on a known field type error.
fn owner_fields(text: &str, tool: Tool) -> bool {
    let (mut needs, mut owner, mut state) = (false, false, false);
    let valid = fields(text, |mut key, value| {
        if value == "null" {
            return Some(());
        }
        if !key.is_ascii() {
            key = Cow::Owned(key.replace('ſ', "s").replace('K', "k"));
        }
        if key.bytes().any(|b| b.is_ascii_uppercase()) {
            key.to_mut().make_ascii_lowercase();
        }
        match (tool, key.as_ref()) {
            (Tool::Plan, "needs_start") | (Tool::Review, "needs_user") => needs = serde_json::from_str(value).ok()?,
            (Tool::Plan, "state") => state = serde_json::from_str::<Text>(value).ok()?.0 == "open",
            (Tool::Review, "owner_action") => owner = serde_json::from_str(value).ok()?,
            (Tool::Review, "verdict") => state = serde_json::from_str::<Text>(value).ok()?.0 == "needs_user",
            _ => (),
        }
        Some(())
    });
    valid && (needs || owner || state)
}

pub(super) fn needs_start(raw: &str) -> bool {
    let text = body(raw).trim();
    text.starts_with("Plan ") && text.contains(" needs the user's Start")
        || text.starts_with('{') && owner_fields(text, Tool::Plan)
}

pub(super) fn visible_review(verdict: &str, raw: &str) -> bool {
    let text = body(raw).trim();
    verdict == "needs_user"
        || text.contains("The owner was asked whether to postpone it")
        || text.contains("waits for the user")
        || text.contains("started on the next model candidate")
        || text.starts_with('{') && owner_fields(text, Tool::Review)
        || verdict == "accepted" && !internal(text, Tool::Review)
}
