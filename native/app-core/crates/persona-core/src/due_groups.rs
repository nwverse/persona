//! Due buckets from resolved local days. The host supplies the offset at *each* candidate,
//! including the first real instant after a skipped midnight. No day is assumed to last 24 hours.

#![forbid(unsafe_code)]

mod client;

use crate::ids_wire::TodoID;
use crate::projection_input::{Record, Text, Time, word};
use serde::{Deserialize, Deserializer, Serialize};
use std::borrow::Cow;
use std::cmp::Reverse;

const INVALID: &str = "due_groups: invalid input";

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Bucket {
    Overdue,
    DueToday,
    Later,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Reader {
    Board,
    Personal,
    Calendar,
}

impl Reader {
    // Date.parse discards sub-millisecond fractions, even before the Unix epoch.
    fn precision(self, at: Time) -> Time {
        match self {
            Self::Calendar => Time(at.0.div_euclid(1_000_000) * 1_000_000),
            Self::Board | Self::Personal => at,
        }
    }
}

/// Compare by instant but retain the host's local representation for the winning boundary.
struct Boundary<'a> {
    instant: Time,
    local: Cow<'a, str>,
}

impl<'de: 'a, 'a> Deserialize<'de> for Boundary<'a> {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let Text(local) = Text::deserialize(d)?;
        let instant = Time(crate::state::utc_timestamp(&local).ok_or_else(|| serde::de::Error::custom(INVALID))?);
        Ok(Self { instant, local })
    }
}

impl Boundary<'_> {
    fn formatted(&self, reader: Reader) -> String {
        // Go writes RFC3339Nano, whereas the device calendar writes only whole seconds.
        let zone_start = if self.local.ends_with(['Z', 'z']) {
            self.local.len() - 1
        } else {
            self.local.len() - 6
        };
        let mut out = self.local[..19].to_ascii_uppercase();
        if reader != Reader::Calendar && zone_start > 19 {
            out.push_str(
                self.local[19..zone_start.min(29)]
                    .trim_end_matches('0')
                    .trim_end_matches('.'),
            );
        }
        out.push_str(match &self.local[zone_start..] {
            "z" | "+00:00" | "-00:00" => "Z",
            offset => offset,
        });
        out
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Deadline<'a> {
    #[serde(borrow)]
    due_day: Boundary<'a>,
    // A timed instant, or the start of the next civil day for an all-day item.
    #[serde(borrow)]
    due_at: Boundary<'a>,
    all_day: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Row<'a> {
    id: TodoID,
    open: bool,
    #[serde(borrow)]
    someday_until: Option<Boundary<'a>>,
    #[serde(borrow)]
    due: Option<Record<Deadline<'a>>>,
}

// The hub and fallback use the same stable order, but different clocks and eligibility rules.
#[derive(Eq, Ord, PartialEq, PartialOrd)]
struct Soonest<T> {
    day: Option<T>,
    timed: bool,
    at: Option<T>,
}

impl<T: Ord> Soonest<T> {
    fn ids(mut rows: Vec<(Self, &TodoID)>) -> Vec<&TodoID> {
        // Only incomplete fallback metadata can lack a start. A missing comparison
        // ties in JS, so sort contiguous runs rather than inventing a time for it.
        if rows.iter().all(|(key, _)| key.at.is_some()) {
            rows.sort_by(|a, b| a.0.cmp(&b.0));
        } else {
            for run in rows.split_mut(|(key, _)| key.day.is_none()) {
                run.sort_by(|a, b| a.0.day.cmp(&b.0.day).then(a.0.timed.cmp(&b.0.timed)));
                for peers in run.chunk_by_mut(|a, b| a.0.day == b.0.day && a.0.timed == b.0.timed) {
                    for times in peers.split_mut(|(key, _)| key.at.is_none()) {
                        times.sort_by(|a, b| a.0.at.cmp(&b.0.at));
                    }
                }
            }
        }
        rows.into_iter().map(|(_, id)| id).collect()
    }
}

struct Buckets<'a, T> {
    overdue: Vec<(Reverse<T>, &'a TodoID)>,
    today: Vec<(Soonest<T>, &'a TodoID)>,
    later: Vec<(Soonest<T>, &'a TodoID)>,
    undated: Vec<&'a TodoID>,
}

impl<'a, T: Ord> Buckets<'a, T> {
    fn new() -> Self {
        Self {
            overdue: vec![],
            today: vec![],
            later: vec![],
            undated: vec![],
        }
    }

    fn ordered(mut self) -> [(Bucket, Vec<&'a TodoID>); 3] {
        self.overdue.sort_by(|a, b| a.0.cmp(&b.0));
        let overdue = self.overdue.into_iter().map(|(_, id)| id).collect();
        let mut later = Soonest::ids(self.later);
        later.extend(self.undated);
        [
            (Bucket::Overdue, overdue),
            (Bucket::DueToday, Soonest::ids(self.today)),
            (Bucket::Later, later),
        ]
    }
}

#[derive(Serialize)]
struct Group<'a> {
    key: Bucket,
    total_count: usize,
    visible_count: usize,
    todo_ids: Vec<&'a TodoID>,
}

#[derive(Serialize)]
struct Schedule<'a> {
    groups: [Group<'a>; 3],
    #[serde(skip_serializing_if = "Option::is_none")]
    next_boundary: Option<String>,
    zone: &'a str,
}

fn groups<'a>(
    reader: Reader,
    now: Time,
    today: Time,
    zone: &'a str,
    items: &'a [Record<Row>],
) -> Result<Schedule<'a>, &'static str> {
    let (now, today) = (reader.precision(now), reader.precision(today));
    if today > now {
        return Err(INVALID);
    }
    let forever = Time(crate::state::utc_timestamp("9999-12-31T00:00:00Z").ok_or(INVALID)?);
    let mut buckets = Buckets::new();
    let mut next: Option<&Boundary> = None;
    let mut note = |candidate: &'a Boundary| {
        if next.is_none_or(|old| reader.precision(candidate.instant) < reader.precision(old.instant)) {
            next = Some(candidate);
        }
    };
    for row in items {
        if !row.open || (reader == Reader::Board && row.id.as_str().is_empty()) {
            continue;
        }
        // Board rows are already filed. The personal list also wakes when a dated deferral
        // expires; the calendar ignores deferred items without scheduling that wake.
        if reader != Reader::Board
            && let Some(until) = &row.someday_until
            && reader.precision(until.instant) > now
        {
            if reader == Reader::Personal && until.instant < forever {
                note(until);
            }
            continue;
        }
        let Some(due) = &row.due else {
            buckets.undated.push(&row.id);
            continue;
        };
        let day = reader.precision(due.due_day.instant);
        let at = reader.precision(due.due_at.instant);
        if day > at {
            return Err(INVALID);
        }
        let order = Soonest {
            day: Some(day),
            timed: !due.all_day,
            at: Some(at),
        };
        if at <= now {
            buckets.overdue.push((Reverse(at), &row.id));
        } else if day == today {
            buckets.today.push((order, &row.id));
            note(&due.due_at);
        } else {
            if day <= now {
                return Err(INVALID);
            }
            buckets.later.push((order, &row.id));
            note(&due.due_day);
        }
    }
    Ok(Schedule {
        groups: buckets.ordered().map(|(key, todo_ids)| Group {
            key,
            total_count: todo_ids.len(),
            visible_count: todo_ids.len(),
            todo_ids,
        }),
        next_boundary: next.map(|at| at.formatted(reader)),
        zone: if zone == "Local" { "" } else { zone },
    })
}

/// The host parses the optional boundary and samples the clock. A long step is not a read attempt.
pub fn boundary_wait_ms(boundary_ms: Option<i64>, now_ms: i64, tried: i32) -> Option<i64> {
    const STEP: i64 = 6 * 60 * 60 * 1000;
    let left = boundary_ms?.saturating_sub(now_ms);
    if left > STEP {
        Some(STEP)
    } else if left > 0 {
        Some(left + 1000)
    } else if tried <= 0 {
        Some(1000)
    } else if tried < 3 {
        Some(60_000)
    } else {
        None
    }
}

#[derive(Deserialize)]
#[serde(tag = "operation", rename_all = "snake_case", deny_unknown_fields)]
enum Request<'a> {
    Groups {
        #[serde(deserialize_with = "word")]
        reader: Reader,
        now: Time,
        today: Time,
        zone: String,
        #[serde(borrow)]
        items: Vec<Record<Row<'a>>>,
    },
    Wait {
        boundary_ms: Option<i64>,
        now_ms: i64,
        tried: i32,
    },
    Join {
        groups: Vec<Record<client::Section>>,
        items: Vec<Record<client::Meta>>,
        narrowed: bool,
    },
    Fallback {
        items: Vec<Record<client::Meta>>,
        now_ms: i64,
        tomorrow_ms: i64,
    },
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let request: Record<Request> = serde_json::from_str(json).map_err(|_| INVALID)?;
    match &*request {
        Request::Groups {
            reader,
            now,
            today,
            zone,
            items,
        } => serde_json::to_string(&groups(*reader, *now, *today, zone, items)?),
        Request::Wait {
            boundary_ms,
            now_ms,
            tried,
        } => serde_json::to_string(&boundary_wait_ms(*boundary_ms, *now_ms, *tried)),
        Request::Join {
            groups,
            items,
            narrowed,
        } => serde_json::to_string(&client::join(groups, items, *narrowed)),
        Request::Fallback {
            items,
            now_ms,
            tomorrow_ms,
        } => serde_json::to_string(&client::fallback(items, *now_ms, *tomorrow_ms)?),
    }
    .map_err(|_| "due_groups: invalid result")
}
