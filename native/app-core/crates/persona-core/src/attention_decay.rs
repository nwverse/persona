//! Offline replay of fixed-category facts and decisions. Counts of reads and writes describe
//! what the recorder or applier would do. There is no store, delivery change or audit ID here.

#![forbid(unsafe_code)]

mod policy;

use crate::projection_input::{Record, Time, word};
use serde::de::{SeqAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;
use std::collections::BTreeMap;

const INVALID: &str = "attention_decay: invalid request";
const RETENTION_NS: i128 = 30 * 86_400 * 1_000_000_000;

// Declaration order is the hub's lexicographic (source_key, kind) order.
#[derive(Clone, Copy, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
enum Source {
    Assistant,
    Schedule,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
enum NoticeKind {
    NotifyUser,
    RoutinePush,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Outcome {
    Presented,
    Acted,
    Dismissed,
    Timeout,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Fact {
    #[serde(deserialize_with = "word")]
    source_key: Source,
    #[serde(deserialize_with = "word")]
    kind: NoticeKind,
    #[serde(deserialize_with = "word")]
    outcome: Outcome,
    at: Time,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Tally {
    #[serde(deserialize_with = "word")]
    source_key: Source,
    #[serde(deserialize_with = "word")]
    kind: NoticeKind,
    #[serde(default)]
    presented: i64,
    #[serde(default)]
    acted: i64,
    #[serde(default)]
    dismissed: i64,
    #[serde(default)]
    timeout: i64,
    #[serde(default, deserialize_with = "rate")]
    ignore_rate: Option<f64>,
}

// Parse the original decimal once, including the representable value immediately below 0.8.
fn rate<'de, D: Deserializer<'de>>(d: D) -> Result<Option<f64>, D::Error> {
    Option::<&RawValue>::deserialize(d)?
        .map(|v| v.get().parse().map_err(serde::de::Error::custom))
        .transpose()
}

// Nested null disables the switch even when the dotted copy is true. Only an absent
// value falls through. Validate just the winning switch, not a stale shadowed copy.
fn present<'de, D: Deserializer<'de>>(d: D) -> Result<Option<Box<RawValue>>, D::Error> {
    Box::<RawValue>::deserialize(d).map(Some)
}

#[derive(Deserialize)]
struct NestedRecording {
    #[serde(default, deserialize_with = "present")]
    attention_decay: Option<Box<RawValue>>,
}

#[derive(Deserialize)]
struct RecordingConfig {
    assistant: Option<Record<NestedRecording>>,
    #[serde(rename = "assistant.attention_decay")]
    dotted: Option<Box<RawValue>>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Recording<'a> {
    config: Record<RecordingConfig>,
    #[serde(borrow)]
    now: &'a RawValue,
    #[serde(borrow)]
    events: &'a RawValue,
}

#[derive(Default, Serialize)]
struct Report {
    stats: Vec<Tally>,
    reads: u8,
    writes: usize,
    pruned: usize,
}

fn replay(input: &Recording) -> Result<Report, &'static str> {
    let cfg = &input.config;
    let nested = cfg.assistant.as_ref().and_then(|a| a.attention_decay.as_deref());
    match nested.or(cfg.dotted.as_deref()).map(RawValue::get) {
        None | Some("null" | "false") => return Ok(Report::default()),
        Some("true") => (),
        _ => return Err(INVALID),
    }
    let Time(now) = serde_json::from_str(input.now.get()).map_err(|_| INVALID)?;
    let zero = crate::state::utc_timestamp("0001-01-01T00:00:00Z").ok_or(INVALID)?;
    let mut de = serde_json::Deserializer::from_str(input.events.get());
    let report = de.deserialize_seq(Window { now, zero }).map_err(|_| INVALID)?;
    de.end().map_err(|_| INVALID)?;
    Ok(report)
}

// Record every event, even one outside the window, without retaining the history.
struct Window {
    now: i128,
    zero: i128,
}

impl<'de> Visitor<'de> for Window {
    type Value = Report;

    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("an array of notification outcomes")
    }

    fn visit_seq<A: SeqAccess<'de>>(self, mut events: A) -> Result<Report, A::Error> {
        let Self { now, zero } = self;
        let mut report = Report {
            reads: 1,
            ..Report::default()
        };
        let mut groups = BTreeMap::new();
        while let Some(event) = events.next_element::<Record<Fact>>()? {
            let (source_key, kind) = (event.source_key, event.kind);
            if source_key == Source::Unknown || kind == NoticeKind::Unknown || event.at.0 == zero {
                return Err(serde::de::Error::custom(INVALID));
            }
            report.writes += 1;
            if event.at.0 < now - RETENTION_NS {
                report.pruned += 1;
            } else if event.at.0 <= now {
                let row = groups.entry((source_key, kind)).or_insert(Tally {
                    source_key,
                    kind,
                    presented: 0,
                    acted: 0,
                    dismissed: 0,
                    timeout: 0,
                    ignore_rate: None,
                });
                match event.outcome {
                    Outcome::Presented => row.presented += 1,
                    Outcome::Acted => row.acted += 1,
                    Outcome::Dismissed => row.dismissed += 1,
                    Outcome::Timeout => row.timeout += 1,
                }
            }
        }
        for mut row in groups.into_values() {
            let ignored = row.dismissed + row.timeout;
            let resolved = row.acted + ignored;
            if resolved > 0 {
                row.ignore_rate = Some(ignored as f64 / resolved as f64);
            }
            report.stats.push(row);
        }
        Ok(report)
    }
}

// Keep the gated data as borrowed JSON until the switch and permanent exemptions have run.
#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Request<'a> {
    Stats(#[serde(borrow)] Record<Recording<'a>>),
    Policy(#[serde(borrow)] Record<policy::Evaluation<'a>>),
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    match serde_json::from_str(json).map_err(|_| INVALID)? {
        Request::Stats(input) => serde_json::to_string(&replay(&input)?),
        Request::Policy(input) => serde_json::to_string(&policy::evaluate(&input)?),
    }
    .map_err(|_| "attention_decay: invalid result")
}
