//! Bound tool argument objects as encoded by the hub or the runtime SDK. The JSON document is
//! a string at the projection boundary: re-encoding it in the adapter would lose the original size.

#![forbid(unsafe_code)]

mod document;
#[cfg(test)]
mod tests;
mod text;

use crate::projection_input::{Record, word};
#[cfg(feature = "chat-replay")]
pub(crate) use document::sdk_arguments;
use document::{Document, Part};
use serde::Deserialize;
use serde_json::value::RawValue;
use std::cmp::Reverse;
use std::collections::BinaryHeap;

pub const MAX_INPUT: usize = 24 * 1024;
const HALF: usize = MAX_INPUT / 2;
const MIN_SHARE: usize = 256;
const NOTE_ROOM: usize = 48;
const MARKER: &str = "zz_persona_clipped";
const INVALID: &str = "input_clip: invalid request";

#[derive(Clone, Copy, Deserialize, Debug, PartialEq, Eq)]
#[serde(rename_all = "lowercase")]
pub enum Encoding {
    Go,
    Sdk,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input {
    #[serde(deserialize_with = "word")]
    encoding: Encoding,
    json: String,
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| INVALID)?;
    clip(&input.json, input.encoding)
}

/// `json` is the original tool JSON (SDK: the result of JSON.stringify). As with both readers,
/// non-objects are not tool argument records and pass through, as do inputs already within budget.
pub fn clip(json: &str, encoding: Encoding) -> Result<String, &'static str> {
    let raw: &RawValue = serde_json::from_str(json).map_err(|_| INVALID)?;
    if !raw.get().starts_with('{') || encoding == Encoding::Go && json.len() <= MAX_INPUT {
        return Ok(json.to_owned());
    }
    let mut doc = Document::read(raw, encoding).ok_or(INVALID)?;
    // The hub budgets the supplied wire bytes; the SDK starts from the parsed object.
    let encoded = doc.encoded_size();
    let original = match encoding {
        Encoding::Go => json.len(),
        Encoding::Sdk => encoded,
    };
    let mut size = encoded;
    if original > MAX_INPUT {
        size = doc.shorten_strings(size);
        if size > MAX_INPUT {
            size = doc.structural_size(size);
            size = doc.prune(size, original, MAX_INPUT);
        }
    }
    let out = doc.render(size);
    if out.len() > MAX_INPUT {
        return Err("input_clip: output exceeds budget");
    }
    Ok(out)
}

/// Decode a validated string token as encoding/json does, including unpaired UTF-16 escapes.
#[cfg(feature = "halfclose-handoff-plan")]
pub(crate) fn go_string(raw: &RawValue) -> Option<String> {
    let token = raw.get();
    if !token.starts_with('"') {
        return None;
    }
    Some(Encoding::Go.read_text(token)?.decoded.into_owned())
}

fn note(bytes: usize) -> String {
    format!("\n…（已截断，共 {bytes} 字节）") // i18n-ignore: persisted transcript cut marker
}

fn cut(text: &str, n: usize) -> String {
    let end = text.floor_char_boundary(n);
    format!("{}{}", &text[..end], note(text.len()))
}

#[derive(Default)]
struct Omissions {
    items: usize,
    fields: usize,
}

impl Omissions {
    fn marker(&self, original: usize) -> String {
        let message = format!(
            "Omitted {} array items and {} object fields.{}",
            self.items,
            self.fields,
            note(original)
        );
        serde_json::json!({ "note": message }).to_string()
    }
}

// Heap priority is current width, not encoded size. All arrays precede any object;
// ties use preorder after sorting object keys by their decoded UTF-8 bytes.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
enum Container {
    Object,
    Array,
}

impl Document<'_> {
    fn shorten_strings(&mut self, mut first: usize) -> usize {
        let mut kept = 0;
        let mut long = Vec::new();
        for (id, node) in self.nodes.iter_mut().enumerate() {
            let Part::Text(text) = &node.part else { continue };
            if text.decoded.len() <= MIN_SHARE {
                continue;
            }
            kept += text.decoded.len().min(HALF);
            let mut size = text.quoted.len();
            if text.decoded.len() > HALF {
                let clipped = self.encoding.quote(&cut(&text.decoded, HALF));
                first = first - size + clipped.len();
                size = clipped.len();
                // Retain the original for the second pass; never cut a note made by the first.
                long.push((id, size, Some(clipped)));
            } else {
                long.push((id, size, None));
            }
        }
        if first <= MAX_INPUT || long.is_empty() {
            for (id, _, clipped) in long {
                if let Some(quoted) = clipped {
                    self.nodes[id].part = Part::Atom(quoted.into());
                }
            }
            return first;
        }
        // Empty each long string in the first pass (leaving both quotes) to price all other data.
        // A negative allowance clamps to the same floor without unsigned subtraction or overflow.
        let strings: usize = long.iter().map(|(_, len, _)| len - 2).sum();
        let rest = first - strings;
        let share =
            (MAX_INPUT.saturating_sub(rest) as u128 * kept as u128 / strings as u128 / long.len() as u128) as usize;
        let share = share.saturating_sub(NOTE_ROOM).clamp(MIN_SHARE, HALF);
        let mut size = rest;
        for (id, _, _) in long {
            let part = &mut self.nodes[id].part;
            let Part::Text(original) = part else { unreachable!() };
            let mut cost = original.quoted.len();
            if original.decoded.len() > share {
                let clipped = self.encoding.quote(&cut(&original.decoded, share));
                if original.decoded.len() > share + NOTE_ROOM || clipped.len() < cost {
                    cost = clipped.len();
                    *part = Part::Atom(clipped.into());
                }
            }
            size += cost - 2;
        }
        size
    }

    fn prune(&mut self, mut size: usize, original: usize, budget: usize) -> usize {
        let mut heap = BinaryHeap::new();
        let mut visit = vec![0];
        let mut order = 0;
        while let Some(id) = visit.pop() {
            let (kind, children) = match &self.nodes[id].part {
                Part::Object(children) => (Container::Object, children),
                Part::Array(children) => (Container::Array, children),
                _ => continue,
            };
            if !children.is_empty() {
                heap.push((kind, children.len(), Reverse(order), id));
                order += 1;
                visit.extend(children.iter().rev());
            }
        }
        // The marker is a fixed root member, outside both the priority and removal order.
        let key = self.free_key(MARKER);
        let mut omitted = Omissions::default();
        size += self.encoding.quote(&key).len() + 1 + omitted.marker(original).len() + 1;
        while size > budget {
            let Some((kind, width, rank, id)) = heap.pop() else {
                break;
            };
            let Some(children) = self.nodes[id].part.children_mut() else {
                continue; // An earlier removal already detached this entire subtree.
            };
            let child = children.pop().expect("nonempty heap entry");
            size -= usize::from(id == 0 || width > 1);
            size -= self.detach(child, &mut visit);
            let count = match kind {
                Container::Array => &mut omitted.items,
                Container::Object => &mut omitted.fields,
            };
            let old_digits = (*count).max(1).ilog10();
            *count += 1;
            size += (count.ilog10() - old_digits) as usize;
            if width > 1 {
                heap.push((kind, width - 1, rank, id));
            }
        }
        self.add_marker(key, omitted.marker(original));
        size
    }

    // Sum the live subtree only when detaching it. No ancestor updates, no visits to
    // previously detached children, and no recursive drops on deeply nested inputs.
    fn detach(&mut self, child: usize, stack: &mut Vec<usize>) -> usize {
        let mut saved = 0;
        stack.push(child);
        while let Some(id) = stack.pop() {
            let node = &mut self.nodes[id];
            saved += node.local_size();
            if let Some(children) = node.part.children_mut() {
                stack.append(children);
            }
            node.part = Part::Detached;
        }
        saved
    }
}
