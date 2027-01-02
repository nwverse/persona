//! Retained Inbox data stays visible even when a connector is no longer offered.
//! The caller supplies the set of source entries it can display, including false offers.

#![forbid(unsafe_code)]

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::ids_wire::ConnectorID;
use crate::projection_input::{Record, Text, record, replay_request, web_whitespace};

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
            if !*offered {
                *offered = self
                    .stored_sources
                    .as_ref()
                    .and_then(|stored| stored.get(id))
                    .copied()
                    .unwrap_or(true);
            }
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

// The usual shape needs only three strings. Keep the original value decoder for open,
// mixed or duplicate fields: for example a later non-string name clears an earlier name.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Choices<'a> {
    #[serde(borrow)]
    source_options: Vec<Record<Choice<'a>>>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Choice<'a> {
    #[serde(borrow)]
    source: Text<'a>,
    #[serde(borrow)]
    source_label: Option<Text<'a>>,
    #[serde(borrow)]
    name: Option<Text<'a>>,
}

fn entries<'a>(rows: impl Iterator<Item = (&'a str, &'a str, &'a str)>) -> Vec<SourceEntry<'a>> {
    let mut seen = BTreeSet::new();
    rows.filter_map(|(source, label, name)| {
        let source = source.trim_matches(web_whitespace);
        let source_label = label.trim_matches(web_whitespace);
        let name = name.trim_matches(web_whitespace);
        // Split the historical source + NUL + label key at its first NUL. A source
        // containing NUL can collide with a different source and must still do so.
        let key = match source.split_once('\0') {
            Some((head, tail)) => (head, std::borrow::Cow::Owned(format!("{tail}\0{source_label}"))),
            None => (source, std::borrow::Cow::Borrowed(source_label)),
        };
        if source.is_empty() || !seen.insert(key) {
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

/// Return visibility by source, or the ordered choices with their display labels.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "inbox_sources: invalid input";
    let (operation, raw) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Presence => {
            serde_json::to_string(&record::<Presence>(raw).and_then(Presence::visible).ok_or(INVALID)?)
        }
        Operation::Options => {
            if let Some(options) = record::<Choices<'_>>(raw) {
                serde_json::to_string(&entries(options.source_options.iter().map(|row| {
                    (
                        row.source.0.as_ref(),
                        row.source_label.as_ref().map_or("", |s| &s.0),
                        row.name.as_ref().map_or("", |s| &s.0),
                    )
                })))
            } else {
                let options = record::<Options>(raw).ok_or(INVALID)?;
                serde_json::to_string(&entries(options.source_options.iter().map(|row| {
                    let text = |key: &str| row[key].as_str().unwrap_or_default();
                    (text("source"), text("source_label"), text("name"))
                })))
            }
        }
    }
    .map_err(|_| INVALID)
}
