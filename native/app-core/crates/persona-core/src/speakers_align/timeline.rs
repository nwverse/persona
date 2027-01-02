//! Stable numbering and interval unions. Raw labels are local to one input;
//! numeric speaker IDs survive later inputs, including an empty retained roster.

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Deserializer, Serialize, Serializer};

use super::{EPS, INVALID, MAX_CELLS, MAX_WORK};
use crate::projection_input::{Record, finite_number, nullable};

#[derive(Clone, Copy, Eq, PartialEq, Ord, PartialOrd)]
pub(super) struct StableId(i64);

impl<'de> Deserialize<'de> for StableId {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        Self::parse(&String::deserialize(d)?).ok_or_else(|| serde::de::Error::custom(INVALID))
    }
}

impl StableId {
    fn parse(raw: &str) -> Option<Self> {
        raw.strip_prefix('s')
            .filter(|n| matches!(n.as_bytes().first(), Some(b'1'..=b'9')))
            .and_then(|n| n.parse().ok())
            .map(Self)
    }
}

fn merge_target<'de, D: Deserializer<'de>>(d: D) -> Result<Option<StableId>, D::Error> {
    let raw: String = nullable(d)?;
    if raw.is_empty() {
        return Ok(None);
    }
    StableId::parse(&raw)
        .map(Some)
        .ok_or_else(|| serde::de::Error::custom(INVALID))
}

impl Serialize for StableId {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.collect_str(&format_args!("s{}", self.0))
    }
}

#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd)]
#[serde(try_from = "String")]
pub(super) struct Cluster(String);

impl TryFrom<String> for Cluster {
    type Error = &'static str;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        let trimmed = value.trim();
        (!trimmed.is_empty()).then(|| Self(trimmed.to_owned())).ok_or(INVALID)
    }
}

#[derive(Clone, Deserialize, Serialize)]
pub(super) struct Member {
    pub id: StableId,
    #[serde(default, deserialize_with = "nullable", skip_serializing_if = "String::is_empty")]
    name: String,
    #[serde(default, deserialize_with = "nullable", skip_serializing_if = "std::ops::Not::not")]
    me: bool,
    #[serde(default, deserialize_with = "merge_target", skip_serializing_if = "Option::is_none")]
    pub merged_into: Option<StableId>,
    #[serde(default, deserialize_with = "nullable", skip_serializing_if = "std::ops::Not::not")]
    pub minor: bool,
}

pub(super) struct Roster<'a> {
    next: i64,
    index: BTreeMap<StableId, &'a Member>,
}

impl<'a> Roster<'a> {
    pub fn restore(next: i64, people: &'a [Record<Member>]) -> Option<Self> {
        let next = if next == 0 && people.is_empty() { 1 } else { next };
        let mut index = BTreeMap::new();
        if next < 1 {
            return None;
        }
        for p in people {
            if p.id.0 >= next
                || index.insert(p.id, &**p).is_some()
                || (!p.name.is_empty()
                    && (p.name.contains(['\n', '\r']) || !(1..=100).contains(&p.name.trim().chars().count())))
            {
                return None;
            }
        }
        for p in people {
            if let Some(target) = p.merged_into
                && (p.me || p.minor || !p.name.is_empty() || index.get(&target)?.merged_into.is_some())
            {
                return None;
            }
        }
        Some(Self { next, index })
    }

    pub fn canonical(&self, id: StableId) -> StableId {
        self.index.get(&id).and_then(|p| p.merged_into).unwrap_or(id)
    }

    pub fn minor(&self, id: StableId) -> bool {
        self.index.get(&id).is_some_and(|p| p.minor)
    }
}

#[derive(Clone, Copy, Deserialize)]
pub(super) struct Interval(
    #[serde(deserialize_with = "finite_number")] pub f64,
    #[serde(deserialize_with = "finite_number")] pub f64,
);

impl Interval {
    pub fn duration(self) -> f64 {
        self.1 - self.0
    }
}

#[derive(Deserialize, Serialize)]
pub(super) struct Timed<K>(
    #[serde(deserialize_with = "finite_number")] f64,
    #[serde(deserialize_with = "finite_number")] f64,
    K,
);

impl<K> Timed<K> {
    fn interval(&self) -> Option<Interval> {
        (self.0 >= 0.0 && self.1 > self.0).then_some(Interval(self.0.abs(), self.1))
    }
}

pub(super) fn union(mut spans: Vec<Interval>) -> Option<Vec<Interval>> {
    if spans.iter().any(|s| s.0 < 0.0 || s.1 < s.0) {
        return None;
    }
    spans.retain(|s| s.1 > s.0);
    spans.sort_unstable_by(|a, b| a.0.total_cmp(&b.0));
    let mut merged: Vec<Interval> = Vec::new();
    for span in spans {
        if let Some(last) = merged.last_mut()
            && span.0 <= last.1
        {
            last.1 = last.1.max(span.1);
        } else {
            merged.push(span);
        }
    }
    Some(merged)
}

pub(super) fn duration(spans: &[Interval]) -> f64 {
    spans.iter().map(|s| s.duration()).sum()
}

pub(super) fn overlap(mut left: &[Interval], mut right: &[Interval]) -> f64 {
    let mut total = 0.0;
    while let (Some(a), Some(b)) = (left.first(), right.first()) {
        total += (a.1.min(b.1) - a.0.max(b.0)).max(0.0);
        if a.1 < b.1 {
            left = &left[1..];
        } else {
            right = &right[1..];
        }
    }
    total
}

pub(super) fn index<K: Ord>(turns: &[Timed<K>]) -> Option<BTreeMap<&K, Vec<Interval>>> {
    let mut tracks = BTreeMap::<_, Vec<_>>::new();
    for turn in turns {
        tracks.entry(&turn.2).or_default().push(turn.interval()?);
    }
    for spans in tracks.values_mut() {
        *spans = union(std::mem::take(spans))?;
    }
    Some(tracks)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Pairing {
    #[serde(default, deserialize_with = "nullable")]
    pub raw_turns: Vec<Timed<Cluster>>,
    #[serde(default, deserialize_with = "nullable")]
    pub prev_turns: Vec<Timed<StableId>>,
    #[serde(default)]
    pub next: i64,
    #[serde(default, deserialize_with = "nullable")]
    pub people: Vec<Record<Member>>,
}

#[derive(Serialize)]
pub(super) struct Numbered {
    turns: Vec<Timed<StableId>>,
    next: i64,
    people: Vec<Member>,
}

// Round to nanosecond ticks, not a non-transitive epsilon comparator. Beyond
// 2^22 seconds the spacing between representable values is already comparable.
fn pair_key(seconds: f64) -> f64 {
    if seconds < (1 << 22) as f64 {
        (seconds / EPS).round() * EPS
    } else {
        seconds
    }
}

pub(super) fn pair(input: Pairing) -> Option<Numbered> {
    let roster = Roster::restore(input.next, &input.people)?;
    let old = index(&input.prev_turns)?;
    let new = index(&input.raw_turns)?;
    let work = old
        .len()
        .saturating_mul(input.raw_turns.len())
        .saturating_add(new.len().saturating_mul(input.prev_turns.len()));
    if work > MAX_WORK {
        return None;
    }
    // The index is lexical. A stable sort keeps that tie-break for simultaneous starts.
    let mut ordered: Vec<_> = new.iter().collect();
    ordered.sort_by(|a, b| a.1[0].0.total_cmp(&b.1[0].0));
    let old_lengths: Vec<_> = old.iter().map(|(&id, spans)| (*id, spans, duration(spans))).collect();
    let mut candidates = Vec::new();
    for (position, (_, spans)) in ordered.iter().enumerate() {
        let length = duration(spans);
        for &(id, prev, previous_length) in &old_lengths {
            let common = overlap(spans, prev);
            if common > 0.0 && common + EPS >= length.min(previous_length) * 0.5 {
                if candidates.len() == MAX_CELLS {
                    return None;
                }
                candidates.push((pair_key(common), id, position));
            }
        }
    }
    candidates.sort_unstable_by(|a, b| b.0.total_cmp(&a.0).then(a.1.cmp(&b.1)).then(a.2.cmp(&b.2)));
    let mut used = BTreeSet::new();
    let mut assigned = vec![None; ordered.len()];
    for (_, id, position) in candidates {
        if assigned[position].is_none() && used.insert(id) {
            assigned[position] = Some(id);
        }
    }
    let mut next = roster.next;
    if let Some(id) = old.keys().next_back() {
        next = next.max(id.0.checked_add(1)?);
    }
    let mut people: Vec<_> = input
        .people
        .iter()
        .map(|p| Member {
            name: p.name.trim().to_owned(),
            ..(**p).clone()
        })
        .collect();
    let mut labels = BTreeMap::new();
    for ((&cluster, _), matched) in ordered.into_iter().zip(assigned) {
        let id = if let Some(id) = matched {
            id
        } else {
            let id = StableId(next);
            next = next.checked_add(1)?;
            id
        };
        labels.insert(cluster, id);
        if !roster.index.contains_key(&id) {
            people.push(Member {
                id,
                name: String::new(),
                me: false,
                merged_into: None,
                minor: false,
            });
        }
    }
    let turns = input
        .raw_turns
        .iter()
        .map(|t| Timed(t.0.abs(), t.1, labels[&t.2]))
        .collect();
    Some(Numbered { turns, next, people })
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Cut {
    #[serde(default, deserialize_with = "nullable")]
    turns: Vec<Timed<StableId>>,
    #[serde(deserialize_with = "finite_number")]
    length: f64,
}

pub(super) fn trim(input: Cut) -> Option<Vec<Timed<StableId>>> {
    if input.length < 0.0 {
        return None;
    }
    let mut kept = Vec::new();
    for t in input.turns {
        let span = t.interval()?;
        if span.0 < input.length {
            kept.push(Timed(span.0, span.1.min(input.length), t.2));
        }
    }
    Some(kept)
}
