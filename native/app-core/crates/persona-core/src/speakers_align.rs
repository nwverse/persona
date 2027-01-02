//! Replay stable labels, overlap and confidence on a supplied timeline. No audio,
//! attribution edits or producer selection cross this boundary.

mod timeline;

use std::collections::BTreeMap;

use serde::{Deserialize, Deserializer, Serialize};

use crate::projection_input::{Record, encode_sized, finite_number, nullable, record, replay_request, word};
use crate::reply_language::script::han;
use timeline::{
    Cluster, Interval, Member, Pairing, Roster, StableId, Timed, duration, index, overlap_line, pair, trim, union,
};

const INVALID: &str = "speakers_align: invalid timeline or request";
const EPS: f64 = 1e-9;
// Byte limits alone cannot bound a cross product, or a dense overlap matrix.
const MAX_WORK: usize = 8 * 1024 * 1024;
const MAX_CELLS: usize = 128 * 1024;

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Operation {
    Number,
    Pair,
    Trim,
    Align,
    Stats,
    Quality,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct FirstTimeline<'a> {
    #[serde(default, borrow, deserialize_with = "nullable")]
    raw_turns: Vec<Timed<Cluster<'a>>>,
}

#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "lowercase")]
enum Timing {
    Exact,
    Turn,
    Spread,
}

#[derive(Deserialize, PartialEq)]
#[serde(rename_all = "lowercase")]
enum LineSource {
    Hub,
    Device,
}

#[derive(Deserialize, PartialEq)]
#[serde(rename_all = "lowercase")]
enum Confidence {
    Ok,
    Low,
}

#[derive(Deserialize)]
struct Line {
    #[serde(deserialize_with = "finite_number")]
    start: f64,
    #[serde(deserialize_with = "finite_number")]
    end: f64,
    #[serde(deserialize_with = "word")]
    source: LineSource,
    #[serde(default, deserialize_with = "nullable")]
    echo: bool,
    #[serde(default, deserialize_with = "nullable")]
    text: String,
}

#[derive(Clone, Copy, Serialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Skip {
    Echo,
    UnreliableTiming,
    Hole,
    NoOverlap,
}

impl Line {
    fn skip(&self, timing: Timing, coverage: &[Interval]) -> Option<Skip> {
        if self.echo {
            return Some(Skip::Echo);
        }
        if self.source == LineSource::Hub && timing == Timing::Spread {
            return Some(Skip::UnreliableTiming);
        }
        // A point on a covered endpoint is eligible but cannot have positive overlap.
        let hole = coverage.is_empty()
            || if self.start == self.end {
                !coverage
                    .iter()
                    .any(|s| self.start + EPS >= s.0 && self.start <= s.1 + EPS)
            } else {
                overlap_line(Interval(self.start, self.end), coverage) + EPS < (self.end - self.start) * 0.5
            };
        hole.then_some(Skip::Hole)
    }

    fn substantive(&self) -> bool {
        self.end - self.start + EPS >= 2.0 || self.text.chars().filter(|&c| han(c)).nth(7).is_some()
    }
}

fn length<'de, D: Deserializer<'de>>(d: D) -> Result<Option<f64>, D::Error> {
    finite_number(d).map(Some)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Timeline {
    #[serde(default, deserialize_with = "nullable")]
    turns: Vec<Timed<StableId>>,
    #[serde(default, deserialize_with = "nullable")]
    covered: Vec<Interval>,
    #[serde(deserialize_with = "word")]
    timing: Timing,
    #[serde(default)]
    next: i64,
    #[serde(default, deserialize_with = "nullable")]
    people: Vec<Record<Member>>,
    #[serde(default, deserialize_with = "nullable")]
    segments: Vec<Record<Line>>,
    #[serde(default, deserialize_with = "crate::projection_input::optional_word")]
    quality: Option<Confidence>,
    #[serde(default, deserialize_with = "length")]
    duration: Option<f64>,
    attendees: Option<i64>,
}

type Totals = BTreeMap<StableId, (f64, usize)>;
type Shares = BTreeMap<StableId, f64>;

#[derive(Serialize)]
struct Attribution {
    // The old JSON object sorted string keys (s10 before s2), unlike the numeric
    // order required for choosing a winner. Retain that wire order for mixed tracks.
    #[serde(serialize_with = "serialize_shares")]
    over: Shares,
    #[serde(flatten)]
    label: Label,
}

fn serialize_shares<S: serde::Serializer>(over: &Shares, serializer: S) -> Result<S::Ok, S::Error> {
    // Equal-width positive IDs already compare lexically in numeric order.
    if over.len() <= 1 || over.keys().next().map(|id| id.digits()) == over.keys().next_back().map(|id| id.digits()) {
        return over.serialize(serializer);
    }
    serde_json::to_value(over)
        .map_err(serde::ser::Error::custom)?
        .serialize(serializer)
}

#[derive(Serialize)]
#[serde(untagged)]
enum Label {
    Assigned { speaker: StableId, speaker_unsure: bool },
    Skipped { skip: Skip },
}

// Both layers visit IDs in numeric order. Within epsilon the earlier ID stays
// ahead; unlike pairing, this is a single scan and not a sort predicate.
fn prefer(a: (StableId, f64), b: (StableId, f64)) -> (StableId, f64) {
    if b.1 > a.1 + EPS { b } else { a }
}

fn label(over: &Shares, roster: &Roster, quality: &Confidence) -> Option<Label> {
    let mut merged = Shares::new();
    let mut total = 0.0;
    for (&id, &seconds) in over {
        *merged.entry(roster.canonical(id)).or_default() += seconds;
        total += seconds;
    }
    if !total.is_finite() {
        return None;
    }
    let (speaker, best) = merged.into_iter().reduce(prefer)?;
    let sure = *quality == Confidence::Ok && best > total * 0.70 + EPS && best + EPS >= 1.0 && !roster.minor(speaker);
    Some(Label::Assigned {
        speaker,
        speaker_unsure: !sure,
    })
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum LowReason {
    TooManyAttendees,
    TooLittleSpeech,
    LowCoverage,
    TooManyUnlabelled,
    SingleSpeakerDominant,
}

fn verdict(
    merged: &Totals,
    coverage: &[Interval],
    duration: f64,
    attendees: i64,
    eligible: usize,
    missing: usize,
) -> Option<LowReason> {
    let total: f64 = merged.values().map(|s| s.0).sum();
    if attendees > 7 {
        Some(LowReason::TooManyAttendees)
    } else if total + EPS < 60.0 {
        Some(LowReason::TooLittleSpeech)
    } else if overlap_line(Interval(0.0, duration), coverage) + EPS < duration * 0.5 {
        Some(LowReason::LowCoverage)
    } else if missing * 5 > eligible {
        Some(LowReason::TooManyUnlabelled)
    } else if attendees >= 3 && merged.values().any(|s| s.0 > total * 0.95 + EPS) {
        Some(LowReason::SingleSpeakerDominant)
    } else {
        None
    }
}

fn encode<T: Serialize>(value: T) -> Option<String> {
    serde_json::to_string(&value).ok()
}

fn analyze(operation: Operation, input: Timeline) -> Option<String> {
    match operation {
        Operation::Align if input.quality.is_some() && input.duration.is_none() && input.attendees.is_none() => (),
        Operation::Stats if input.quality.is_none() && input.duration.is_none() && input.attendees.is_none() => (),
        Operation::Quality if input.quality.is_none() && input.duration? >= 0.0 && input.attendees? >= 0 => (),
        _ => return None,
    }
    let roster = Roster::restore(input.next, &input.people)?;
    let tracks = index(&input.turns)?;
    let covered = union(input.covered)?;
    if input.segments.len().saturating_mul(input.turns.len() + covered.len()) > MAX_WORK {
        return None;
    }
    let mut original = Totals::new();
    for (&&id, spans) in &tracks {
        original.insert(id, (duration(spans), 0));
    }
    let (mut eligible, mut missing, mut cells) = (0, 0, 0);
    let mut results = if input.quality.is_some() {
        Vec::with_capacity(input.segments.len())
    } else {
        Vec::new()
    };
    for line in &input.segments {
        if line.start < 0.0 || line.end < line.start {
            return None;
        }
        let mut skip = line.skip(input.timing, &covered);
        let mut over = Shares::new();
        let mut best = None;
        if skip.is_none() {
            for (&&id, spans) in &tracks {
                let seconds = overlap_line(Interval(line.start, line.end), spans);
                if seconds > 0.0 {
                    if input.quality.is_some() {
                        over.insert(id, seconds);
                    }
                    let candidate = (id, seconds);
                    best = Some(best.map_or(candidate, |previous| prefer(previous, candidate)));
                }
            }
            if let Some((id, _)) = best {
                original.get_mut(&id)?.1 += 1;
            } else {
                skip = Some(Skip::NoOverlap);
            }
            if line.substantive() {
                eligible += 1;
                missing += usize::from(best.is_none());
            }
        }
        if let Some(quality) = &input.quality {
            cells += over.len();
            if cells > MAX_CELLS {
                return None;
            }
            let label = match skip {
                Some(skip) => Label::Skipped { skip },
                None => label(&over, &roster, quality)?,
            };
            results.push(Attribution { over, label });
        }
    }
    if input.quality.is_some() {
        #[derive(Serialize)]
        struct Aligned {
            results: Vec<Attribution>,
        }
        let capacity = 16 + results.len() * 72;
        return encode_sized(&Aligned { results }, capacity);
    }
    let mut merged = Totals::new();
    for (&id, &(seconds, lines)) in &original {
        let entry = merged.entry(roster.canonical(id)).or_default();
        entry.0 += seconds;
        entry.1 += lines;
    }
    if !merged.values().map(|s| s.0).sum::<f64>().is_finite() {
        return None;
    }
    if let Some(limit) = input.duration {
        return match verdict(&merged, &covered, limit, input.attendees?, eligible, missing) {
            Some(reason) => encode(serde_json::json!({"quality":"low", "reason":reason})),
            None => encode(serde_json::json!({"quality":"ok", "reason":""})),
        };
    }
    let minor_ids: Vec<_> = input
        .people
        .iter()
        .filter(|p| p.merged_into.is_none() && merged.get(&p.id).is_none_or(|s| s.0 + EPS < 20.0))
        .map(|p| p.id)
        .collect();
    encode(serde_json::json!({"original":original, "merged":merged, "minor_ids":minor_ids}))
}

/// `{operation, input}` replays one operation, never a case name or a fixture answer.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let (op, raw) = replay_request(json).ok_or(INVALID)?;
    match op {
        Operation::Number => {
            let FirstTimeline { raw_turns } = record(raw).ok_or(INVALID)?;
            pair(Pairing {
                raw_turns,
                prev_turns: vec![],
                next: 1,
                people: vec![],
            })
        }
        Operation::Pair => pair(record(raw).ok_or(INVALID)?),
        Operation::Trim => {
            #[derive(Serialize)]
            struct Trimmed {
                turns: Vec<Timed<StableId>>,
            }
            trim(record(raw).ok_or(INVALID)?).and_then(|turns| {
                let capacity = 12 + turns.len() * 24;
                encode_sized(&Trimmed { turns }, capacity)
            })
        }
        _ => analyze(op, record(raw).ok_or(INVALID)?),
    }
    .ok_or(INVALID)
}
