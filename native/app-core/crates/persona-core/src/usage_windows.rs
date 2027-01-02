//! Meter visibility on a cached response, not account reconciliation. The manager supplies
//! `hide_stale_windows`; a client must not infer it from a provider, account age or balance.

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};

use crate::projection_input::{Record, Time};
use crate::state::utc_timestamp;

const MAX_AGE_NS: i128 = 3 * 24 * 3600 * 1_000_000_000;

#[derive(Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(transparent)]
pub struct AccountId(String);

#[derive(Deserialize)]
struct Window {
    resets_at: Option<String>,
}

/// Staleness alone does not imply that a meter is hidden. Re-evaluate even a formerly fresh
/// sample at the supplied instant, without changing the cached `stale` flag.
#[derive(Deserialize)]
pub struct Reading {
    stale: Option<bool>,
    stale_at: Option<String>,
}

impl Reading {
    pub fn is_stale(&self, now_ns: i128) -> bool {
        self.stale == Some(true)
            || self
                .stale_at
                .as_deref()
                .and_then(utc_timestamp)
                .is_some_and(|at| now_ns >= at)
    }
}

#[derive(Deserialize)]
struct Account {
    id: AccountId,
    #[serde(flatten)]
    reading: Reading,
    sampled_at: Option<String>,
    hide_stale_windows: Option<bool>,
    windows: Option<Vec<Record<Window>>>,
}

#[derive(Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Snapshot>);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    now: Time,
    accounts: Vec<Record<Account>>,
}

/// One row per input account, in order. Window indices refer to the original row, so hosts
/// can retain identity, labels, exact percentages and future fields without copying private data.
#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Row<'a> {
    pub id: &'a AccountId,
    pub stale: bool,
    pub windows: Vec<usize>,
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Projection<'a> {
    pub visible: Vec<&'a AccountId>,
    pub rows: Vec<Row<'a>>,
}

pub fn project(input: &Input) -> Projection<'_> {
    let now = input.0.now.0;
    let mut visible = Vec::with_capacity(input.0.accounts.len());
    let mut rows = Vec::with_capacity(input.0.accounts.len());
    for account in &input.0.accounts {
        let stale = account.reading.is_stale(now);
        let mut windows = Vec::new();
        // Always report staleness, but only parse the sample time if a window
        // could survive the policy mask. A missing or malformed sample is not old.
        if let Some(candidates) = account.windows.as_deref()
            && !candidates.is_empty()
            && !(stale && account.hide_stale_windows == Some(true))
            && !account
                .sampled_at
                .as_deref()
                .and_then(utc_timestamp)
                .is_some_and(|at| now - at > MAX_AGE_NS)
        {
            for (i, window) in candidates.iter().enumerate() {
                // Web liveAccounts: a missing reset is open-ended; a nonempty reset must be in the future.
                let reset = window.resets_at.as_deref().unwrap_or_default();
                if reset.is_empty() || utc_timestamp(reset).is_some_and(|at| at > now) {
                    windows.push(i);
                }
            }
        }
        if !windows.is_empty() {
            visible.push(&account.id);
        }
        rows.push(Row {
            id: &account.id,
            stale,
            windows,
        });
    }
    Projection { visible, rows }
}

#[derive(Deserialize)]
#[serde(untagged, deny_unknown_fields)]
enum Request {
    Filter(Input),
    Stale { now: Time, account: Record<Reading> },
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let request: Record<Request> = serde_json::from_str(json).map_err(|_| "usage_windows: invalid input")?;
    match &*request {
        Request::Filter(input) => serde_json::to_string(&project(input)),
        Request::Stale { now, account } => serde_json::to_string(&account.is_stale(now.0)),
    }
    .map_err(|_| "usage_windows: invalid result")
}
