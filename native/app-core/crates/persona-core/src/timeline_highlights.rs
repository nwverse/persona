//! Compact turn metadata, not excerpts or model judgments. The caller supplies one session's
//! ordered transcript, or its existing navigation positions and cold (non-persisted) stars.

#![forbid(unsafe_code)]

mod decisions;
mod origins;

use std::collections::{BTreeSet, HashMap, HashSet};

use serde::de::value::StrDeserializer;
use serde::ser::SerializeSeq;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::background_fold::{Kind, Role, tools};
use crate::ids_wire::{ClientMsgID, MachineID, SessionID};
use crate::projection_input::{Record, optional_word, present, word};
use origins::{Automation, EncodedOrigin, Injection, Origin, OriginFormat, Source};

const INVALID: &str = "timeline_highlights: invalid request";
const MAX_SEQ: u32 = i32::MAX as u32 - 1;

// Declaration order is the display priority. Only known marks can be inferred locally.
#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Mark {
    NeedsYou,
    Starred,
    Decision,
    Conclusion,
    #[serde(other)]
    Unknown,
}

// Overlay stars can arrive after sanitization. Keep known marks ordered separately so a
// newly added star always precedes the peer's opaque marks, in their first-seen order.
#[derive(Default)]
struct Marks<'a> {
    known: BTreeSet<Mark>,
    extra: Vec<&'a str>,
}

impl<'a> Marks<'a> {
    fn from_snapshot(words: &'a [String]) -> Self {
        let mut marks = Self::default();
        let mut seen = HashSet::new();
        for raw in words.iter().map(String::as_str) {
            if matches!(raw, "" | "error" | "interrupted" | "delivered") {
                continue;
            }
            let mark = Mark::deserialize(StrDeserializer::<serde::de::value::Error>::new(raw)).unwrap_or(Mark::Unknown);
            if mark != Mark::Unknown {
                marks.known.insert(mark);
            } else if seen.insert(raw) {
                marks.extra.push(raw);
            }
        }
        marks
    }

    fn is_empty(&self) -> bool {
        self.known.is_empty() && self.extra.is_empty()
    }
}

impl Serialize for Marks<'_> {
    fn serialize<S: serde::Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        let mut seq = s.serialize_seq(Some(self.known.len() + self.extra.len()))?;
        for mark in &self.known {
            seq.serialize_element(mark)?;
        }
        for raw in &self.extra {
            seq.serialize_element(raw)?;
        }
        seq.end()
    }
}

#[derive(Debug, Deserialize, Eq, Hash, PartialEq, Serialize)]
struct ItemId(String);

#[derive(Debug, Deserialize, Eq, Hash, PartialEq)]
struct ToolId(String);

#[derive(Deserialize)]
struct Fold {
    #[serde(default)]
    supervision_user: bool,
}

#[derive(Deserialize)]
struct Block {
    id: ItemId,
    seq: u32,
    #[serde(deserialize_with = "word")]
    role: Role,
    #[serde(deserialize_with = "word")]
    kind: Kind,
    #[serde(default)]
    text: String,
    #[serde(default)]
    tool_name: String,
    #[serde(default, deserialize_with = "tools::tool_input")]
    tool_input: Option<Value>,
    tool_use_id: Option<ToolId>,
    #[serde(default)]
    is_error: bool,
    #[serde(default)]
    queued: bool,
    #[serde(default)]
    wake: bool,
    #[serde(default)]
    supervision_user: bool,
    fold: Option<Record<Fold>>,
    source: Option<Record<Source>>,
    injected: Option<Record<Injection>>,
    botmux: Option<Record<Automation>>,
    #[serde(default)]
    from: String,
    #[serde(default)]
    client_msg_id: ClientMsgID,
}

impl Block {
    fn call(&self) -> Option<&ToolId> {
        self.tool_use_id.as_ref().filter(|id| !id.0.is_empty())
    }
}

#[derive(Deserialize)]
struct Existing {
    id: ItemId,
    seq: u32,
    #[serde(default)]
    marks: Vec<String>,
    #[serde(default)]
    origin: String,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Conversation {
    Agent,
    Assistant,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Star {
    item_id: ItemId,
    machine_id: Option<MachineID>,
    session_id: Option<SessionID>,
    #[serde(default, deserialize_with = "optional_word")]
    conversation: Option<Conversation>,
    #[serde(default, deserialize_with = "optional_word")]
    role: Option<Role>,
    #[serde(default)]
    source_fingerprint: String,
    seq: Option<u32>,
}

/// The legacy TypeScript card reader trims before stripping output headers and understands
/// bracketed prefixes. Default to the manager's original order of operations.
#[derive(Clone, Copy, Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum ReceiptReader {
    #[default]
    Hub,
    Harmony,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    #[serde(default, deserialize_with = "word")]
    origin_format: OriginFormat,
    #[serde(default, deserialize_with = "word")]
    receipt_reader: ReceiptReader,
    #[serde(default, deserialize_with = "present")]
    items: Option<Vec<Record<Block>>>,
    #[serde(default, deserialize_with = "present")]
    pending_tool_use_ids: Option<Vec<ToolId>>,
    #[serde(default, deserialize_with = "present")]
    starred_item_ids: Option<Vec<ItemId>>,
    #[serde(default, deserialize_with = "present")]
    inputs: Option<Vec<Record<Existing>>>,
    #[serde(default, deserialize_with = "present")]
    stars: Option<Vec<Record<Star>>>,
}

#[derive(Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Request>);

#[derive(Serialize)]
struct Position<'a> {
    id: &'a ItemId,
    seq: u32,
    #[serde(skip_serializing_if = "Marks::is_empty")]
    marks: Marks<'a>,
    #[serde(skip_serializing_if = "Option::is_none")]
    origin: Option<EncodedOrigin<'a>>,
}

#[derive(Serialize)]
pub struct Projection<'a> {
    inputs: Vec<Position<'a>>,
}

#[derive(Default)]
struct Group {
    start: usize,
    present: bool,
    separate: bool,
    origin: Option<Origin>,
    supervision: bool,
}

// An image and the source-bearing text can be separate blocks in the same entry. Classify
// every stem before drawing turn boundaries, including boundaries of subsequently hidden turns.
fn classify<'a>(
    items: &'a [Record<Block>],
    pending: &[ToolId],
    stars: &[ItemId],
    reader: ReceiptReader,
    format: OriginFormat,
) -> Vec<Position<'a>> {
    let pending: HashSet<_> = pending.iter().collect();
    // These are already resolved IDs, not raw saved stars. Proof checks belong to the cold overlay.
    let stars: HashSet<_> = stars.iter().collect();
    let mut stems = HashMap::new();
    let mut groups = Vec::new();
    for (i, item) in items.iter().enumerate() {
        if item.role != Role::User || !matches!(item.kind, Kind::Text | Kind::Image) || item.call().is_some() {
            continue;
        }
        let stem = item.id.0.split_once('#').map_or(item.id.0.as_str(), |(stem, _)| stem);
        let at = *stems.entry(stem).or_insert_with(|| {
            groups.push(Group {
                start: i,
                ..Group::default()
            });
            groups.len() - 1
        });
        groups[at].observe(item, i);
    }

    let mut inputs = Vec::new();
    let mut end = items.len();
    for group in groups.into_iter().rev() {
        if !group.origin.map_or(group.present, |_| group.separate) {
            continue;
        }
        let start = group.start;
        let turn = &items[start..end];
        end = start;
        let len = turn[1..].iter().position(|b| b.wake).map_or(turn.len(), |i| i + 1);
        let turn = &turn[..len];
        let mut marks = BTreeSet::new();
        let mut uses = HashMap::new();
        let mut results = HashMap::new();
        // Promotion is evidence from the actual turn, including queued blocks but never past a wake.
        let mut promoted = false;
        for item in turn {
            if stars.contains(&item.id) {
                marks.insert(Mark::Starred);
            }
            if group.origin == Some(Origin::Supervision) && !promoted {
                promoted = item.promoted();
            }
            if let Some(call) = item.call() {
                match item.kind {
                    Kind::ToolUse => {
                        uses.insert(call, item);
                        if pending.contains(call) {
                            marks.insert(Mark::NeedsYou);
                        }
                    }
                    Kind::ToolResult => {
                        results.insert(call, item);
                    }
                    _ => (),
                }
            }
        }
        let mut silent = false;
        for (id, call) in uses {
            if let Some(result) = results.get(id).filter(|r| !r.is_error) {
                let facts = decisions::evidence(call, result, reader);
                if facts.decision {
                    marks.insert(Mark::Decision);
                }
                promoted |= facts.promoted;
                silent |= facts.silent;
            }
        }
        if group.origin.is_some()
            && (marks.is_empty()
                || group.supervision && silent && !promoted
                || group.origin == Some(Origin::Supervision)
                    && !promoted
                    && !marks.contains(&Mark::NeedsYou)
                    && !marks.contains(&Mark::Starred))
        {
            continue;
        }
        inputs.push(Position {
            id: &turn[0].id,
            seq: turn[0].seq,
            marks: Marks {
                known: marks,
                extra: Vec::new(),
            },
            origin: group.origin.map(|origin| EncodedOrigin::Known(origin, format)),
        });
    }
    inputs.reverse();
    inputs
}

// Positional identity is exactly [segment:<id>:]line<digits>#<digits>. A segment prefix
// is case-sensitive even though the digest itself is hex.
fn positional_prefix(id: &str) -> Option<&str> {
    let source = id
        .strip_prefix("segment:")
        .and_then(|s| s.split_once(':'))
        .filter(|(segment, _)| !segment.is_empty())
        .map_or(id, |(_, part)| part);
    let (line, block) = source.strip_prefix("line")?.split_once('#')?;
    let decimal = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
    (decimal(line) && decimal(block)).then_some(&id[..id.len() - source.len()])
}

fn star_id(id: &str) -> bool {
    !matches!(id, "" | "." | "..") && id.len() <= 512 && !id.contains(|c: char| c.is_whitespace() || c.is_control())
}

impl Star {
    fn reusable_numeric_slot(&self) -> bool {
        self.conversation == Some(Conversation::Agent)
            && self.role == Some(Role::User)
            && self.item_id.0.split_once('#').is_some_and(|(line, part)| {
                !line.starts_with(['0', '+'])
                    && line.parse::<i64>().is_ok_and(|v| v > 0)
                    && !part.starts_with('+')
                    && part.parse::<u32>().is_ok()
            })
    }
}

fn overlay<'a>(
    rows: &'a [Record<Existing>],
    stars: &[Record<Star>],
    format: OriginFormat,
) -> Result<Vec<Position<'a>>, &'static str> {
    let mut by_id = HashMap::new();
    let mut inputs = Vec::with_capacity(rows.len());
    for (i, row) in rows.iter().enumerate() {
        if by_id.insert(&row.id, i).is_some() {
            return Err(INVALID);
        }
        inputs.push(Position {
            id: &row.id,
            seq: row.seq,
            marks: Marks::from_snapshot(&row.marks),
            origin: EncodedOrigin::from_snapshot(&row.origin, format),
        });
    }
    for star in stars {
        if star.machine_id != stars[0].machine_id
            || star.session_id != stars[0].session_id
            || star.machine_id.is_some() != star.session_id.is_some()
            || star
                .machine_id
                .as_ref()
                .is_some_and(|m| !star_id(m.as_str()) || m.as_str().contains('/'))
            || star.session_id.as_ref().is_some_and(|s| !star_id(s.as_str()))
            || !star_id(&star.item_id.0)
            || star.seq.is_some_and(|seq| seq > MAX_SEQ)
        {
            return Err(INVALID);
        }
        if star.reusable_numeric_slot() || star.conversation == Some(Conversation::Unknown) {
            continue;
        }
        let proof = &star.source_fingerprint;
        match positional_prefix(&star.item_id.0) {
            Some(prefix) => {
                if !proof
                    .strip_prefix(prefix)
                    .is_some_and(|hex| hex.len() == 32 && hex.bytes().all(|b| b.is_ascii_hexdigit()))
                {
                    continue;
                }
                // No durable metadata: a positional ID alone cannot establish a turn, even on a direct hit.
            }
            None if !proof.is_empty() => continue,
            None => {
                if let Some(&index) = by_id.get(&star.item_id) {
                    inputs[index].marks.known.insert(Mark::Starred);
                    continue;
                }
            }
        }
        if let Some(seq @ 1..=MAX_SEQ) = star.seq
            && let Some(index) = inputs.partition_point(|p| p.seq <= seq).checked_sub(1)
        {
            inputs[index].marks.known.insert(Mark::Starred);
        }
    }
    // Retire Phase 1 fields after mapping: even a removed turn still bounds the preceding interval.
    inputs.retain(|pos| pos.origin.is_none() || !pos.marks.is_empty());
    Ok(inputs)
}

fn ordered<'a>(rows: impl Iterator<Item = (&'a ItemId, u32)>) -> bool {
    let mut previous = 0;
    for (id, seq) in rows {
        if id.0.trim().is_empty() || id.0.len() > 512 || seq < previous || !(1..=MAX_SEQ).contains(&seq) {
            return false;
        }
        previous = seq;
    }
    true
}

pub fn project(input: &Input) -> Result<Projection<'_>, &'static str> {
    let request = &*input.0;
    let inputs = match (&request.items, &request.inputs, &request.stars) {
        (Some(items), None, None) if ordered(items.iter().map(|item| (&item.id, item.seq))) => classify(
            items,
            request.pending_tool_use_ids.as_deref().unwrap_or_default(),
            request.starred_item_ids.as_deref().unwrap_or_default(),
            request.receipt_reader,
            request.origin_format,
        ),
        (None, Some(rows), Some(stars))
            if request.receipt_reader == ReceiptReader::Hub
                && request.pending_tool_use_ids.is_none()
                && request.starred_item_ids.is_none()
                && ordered(rows.iter().map(|p| (&p.id, p.seq))) =>
        {
            overlay(rows, stars, request.origin_format)?
        }
        _ => return Err(INVALID),
    };
    Ok(Projection { inputs })
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > 8 << 20 {
        return Err(INVALID);
    }
    let input: Input = serde_json::from_str(json).map_err(|_| INVALID)?;
    serde_json::to_string(&project(&input)?).map_err(|_| INVALID)
}
