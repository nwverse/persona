//! Retained Inbox data stays visible even when a connector is no longer offered.
//! The caller supplies the set of source entries it can display, including false offers.

#![forbid(unsafe_code)]

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids_wire::ConnectorID;
use crate::projection_input::{record, replay_request, web_whitespace};

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Presence,
    Options,
}

type SourceFlags = BTreeMap<ConnectorID, bool>;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Presence {
    offers: SourceFlags,
    stored_sources: Option<SourceFlags>,
}

impl Presence {
    fn visible(mut self) -> Option<SourceFlags> {
        if self.offers.is_empty() || self.offers.keys().any(|id| id.as_str().trim().is_empty()) {
            return None;
        }
        // Missing/null is an older hub, not an empty archive. Never infer absence
        // for an individual entry the manager didn't report either.
        for (id, offered) in &mut self.offers {
            *offered |= self
                .stored_sources
                .as_ref()
                .and_then(|stored| stored.get(id))
                .copied()
                .unwrap_or(true);
        }
        Some(self.offers)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Options {
    source_options: Vec<Value>,
}

#[derive(Serialize)]
struct SourceEntry<'a> {
    source: &'a str,
    source_label: &'a str,
    name: &'a str,
    display_label: &'a str,
}

impl Options {
    fn entries(&self) -> Vec<SourceEntry<'_>> {
        let mut seen = BTreeSet::new();
        self.source_options
            .iter()
            .filter_map(|row| {
                let text = |key: &str| row[key].as_str().unwrap_or_default().trim_matches(web_whitespace);
                let (source, source_label, name) = (text("source"), text("source_label"), text("name"));
                // Match InboxSourceChoiceEntry.key(): names may change, but the first label wins.
                if source.is_empty() || !seen.insert(format!("{source}\0{source_label}")) {
                    return None;
                }
                let display_label = [name, source_label]
                    .into_iter()
                    .find(|s| !s.is_empty())
                    .unwrap_or(source);
                Some(SourceEntry {
                    source,
                    source_label,
                    name,
                    display_label,
                })
            })
            .collect()
    }
}

/// Return visibility by source, or the ordered choices with their display labels.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "inbox_sources: invalid input";
    let (operation, raw) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Presence => {
            serde_json::to_string(&record::<Presence>(raw).and_then(Presence::visible).ok_or(INVALID)?)
        }
        Operation::Options => serde_json::to_string(&record::<Options>(raw).ok_or(INVALID)?.entries()),
    }
    .map_err(|_| INVALID)
}
