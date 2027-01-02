//! Forwarded context blocks. The caller supplies display text and localized notes, not a transcript or a clock.

#![forbid(unsafe_code)]

use std::collections::BTreeMap;

use crate::compat::{CONTEXT_TAGS, message_namespaces};
use crate::deep_links::codec::{Encoding, escape, unescape};
use crate::ids_wire::{MachineID, SessionID};
use crate::projection_input::{Record, web_whitespace};
use crate::turns::leading_context;
use serde::{Deserialize, Serialize};

pub const EACH: usize = 20_000;
pub const TOTAL: usize = 60_000;
pub const MOST: usize = 30;
const METADATA: [&str; 6] = ["role", "author", "chat", "project", "machine", "time"];
const INVALID: &str = "forward: invalid request";

pub fn limit(count: usize) -> Option<usize> {
    (1..=MOST).contains(&count).then(|| EACH.min(TOTAL / count))
}

#[derive(Debug, Default, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct MessageKey(String);

#[derive(Serialize)]
struct ForwardOrigin {
    machine: MachineID,
    session: SessionID,
    #[serde(skip_serializing_if = "Option::is_none")]
    item: Option<MessageKey>,
}

impl ForwardOrigin {
    fn parse(url: &str, msg: &MessageKey) -> Option<Self> {
        let (scheme, path) = url.split_once("://")?;
        if !message_namespaces()
            .iter()
            .any(|name| scheme.eq_ignore_ascii_case(name))
        {
            return None;
        }
        let path = path.split('#').next()?;
        let (path, query) = path.split_once('?').unwrap_or((path, ""));
        let (host, path) = path.split_once('/')?;
        if !host.eq_ignore_ascii_case("session") {
            return None;
        }
        let mut parts = path.split('/').filter(|s| !s.is_empty());
        let machine = MachineID::new(unescape(parts.next()?, false, true)?);
        let session = SessionID::new(unescape(parts.next()?, false, true)?);
        if parts.next().is_some() {
            return None;
        }
        let at = query.split('&').find_map(|s| s.strip_prefix("at=")).unwrap_or("");
        let item = if at.is_empty() {
            msg.0.clone()
        } else {
            unescape(at, false, true)?.into_owned()
        };
        Some(Self {
            machine,
            session,
            item: (!item.is_empty()).then_some(MessageKey(item)),
        })
    }
}

fn url(machine: &MachineID, session: &SessionID, item: &MessageKey) -> Result<String, &'static str> {
    if machine.as_str().is_empty() || session.as_str().is_empty() {
        return Err(INVALID);
    }
    let mut out = String::from("persona://session/");
    escape(&mut out, machine.as_str(), Encoding::ForwardSegment);
    out.push('/');
    escape(&mut out, session.as_str(), Encoding::ForwardSegment);
    if !item.0.is_empty() {
        out.push_str("?at=");
        escape(&mut out, &item.0, Encoding::ForwardItem);
    }
    Ok(out)
}

// Escape only a context token's opening angle, including spaced and historical spellings.
// Do not run the attribute entity decoder on body text (e.g. a code sample containing &amp;).
fn append_body(out: &mut String, text: &str, from: &str, to: &str) {
    // Copy whole runs, including unrelated markup, straight to the destination.
    let mut start = 0;
    // Both delimiters start with a single ASCII byte that never occurs in the rest of the delimiter.
    for (index, _) in text.match_indices(char::from(from.as_bytes()[0])) {
        let Some(part) = text[index..].strip_prefix(from) else {
            continue;
        };
        let token = part.trim_start_matches(web_whitespace);
        let token = token
            .strip_prefix('/')
            .unwrap_or(token)
            .trim_start_matches(web_whitespace);
        let tag = CONTEXT_TAGS.iter().any(|name| {
            token.get(..name.len()).is_some_and(|s| s.eq_ignore_ascii_case(name))
                && !token
                    .as_bytes()
                    .get(name.len())
                    .is_some_and(|b| b.is_ascii_alphanumeric() || *b == b'_')
        });
        if tag {
            out.push_str(&text[start..index]);
            out.push_str(to);
            start = index + from.len();
        }
    }
    out.push_str(&text[start..]);
}

fn read_body(text: &str) -> String {
    let text = text.trim_matches(web_whitespace);
    let mut out = String::with_capacity(text.len());
    append_body(&mut out, text, "&lt;", "<");
    out
}

fn attribute(out: &mut String, name: &str, value: &str) {
    out.push(' ');
    out.push_str(name);
    out.push_str("=\"");
    for c in value.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '"' => out.push_str("&quot;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            _ => out.push(c),
        }
    }
    out.push('"');
}

fn valid_name(key: &str) -> bool {
    !key.is_empty()
        && key
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-'))
}

#[derive(Debug, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct ForwardBlock {
    title: String,
    url: String,
    msg: MessageKey,
    #[serde(default)]
    attributes: BTreeMap<String, String>,
    text: String,
}

impl ForwardBlock {
    fn write(&self, out: &mut String, limit: usize, cut_note: &str) -> Result<(), &'static str> {
        out.push_str("<persona-context kind=\"forward\"");
        attribute(out, "title", &self.title);
        attribute(out, "url", &self.url);
        attribute(out, "msg", &self.msg.0);
        for name in METADATA {
            if let Some(value) = self.attributes.get(name) {
                attribute(out, name, value);
            }
        }
        for (name, value) in &self.attributes {
            if !valid_name(name) || matches!(name.as_str(), "kind" | "title" | "url" | "msg") {
                return Err(INVALID);
            }
            if !METADATA.contains(&name.as_str()) {
                attribute(out, name, value);
            }
        }
        out.push_str(">\n");
        // At most `limit` bytes always fit. Otherwise skip that many scalars
        // and use the remainder to locate the cut in the original UTF-8.
        let end = if self.text.len() <= limit {
            self.text.len()
        } else {
            let mut chars = self.text.chars();
            chars.nth(limit - 1);
            self.text.len() - chars.as_str().len()
        };
        append_body(out, &self.text[..end], "<", "&lt;");
        if end < self.text.len() {
            if cut_note.trim().is_empty() {
                return Err("forward: missing localized cut note");
            }
            out.push_str("\n\n");
            append_body(out, cut_note, "<", "&lt;");
        }
        out.push_str("\n</persona-context>");
        Ok(())
    }
}

fn write(
    blocks: &[Record<ForwardBlock>],
    order: &[MessageKey],
    note: &str,
    cut_note: &str,
) -> Result<String, &'static str> {
    let limit = limit(blocks.len()).ok_or(INVALID)?;
    // Estimate only the retained text and fixed tags. Unselected tails must not
    // drive allocation. Extra markup, attributes and cut notes may still grow it.
    let note = note.trim_matches(web_whitespace);
    let size: usize = blocks.iter().map(|b| b.text.len().min(4 * limit) + 80).sum();
    let mut out = String::with_capacity(size + size / 8 + note.len());
    let mut append = |block: &ForwardBlock| {
        if !out.is_empty() {
            out.push('\n');
        }
        block.write(&mut out, limit, cut_note)
    };
    if order.is_empty() || blocks.len() == 1 {
        for block in blocks {
            append(block)?;
        }
    } else {
        let mut positions = BTreeMap::new();
        for (i, id) in order.iter().enumerate() {
            positions.entry(id).or_insert(i);
        }
        // Stable ties also keep unavailable messages in pick order after the transcript.
        let mut sorted: Vec<_> = blocks
            .iter()
            .map(|b| (positions.get(&b.msg).copied().unwrap_or(usize::MAX), b))
            .collect();
        sorted.sort_by_key(|(position, _)| *position);
        for (_, block) in sorted {
            append(block)?;
        }
    }
    if !note.is_empty() {
        out.push_str("\n\n");
        out.push_str(note);
    }
    Ok(out)
}

pub(crate) fn decode(value: &str) -> String {
    let mut parts = value.split('&');
    let mut out = String::with_capacity(value.len());
    out.push_str(parts.next().unwrap_or_default());
    for part in parts {
        if let Some((entity, rest)) = part.split_once(';') {
            let decoded = match entity {
                "amp" => Some('&'),
                "lt" => Some('<'),
                "gt" => Some('>'),
                "quot" => Some('"'),
                "apos" => Some('\''),
                _ => entity
                    .strip_prefix('#')
                    .and_then(|digits| {
                        if let Some(hex) = digits.strip_prefix(['x', 'X']) {
                            u32::from_str_radix(hex, 16).ok()
                        } else {
                            digits.parse().ok()
                        }
                    })
                    .filter(|&n| n != 0)
                    .and_then(char::from_u32),
            };
            if let Some(c) = decoded {
                out.push(c);
                out.push_str(rest);
                continue;
            }
        }
        out.push('&');
        out.push_str(part);
    }
    out
}

fn attributes(mut text: &str) -> BTreeMap<String, String> {
    let mut fields = BTreeMap::new();
    while let Some((name, tail)) = text.trim_start().split_once('=') {
        // A bare flag or unquoted value must not hide subsequent named fields.
        // Skip the whole quoted value, so a lookalike inside it stays data.
        let name = name.split_whitespace().next_back().unwrap_or_default();
        let tail = tail.trim_start();
        let Some(quote @ ('"' | '\'')) = tail.chars().next() else {
            text = tail;
            continue;
        };
        let Some((value, rest)) = tail[1..].split_once(quote) else {
            break;
        };
        if valid_name(name) {
            fields.insert(name.to_owned(), decode(value));
        }
        text = rest;
    }
    fields
}

#[derive(Serialize)]
struct ReadBlock {
    // Other context kinds are opaque separators. They retain their original tag and index.
    kind: String,
    #[serde(flatten)]
    block: ForwardBlock,
    #[serde(skip_serializing_if = "Option::is_none")]
    origin: Option<ForwardOrigin>,
}

#[derive(Default, Serialize)]
struct ForwardRead {
    blocks: Vec<ReadBlock>,
    groups: Vec<Vec<usize>>,
    rest: String,
}

fn read(mut text: &str) -> ForwardRead {
    let mut result = ForwardRead::default();
    while let Some((header, words, tail)) = leading_context(text) {
        let mut attributes = attributes(header);
        let kind = attributes.remove("kind").unwrap_or_else(|| "context".into());
        let block = ForwardBlock {
            title: attributes.remove("title").unwrap_or_default(),
            url: attributes.remove("url").unwrap_or_default(),
            msg: MessageKey(attributes.remove("msg").unwrap_or_default()),
            attributes,
            text: read_body(words),
        };
        let mut origin = None;
        if kind == "forward" {
            origin = ForwardOrigin::parse(&block.url, &block.msg);
            let previous = result.blocks.last().and_then(|b| b.origin.as_ref());
            let index = result.blocks.len();
            if let Some((a, b)) = previous.zip(origin.as_ref())
                && a.machine == b.machine
                && a.session == b.session
                && let Some(group) = result.groups.last_mut()
            {
                group.push(index);
            } else {
                result.groups.push(vec![index]);
            }
        }
        result.blocks.push(ReadBlock { kind, block, origin });
        text = tail;
    }
    result.rest = read_body(text);
    result
}

#[derive(Deserialize)]
#[serde(tag = "operation", rename_all = "lowercase", deny_unknown_fields)]
enum Request {
    Budget {
        count: usize,
    },
    Url {
        machine: MachineID,
        session: SessionID,
        item: MessageKey,
    },
    Write {
        blocks: Vec<Record<ForwardBlock>>,
        #[serde(default)]
        chat_order: Vec<MessageKey>,
        #[serde(default)]
        note: String,
        #[serde(default)]
        cut_note: String,
    },
    Read {
        message: String,
    },
}

fn json_result(value: &impl Serialize, estimate: usize) -> Result<String, &'static str> {
    // Allow for escaped quotes and newlines. A large input can disappear when
    // trimmed or decoded, so cap the initial allocation, not the output.
    let mut bytes = Vec::with_capacity((estimate + estimate / 16).min(TOTAL * 4));
    serde_json::to_writer(&mut bytes, value).map_err(|_| "forward: invalid result")?;
    String::from_utf8(bytes).map_err(|_| "forward: invalid result")
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Request> = serde_json::from_str(json).map_err(|_| INVALID)?;
    match &*input {
        Request::Budget { count } => serde_json::to_string(&limit(*count).ok_or(INVALID)?),
        Request::Url { machine, session, item } => serde_json::to_string(&url(machine, session, item)?),
        Request::Write {
            blocks,
            chat_order,
            note,
            cut_note,
        } => {
            let message = write(blocks, chat_order, note, cut_note)?;
            return json_result(&message, message.len() + 2 + 32 * blocks.len());
        }
        Request::Read { message } => {
            let result = read(message);
            return json_result(&result, message.len() + 64 + 160 * result.blocks.len());
        }
    }
    .map_err(|_| "forward: invalid result")
}
