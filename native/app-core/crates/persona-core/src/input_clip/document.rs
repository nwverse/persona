//! Flat index over a serde-validated document. Indices survive tail removal, and even a
//! deeply nested input never recursively builds, encodes or drops a tree of JSON values.

use super::{Encoding, text::JsonText};
use serde_json::value::RawValue;
use std::borrow::Cow;
use std::collections::BTreeMap;

pub(super) struct Document<'a> {
    pub nodes: Vec<Node<'a>>,
    pub encoding: Encoding,
    retry_numbers: Vec<(usize, f64)>,
}

pub(super) struct Node<'a> {
    key: Option<JsonText<'a>>,
    // JSON.parse overwrites a repeated property without moving its first position.
    position: usize,
    pub part: Part<'a>,
}

pub(super) enum Part<'a> {
    Array(Vec<usize>),
    Object(Vec<usize>),
    Text(JsonText<'a>),
    Atom(Cow<'a, str>),
    Detached,
}

impl Part<'_> {
    pub fn children_mut(&mut self) -> Option<&mut Vec<usize>> {
        match self {
            Self::Array(children) | Self::Object(children) => Some(children),
            _ => None,
        }
    }
}

impl Node<'_> {
    fn name(&self) -> &str {
        &self.key.as_ref().expect("object member").decoded
    }

    // Price the member prefix here and all its sibling commas in the parent.
    pub fn local_size(&self) -> usize {
        let prefix = self.key.as_ref().map_or(0, |key| key.quoted.len() + 1);
        prefix
            + match &self.part {
                Part::Array(ids) | Part::Object(ids) => 2 + ids.len().saturating_sub(1),
                Part::Atom(atom) => atom.len(),
                Part::Detached => 0,
                Part::Text(s) => s.quoted.len(),
            }
    }
}

// Both readers use binary64 and the same fixed-point range. JSON.stringify normalizes
// negative zero and non-finite numbers. Go instead retries the whole object with UseNumber.
fn number(n: f64, encoding: Encoding) -> String {
    if !n.is_finite() {
        return "null".to_owned();
    }
    if n == 0.0 {
        return if encoding == Encoding::Go && n.is_sign_negative() {
            "-0"
        } else {
            "0"
        }
        .to_owned();
    }
    let shortest = serde_json::Number::from_f64(n).expect("finite").to_string();
    let Some((mantissa, exponent)) = shortest.split_once('e') else {
        return shortest.strip_suffix(".0").unwrap_or(&shortest).to_owned();
    };
    let power: i32 = exponent.parse().expect("decimal exponent");
    if !(-6..21).contains(&power) {
        return format!("{mantissa}e{power:+}");
    }
    let sign = if n.is_sign_negative() { "-" } else { "" };
    let mut digits = mantissa.trim_start_matches('-').replace('.', "");
    if power < 0 {
        return format!("{sign}0.{}{digits}", "0".repeat((-power - 1) as usize));
    }
    let point = power as usize + 1;
    if point < digits.len() {
        digits.insert(point, '.');
    } else {
        digits.push_str(&"0".repeat(point - digits.len()));
    }
    format!("{sign}{digits}")
}

// Export uses the SDK's original object order and number spellings, not the transport
// clipping budget. Pick the first nonblank string by priority, not by insertion order.
#[cfg(feature = "chat-replay")]
pub(crate) fn sdk_arguments(raw: &RawValue, fields: &[&str]) -> Option<(String, Option<String>)> {
    use crate::projection_input::web_whitespace;
    let doc = Document::read(raw, Encoding::Sdk)?;
    let subject = match &doc.nodes[0].part {
        Part::Object(ids) => fields.iter().find_map(|field| {
            let i = ids.binary_search_by(|&i| doc.nodes[i].name().cmp(field)).ok()?;
            match &doc.nodes[ids[i]].part {
                Part::Text(s) if !s.decoded.trim_matches(web_whitespace).is_empty() => Some(s.decoded.to_string()),
                _ => None,
            }
        }),
        Part::Array(_) | Part::Text(_) => None,
        // Object.keys on a number or boolean has no enumerable properties.
        Part::Atom(_) => return Some((String::new(), None)),
        Part::Detached => return None,
    };
    let size = doc.encoded_size();
    Some((doc.render(size), subject))
}

impl<'a> Document<'a> {
    pub fn read(raw: &'a RawValue, encoding: Encoding) -> Option<Self> {
        let mut doc = Self {
            nodes: Vec::new(),
            encoding,
            retry_numbers: Vec::new(),
        };
        let mut parents: Vec<usize> = Vec::new();
        let mut key = None;
        let mut numbers = Vec::new();
        let mut text = raw.get();
        // RawValue already checked the grammar, including delimiters, container pairs and
        // trailing input. Use serde for individual token boundaries too, never split on quotes.
        while !text.is_empty() {
            let first = text.as_bytes()[0];
            let id = doc.nodes.len();
            let part = match first {
                b'[' | b'{' => {
                    text = &text[1..];
                    if first == b'[' {
                        Part::Array(Vec::new())
                    } else {
                        Part::Object(Vec::new())
                    }
                }
                b'}' | b']' => {
                    let parent = parents.pop()?;
                    if first == b'}' {
                        doc.order_keys(parent);
                    }
                    text = &text[1..];
                    continue;
                }
                b',' | b':' | b' ' | b'\t' | b'\n' | b'\r' => {
                    text = &text[1..];
                    continue;
                }
                _ => {
                    let mut tokens = serde_json::Deserializer::from_str(text).into_iter::<&RawValue>();
                    let token = tokens.next()?.ok()?.get();
                    text = &text[tokens.byte_offset()..];
                    if first == b'"' {
                        let s = encoding.read_text(token)?;
                        if text.trim_start().starts_with(':') {
                            key = Some(s);
                            continue;
                        }
                        Part::Text(s)
                    } else {
                        // Validated integers of at most 15 digits are exact in binary64,
                        // with the same spelling in fixed-point form. Keep -0 for the
                        // normalization pass: SDK rewrites it, Go can retry verbatim.
                        if matches!(first, b'-' | b'0'..=b'9')
                            && (token.len() > 15 || token == "-0" || !token[1..].bytes().all(|b| b.is_ascii_digit()))
                        {
                            numbers.push((id, token.parse::<f64>().ok()?));
                        }
                        Part::Atom(Cow::Borrowed(token))
                    }
                }
            };
            if let Some(&parent) = parents.last() {
                doc.nodes[parent].part.children_mut()?.push(id);
            }
            if matches!(part, Part::Array(_) | Part::Object(_)) {
                parents.push(id);
            }
            doc.nodes.push(Node {
                key: key.take(),
                position: id,
                part,
            });
        }
        let use_number = encoding == Encoding::Go && numbers.iter().any(|(_, n)| !n.is_finite());
        numbers.retain(|&(id, _)| !matches!(doc.nodes[id].part, Part::Detached));
        if !use_number {
            doc.normalize_numbers(numbers);
        } else if numbers.iter().all(|(_, n)| n.is_finite()) {
            // Go's first decode saw an overflow later overwritten by a duplicate key.
            // Only a third (structural) pass decodes the surviving candidate again.
            doc.retry_numbers = numbers;
        }
        Some(doc)
    }

    fn normalize_numbers(&mut self, numbers: Vec<(usize, f64)>) {
        for (id, n) in numbers {
            self.nodes[id].part = Part::Atom(number(n, self.encoding).into());
        }
    }

    pub fn structural_size(&mut self, size: usize) -> usize {
        if self.retry_numbers.is_empty() {
            return size;
        }
        let numbers = std::mem::take(&mut self.retry_numbers);
        self.normalize_numbers(numbers);
        self.encoded_size()
    }

    fn order_keys(&mut self, id: usize) {
        let Part::Object(fields) = &self.nodes[id].part else {
            unreachable!()
        };
        // Strict UTF-8 order proves both uniqueness and the order needed for pruning.
        // Equal decoded strings (including replacement characters) need the full check.
        if fields
            .windows(2)
            .all(|pair| self.nodes[pair[0]].name() < self.nodes[pair[1]].name())
        {
            return;
        }
        let mut children = std::mem::take(self.nodes[id].part.children_mut().expect("object"));
        // Keep the last value in the first property slot. Compare canonical quoted keys
        // here: two distinct JS strings can encode to the same replacement UTF-8 bytes.
        let mut seen = BTreeMap::new();
        let mut slots = Vec::with_capacity(children.len());
        let mut discarded = Vec::new();
        for child in children.drain(..) {
            let key = &self.nodes[child].key.as_ref().expect("object member").quoted;
            let index = *seen.entry(key).or_insert(slots.len());
            if index == slots.len() {
                slots.push((child, child));
            } else {
                discarded.push(std::mem::replace(&mut slots[index].1, child));
            }
        }
        for (first, last) in slots {
            self.nodes[last].position = first;
            children.push(last);
        }
        while let Some(i) = discarded.pop() {
            if let Some(kids) = self.nodes[i].part.children_mut() {
                discarded.append(kids);
            }
            self.nodes[i].key = None;
            self.nodes[i].part = Part::Detached;
        }
        children.sort_by(|&a, &b| self.nodes[a].name().cmp(self.nodes[b].name()));
        self.nodes[id].part = Part::Object(children);
    }

    pub fn encoded_size(&self) -> usize {
        self.nodes.iter().map(Node::local_size).sum()
    }

    pub fn free_key(&self, base: &str) -> String {
        let Part::Object(fields) = &self.nodes[0].part else {
            unreachable!()
        };
        let mut name = base.to_owned();
        let mut suffix = 2;
        while fields.binary_search_by(|&i| self.nodes[i].name().cmp(&name)).is_ok() {
            name = format!("{base}_{suffix}");
            suffix += 1;
        }
        name
    }

    pub fn add_marker(&mut self, name: String, value: String) {
        let id = self.nodes.len();
        self.nodes.push(Node {
            key: Some(self.encoding.text(name)),
            position: id,
            part: Part::Atom(value.into()),
        });
        self.nodes[0].part.children_mut().expect("root object").push(id);
    }

    pub fn render(mut self, size: usize) -> String {
        // Indices are visited exactly once. Move child lists out of consumed nodes so
        // sorting for output needs neither a clone nor a mutation of the pruning order.
        enum Emit {
            Value(usize),
            Token(char),
        }
        let mut out = String::with_capacity(size.min(super::MAX_INPUT));
        let mut todo = vec![Emit::Value(0)];
        while let Some(next) = todo.pop() {
            let id = match next {
                Emit::Token(c) => {
                    out.push(c);
                    continue;
                }
                Emit::Value(id) => id,
            };
            let node = &mut self.nodes[id];
            if let Some(key) = &node.key {
                out.push_str(&key.quoted);
                out.push(':');
            }
            let (open, close, children) = match &mut node.part {
                Part::Array(ids) => ('[', ']', std::mem::take(ids)),
                Part::Object(ids) => {
                    let mut ids = std::mem::take(ids);
                    match self.encoding {
                        // JS enumerates canonical array-index keys numerically before ordinary
                        // properties. This must not affect the UTF-8 order used for removals.
                        Encoding::Sdk => ids.sort_unstable_by_key(|&i| {
                            let name = self.nodes[i].name();
                            let index = name
                                .parse::<u32>()
                                .ok()
                                .filter(|n| *n != u32::MAX && n.to_string() == name);
                            (index.unwrap_or(u32::MAX), self.nodes[i].position)
                        }),
                        Encoding::Go if id == 0 => ids.sort_by_key(|&i| self.nodes[i].name()),
                        Encoding::Go => (),
                    }
                    ('{', '}', ids)
                }
                Part::Atom(atom) => {
                    out.push_str(atom);
                    continue;
                }
                Part::Text(text) => {
                    out.push_str(&text.quoted);
                    continue;
                }
                Part::Detached => unreachable!("only attached values are rendered"),
            };
            out.push(open);
            todo.push(Emit::Token(close));
            for (i, child) in children.into_iter().enumerate().rev() {
                todo.push(Emit::Value(child));
                if i > 0 {
                    todo.push(Emit::Token(','));
                }
            }
        }
        out
    }
}
