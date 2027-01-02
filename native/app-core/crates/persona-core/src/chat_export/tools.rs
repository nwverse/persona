//! Work stays in the agent's part. Attach results and pictures by tool_use_id,
//! not adjacency, and remember precisely which item IDs were already written.

use std::borrow::Cow;
use std::collections::{HashMap, HashSet};
use std::fmt::Write;

use super::{INVALID, ItemId, Kind, Message, Record, Words, one_line, trim};
use crate::input_clip::sdk_arguments;
use serde::Deserialize;

const SUMMARY_FIELDS: &[&str] = &[
    "command",
    "pattern",
    "file_path",
    "path",
    "url",
    "query",
    "description",
    "prompt",
];
const LIMIT: usize = 4000;

#[derive(Deserialize, PartialEq, Eq, Hash)]
pub(super) struct CallId(pub String);

fn summary(text: &str, limit: usize) -> Cow<'_, str> {
    let mut line = one_line(text);
    if let Some((i, _)) = line.char_indices().nth(limit - 1)
        && line[i..].chars().nth(1).is_some()
    {
        let mut prefix = line[..i].to_owned();
        prefix.push('…');
        line = Cow::Owned(prefix);
    }
    if !line.contains(['&', '<', '>']) {
        return line;
    }
    Cow::Owned(line.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;"))
}

// JSON.stringify(value, null, 2) after the SDK has resolved duplicate keys, numeric
// property order and number spelling. Retain only the first 4000 code points: a
// deeply nested tool input must not allocate its quadratic pretty-printed form.
#[derive(Default)]
struct Prefix {
    body: String,
    count: usize,
}

impl Prefix {
    fn push(&mut self, c: char) {
        if self.count < LIMIT {
            self.body.push(c);
        }
        self.count += 1;
    }

    fn newline(&mut self, depth: usize) {
        self.push('\n');
        let spaces = depth * 2;
        self.body
            .extend(std::iter::repeat_n(' ', spaces.min(LIMIT.saturating_sub(self.count))));
        self.count += spaces;
    }

    fn pretty(compact: &str) -> Self {
        let mut out = Self {
            body: String::with_capacity(compact.len().saturating_mul(2).min(LIMIT)),
            count: 0,
        };
        let mut depth = 0;
        let mut quoted = false;
        let mut chars = compact.chars().peekable();
        while let Some(c) = chars.next() {
            match c {
                '"' => {
                    quoted = !quoted;
                    out.push(c);
                }
                '\\' if quoted => {
                    out.push(c);
                    out.push(chars.next().expect("validated escape"));
                }
                _ if quoted => out.push(c),
                '{' | '[' => {
                    out.push(c);
                    if let Some(']' | '}') = chars.peek() {
                        out.push(chars.next().unwrap());
                    } else {
                        depth += 1;
                        out.newline(depth);
                    }
                }
                '}' | ']' => {
                    depth -= 1;
                    out.newline(depth);
                    out.push(c);
                }
                ',' => {
                    out.push(c);
                    out.newline(depth);
                }
                ':' => {
                    out.push(c);
                    out.push(' ');
                }
                _ => out.push(c),
            }
        }
        out
    }

    fn fence(&self, out: &mut String, lang: &str, words: &Words) {
        fence(out, &self.body, self.count.saturating_sub(LIMIT), lang, words, false);
    }
}

// A tool result needs no pretty printing. Borrow its visible prefix, including
// any line breaks, and count only the remaining scalars for the cut notice.
fn result_fence(out: &mut String, result: &Message<'_>, words: &Words) {
    let raw = result.text();
    let (body, omitted) = if raw.len() > LIMIT
        && let Some((end, _)) = raw.char_indices().nth(LIMIT)
    {
        (&raw[..end], raw[end..].chars().count())
    } else {
        (raw, 0)
    };
    if !trim(body).is_empty() || omitted != 0 || result.server_cut() {
        fence(out, body, omitted, "", words, result.server_cut());
    }
}

fn fence(out: &mut String, body: &str, omitted: usize, lang: &str, words: &Words, server_cut: bool) {
    let mut longest = 0;
    let mut run = 0;
    for byte in body.bytes() {
        run = if byte == b'`' { run + 1 } else { 0 };
        longest = longest.max(run);
    }
    let width = 3.max(longest + 1);
    out.extend(std::iter::repeat_n('`', width));
    write!(out, "{lang}\n{}\n", body.trim_end_matches('\n')).unwrap();
    out.extend(std::iter::repeat_n('`', width));
    if server_cut {
        write!(out, "\n\n_{}_", words.cut_unknown).unwrap();
    } else if omitted != 0 {
        let left = omitted.to_string();
        write!(out, "\n\n_{}_", words.cut.replacen("{n}", &left, 1)).unwrap();
    }
    out.push_str("\n\n");
}

#[derive(Default)]
pub(super) struct Tools<'a> {
    results: HashMap<&'a CallId, &'a Message<'a>>,
    images: HashMap<&'a CallId, Vec<&'a ItemId>>,
    written: HashSet<&'a ItemId>,
}

impl<'a> Tools<'a> {
    pub(super) fn new(items: &'a [Record<Message<'a>>], work: bool) -> Result<Self, &'static str> {
        let mut index = Self::default();
        let mut seen = HashSet::with_capacity(items.len());
        for item in items {
            if item.id.0.trim().is_empty() || !seen.insert(&item.id) {
                return Err(INVALID);
            }
            if !work {
                continue;
            }
            let Some(call) = item.call() else {
                continue;
            };
            match item.kind {
                Kind::ToolResult => {
                    index.results.insert(call, item);
                }
                Kind::Image => index.images.entry(call).or_default().push(&item.id),
                _ => (),
            }
        }
        Ok(index)
    }

    // The caller consumes each block before requesting the next. Keep its capacity
    // for the duration of one export; never reuse the buffer across documents.
    pub(super) fn block(&mut self, item: &'a Message<'a>, w: &Words, out: &mut String) -> Result<(), &'static str> {
        out.clear();
        let result = match item.kind {
            Kind::Thinking => {
                let body = item.prose(w);
                if !body.is_empty() {
                    write!(
                        out,
                        "<details>\n<summary>{}</summary>\n\n{body}\n\n</details>",
                        summary(&w.thinking, 80)
                    )
                    .unwrap();
                }
                return Ok(());
            }
            Kind::ToolUse => {
                let name = item.tool_name.as_deref().filter(|n| !n.is_empty()).unwrap_or("tool");
                write!(out, "<details>\n<summary>{}", summary(name, 40)).unwrap();
                let mut args = None;
                if let Some(input) = item.tool_input {
                    let (json, field) = sdk_arguments(input, SUMMARY_FIELDS).ok_or(INVALID)?;
                    if let Some(field) = field {
                        write!(out, ": {}", summary(&field, 80)).unwrap();
                    }
                    // Empty containers and the empty JSON string have no indexed
                    // keys; the SDK also supplies no input for numbers or booleans.
                    if !matches!(json.as_str(), "" | "[]" | "{}" | "\"\"") {
                        args = Some(json);
                    }
                }
                out.push_str("</summary>\n\n");
                if let Some(json) = args {
                    writeln!(out, "**{}**\n", w.input).unwrap();
                    Prefix::pretty(&json).fence(out, "json", w);
                }
                let result = item.call().and_then(|id| self.results.get(id).copied());
                if let Some(r) = result {
                    self.written.insert(&r.id);
                }
                result
            }
            Kind::ToolResult | Kind::Image if !self.written.contains(&item.id) => {
                let result = (item.kind == Kind::ToolResult).then_some(item);
                let title = if result.is_some_and(|r| r.is_error) {
                    &w.error
                } else {
                    &w.result
                };
                writeln!(out, "<details>\n<summary>{}</summary>\n", summary(title, 80)).unwrap();
                result
            }
            _ => return Ok(()),
        };
        let images = item
            .call()
            .and_then(|id| self.images.get(id))
            .map(Vec::as_slice)
            .unwrap_or_default();
        if result.is_some() || !images.is_empty() {
            let label = if result.is_some_and(|r| r.is_error) {
                &w.error
            } else {
                &w.result
            };
            writeln!(out, "**{label}**\n").unwrap();
            if let Some(r) = result {
                result_fence(out, r, w);
            }
            // Do not expand an untrusted label once per picture without a bound.
            if images.len().saturating_mul(w.image.len() + 6) > super::MAX_BYTES {
                return Err(INVALID);
            }
            for image in images {
                self.written.insert(image);
                writeln!(out, "_[{}]_\n", w.image).unwrap();
            }
        }
        out.push_str("</details>");
        Ok(())
    }
}
