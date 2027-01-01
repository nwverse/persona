//! One device-side D10/D13 transition (`spec/fixtures/counts/views.json`). Managers supply
//! the numbers. The client retains their complete views, not just the fields it can read.

#![forbid(unsafe_code)]

use std::borrow::Cow;
use std::collections::BTreeMap;
use std::marker::PhantomData;

use serde::de::{Error, MapAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;

use crate::ids_wire::HubID;
use crate::projection_input::{Record, word};

#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
struct ManagerId(String);

// Borrow unescaped keys and metadata from the validated raw view. Escaped strings
// are owned; equality and duplicate checks still use the decoded spelling.
#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
struct CountId<'a>(#[serde(borrow)] Cow<'a, str>);

#[derive(Deserialize, PartialEq)]
struct Epoch<'a>(#[serde(borrow)] Cow<'a, str>);

#[derive(Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Request>);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    given: Record<Snapshot>,
    when: Record<Delivery>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    kept: Vec<Record<Row>>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Row {
    hub: HubID,
    manager: ManagerId,
    view: Box<RawValue>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
enum Event {
    Arrived,
    ArrivedEmpty,
    WentOffline,
    Restarted,
    LeftRoster,
    Unavailable,
    Unsupported,
    SignedOut,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Delivery {
    #[serde(deserialize_with = "word")]
    event: Event,
    hub: HubID,
    #[serde(default, deserialize_with = "supplied")]
    manager: Option<ManagerId>,
    #[serde(default, deserialize_with = "supplied")]
    view: Option<Box<RawValue>>,
}

// An explicit `view: null` ends a stream. A missing view on an arrival is a malformed request.
fn supplied<'de, D: Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<Option<T>, D::Error> {
    T::deserialize(d).map(Some)
}

// Read only the required metadata and n for each open-ended count ID. Never rebuild the wire
// object from this index: that would lose future fields, row details and exact JSON numbers.
#[derive(Deserialize)]
struct Index<'a> {
    #[serde(borrow)]
    epoch: Epoch<'a>,
    rev: u64,
    #[serde(rename = "as_of")]
    _as_of: u64,
    #[serde(borrow, rename = "build")]
    _build: Cow<'a, str>,
    #[serde(borrow, deserialize_with = "by_id")]
    counts: BTreeMap<CountId<'a>, Record<Metric>>,
    #[serde(borrow, default, rename = "totals", deserialize_with = "by_id")]
    _totals: BTreeMap<CountId<'a>, u64>,
}

#[derive(Deserialize)]
struct Metric {
    n: u64,
}

// A normal map would silently discard an earlier value of the same ID while forwarding both.
fn by_id<'de, D: Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<BTreeMap<CountId<'de>, T>, D::Error> {
    struct Unique<T>(PhantomData<T>);
    impl<'de, T: Deserialize<'de>> Visitor<'de> for Unique<T> {
        type Value = BTreeMap<CountId<'de>, T>;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("counts by unique id")
        }

        fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
            let mut values = BTreeMap::new();
            while let Some((id, value)) = map.next_entry::<CountId, T>()? {
                if id.0.is_empty() || values.insert(id, value).is_some() {
                    return Err(A::Error::custom("invalid count id"));
                }
            }
            Ok(values)
        }
    }
    d.deserialize_map(Unique(PhantomData))
}

struct View<'a> {
    raw: &'a RawValue,
    index: Record<Index<'a>>,
}

const INVALID: &str = "counts_views: invalid input";

impl<'a> View<'a> {
    fn read(raw: &'a RawValue) -> Result<Self, &'static str> {
        // Match assistantwire.CountsViewMaxBytes on each raw view, not the multi-hub request.
        if raw.get().len() > 16 << 10 {
            return Err("counts_views: oversized view");
        }
        let index: Record<Index> = serde_json::from_str(raw.get()).map_err(|_| INVALID)?;
        if index.epoch.0.is_empty() {
            return Err(INVALID);
        }
        Ok(Self { raw, index })
    }
}

#[derive(Serialize)]
struct Kept<'a> {
    hub: &'a HubID,
    manager: &'a ManagerId,
    view: &'a RawValue,
}

#[derive(Serialize)]
pub struct Projection<'a> {
    kept: Vec<Kept<'a>>,
    totals: BTreeMap<CountId<'a>, u64>,
}

pub fn project(input: &Input) -> Result<Projection<'_>, &'static str> {
    let mut views = BTreeMap::new();
    for row in &input.0.given.kept {
        if row.hub.as_str().trim().is_empty() || row.manager.0.trim().is_empty() {
            return Err(INVALID);
        }
        if views.insert((&row.hub, &row.manager), View::read(&row.view)?).is_some() {
            return Err("counts_views: duplicate source");
        }
    }

    let delivery = &input.0.when;
    let hub = &delivery.hub;
    if hub.as_str().trim().is_empty() {
        return Err(INVALID);
    }
    let source = || {
        let manager = delivery.manager.as_ref().filter(|id| !id.0.trim().is_empty());
        manager.map(|id| (hub, id)).ok_or(INVALID)
    };
    let raw = delivery.view.as_deref();
    if raw.is_some() && !matches!(delivery.event, Event::Arrived | Event::ArrivedEmpty) {
        return Err(INVALID);
    }
    match delivery.event {
        Event::Arrived => {
            let key = source()?;
            let raw = raw.ok_or(INVALID)?;
            if raw.get() != "null" {
                let next = View::read(raw)?;
                if views
                    .get(&key)
                    .is_none_or(|old| old.index.epoch != next.index.epoch || old.index.rev < next.index.rev)
                {
                    views.insert(key, next);
                }
            }
        }
        Event::ArrivedEmpty | Event::WentOffline => {
            source()?;
            if raw.is_some_and(|v| v.get() != "null") {
                return Err(INVALID);
            }
        }
        Event::LeftRoster | Event::Unavailable => {
            views.remove(&source()?);
        }
        Event::Restarted | Event::Unsupported | Event::SignedOut => {
            if delivery.manager.is_some() {
                return Err(INVALID);
            }
            if !matches!(delivery.event, Event::Restarted) {
                views.retain(|(id, _), _| *id != hub);
            }
        }
    }

    let mut kept = Vec::with_capacity(views.len());
    let mut totals = BTreeMap::<CountId<'_>, u64>::new();
    for ((hub, manager), view) in views {
        for (id, metric) in &view.index.counts {
            let total = totals.entry(CountId(id.0.clone())).or_default();
            *total = total.checked_add(metric.n).ok_or("counts_views: total overflow")?;
        }
        kept.push(Kept {
            hub,
            manager,
            view: view.raw,
        });
    }
    Ok(Projection { kept, totals })
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| INVALID)?;
    serde_json::to_string(&project(&input)?).map_err(|_| "counts_views: invalid result")
}
