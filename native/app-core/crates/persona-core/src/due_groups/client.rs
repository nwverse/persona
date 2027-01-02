//! Joining a hub answer never reclassifies it. Only the older-hub fallback uses the device day.

use super::{Bucket, Buckets, INVALID, Soonest};
use crate::ids_wire::TodoID;
use crate::projection_input::{Record, word};
use serde::{Deserialize, Deserializer, Serialize};
use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet};

// Neither a missing start nor null passes Number.isFinite. In the client's sort,
// subtraction coerces null to zero; a missing key compares equal (NaN). Keep missing
// starts in input order without feeding a non-transitive comparator to Rust's sort.
#[derive(Clone, Copy, Default)]
enum Start {
    #[default]
    Missing,
    Null,
    At(i64),
}

impl<'de> Deserialize<'de> for Start {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        Ok(Option::<i64>::deserialize(d)?.map_or(Self::Null, Self::At))
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub(super) struct Meta {
    id: TodoID,
    has_due: bool,
    done: bool,
    failed_start: bool,
    #[serde(default)]
    someday: bool,
    #[serde(default)]
    all_day: bool,
    due_day_ms: Option<i64>,
    #[serde(default)]
    due_at_ms: Start,
    due_end_ms: Option<i64>,
}

impl Meta {
    fn open(&self) -> bool {
        !self.someday && (!self.done || self.failed_start)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Section {
    #[serde(deserialize_with = "word")]
    key: Bucket,
    total_count: Option<i64>,
    #[serde(rename = "visible_count")]
    _visible_count: Option<i64>,
    todo_ids: Vec<TodoID>,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct Drawn<'a> {
    key: Bucket,
    title_key: &'static str,
    display_count: usize,
    ids: Vec<&'a TodoID>,
}

#[derive(Default, Serialize)]
#[serde(rename_all = "camelCase")]
pub(super) struct Projection<'a> {
    buckets: Vec<Drawn<'a>>,
    bucketed_ids: Vec<&'a TodoID>,
    undated_ids: Vec<&'a TodoID>,
    undated_count: usize,
    used_server_buckets: bool,
}

impl<'a> Projection<'a> {
    fn push(&mut self, key: Bucket, ids: Vec<&'a TodoID>, total: Option<i64>) {
        if ids.is_empty() {
            return;
        }
        let title_key = match key {
            Bucket::Overdue => "todo_due_group_overdue",
            Bucket::DueToday => "todo_due_group_due_today",
            Bucket::Later => "todo_due_group_later",
            Bucket::Unknown => return,
        };
        let display_count = total
            .and_then(|n| usize::try_from(n).ok())
            .unwrap_or_default()
            .max(ids.len());
        self.bucketed_ids.extend(&ids);
        self.buckets.push(Drawn {
            key,
            title_key,
            display_count,
            ids,
        });
    }
}

pub(super) fn join<'a>(groups: &'a [Record<Section>], items: &[Record<Meta>], narrowed: bool) -> Projection<'a> {
    let shown: BTreeMap<_, _> = items
        .iter()
        .filter(|m| !m.id.as_str().is_empty())
        .map(|m| (&m.id, m))
        .collect();
    let mut seen = BTreeSet::new();
    let mut result = Projection {
        used_server_buckets: true,
        ..Projection::default()
    };
    for group in groups.iter().filter(|g| g.key != Bucket::Unknown) {
        let mut ids = vec![];
        for id in &group.todo_ids {
            if let Some(item) = shown.get(id)
                && seen.insert(id)
            {
                ids.push(id);
                if !item.has_due && item.open() {
                    result.undated_ids.push(id);
                }
            }
        }
        result.push(group.key, ids, if narrowed { None } else { group.total_count });
    }
    result.undated_count = result.undated_ids.len();
    result
}

pub(super) fn fallback(items: &[Record<Meta>], now: i64, tomorrow: i64) -> Result<Projection<'_>, &'static str> {
    if tomorrow <= now {
        return Err(INVALID);
    }
    let mut buckets = Buckets::new();
    for item in items.iter().filter(|m| !m.id.as_str().is_empty() && m.open()) {
        let Some(end) = item.due_end_ms.filter(|_| item.has_due) else {
            buckets.undated.push(&item.id);
            continue;
        };
        if end <= now {
            buckets.overdue.push((Reverse(end), &item.id));
        } else {
            // A usable end with no finite start is dated, but can never be due today.
            let at = match item.due_at_ms {
                Start::Missing => None,
                Start::Null => Some(0),
                Start::At(ms) => Some(ms),
            };
            let order = Soonest {
                day: item.due_day_ms.or(at),
                timed: !item.all_day,
                at,
            };
            if matches!(item.due_at_ms, Start::At(ms) if ms < tomorrow) {
                buckets.today.push((order, &item.id));
            } else {
                buckets.later.push((order, &item.id));
            }
        }
    }
    let mut result = Projection {
        undated_ids: buckets.undated.clone(),
        undated_count: buckets.undated.len(),
        ..Projection::default()
    };
    for (key, ids) in buckets.ordered() {
        result.push(key, ids, None);
    }
    Ok(result)
}
