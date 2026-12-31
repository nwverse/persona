//! Local runtime search over one caller-authorized snapshot (`spec/fixtures/session-search`).
//! The palette's query grammar and scores differ from the Agents list's display filters in `sort`.
//! No transcript loading, permissions, pagination, or client-specific snippets.

#![forbid(unsafe_code)]

mod document;
mod markdown;
mod model;

use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use crate::ids_wire::{InteractionID, MachineID, SessionID};
use crate::search_record::Record;
use crate::state::{AgentState, utc_timestamp};
use document::Session;

/// Pass the complete context with a single query, never the fixture's case list or expectations.
/// Hub records may have additional fields; the projection envelope is closed.
#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Snapshot>);

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    query: String,
    now: Time,
    machines: Vec<Record<Machine>>,
    pins: Record<Pins>,
    interactions: Vec<Record<Interaction>>,
    sessions: Vec<Record<Session>>,
}

#[derive(Debug, Deserialize)]
struct Machine {
    id: MachineID,
    #[serde(default)]
    name: String,
    #[serde(default)]
    hub_id: String,
    #[serde(default)]
    hub_name: String,
}

#[derive(Debug, Deserialize)]
struct Pins {
    sessions: Vec<String>,
    // Pinning a space does not pin its sessions.
    #[serde(default, rename = "spaces")]
    _spaces: Vec<String>,
}

#[derive(Debug, Deserialize)]
struct Interaction {
    id: InteractionID,
    machine_id: MachineID,
    session_id: SessionID,
    folded_under: Option<SessionID>,
    folded_under_machine_id: Option<MachineID>,
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd)]
#[serde(try_from = "String")]
struct Time(i128);

impl TryFrom<String> for Time {
    type Error = &'static str;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        utc_timestamp(&value).map(Self).ok_or("invalid RFC 3339 timestamp")
    }
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Hit {
    pub machine_id: MachineID,
    pub session_id: SessionID,
    pub score: u8,
}

struct Context<'a> {
    names: BTreeMap<&'a MachineID, String>,
    pins: BTreeSet<(&'a str, &'a str)>,
    pending: BTreeSet<(&'a MachineID, &'a SessionID)>,
}

fn valid_machine(id: &str) -> bool {
    !id.trim().is_empty() && !id.contains('/')
}

impl<'a> Context<'a> {
    fn new(input: &'a Snapshot) -> Result<Self, &'static str> {
        let multiple_hubs = input.machines.windows(2).any(|pair| pair[0].hub_id != pair[1].hub_id);
        let mut names = BTreeMap::new();
        for m in &input.machines {
            let hub = if m.hub_name.is_empty() { &m.hub_id } else { &m.hub_name };
            let name = if m.name.is_empty() { m.id.as_str() } else { &m.name };
            let label = if multiple_hubs && !hub.is_empty() {
                format!("{hub} · {name}").to_lowercase()
            } else {
                name.to_lowercase()
            };
            if !valid_machine(m.id.as_str()) || names.insert(&m.id, label).is_some() {
                return Err("invalid or duplicate machine");
            }
        }
        let mut pins = BTreeSet::new();
        for key in &input.pins.sessions {
            // Session IDs are opaque and may themselves contain slashes.
            let (machine, session) = key.split_once('/').ok_or("invalid session pin")?;
            if !valid_machine(machine) || session.trim().is_empty() {
                return Err("invalid session pin");
            }
            pins.insert((machine, session));
        }
        let mut ids = BTreeSet::new();
        let mut pending = BTreeSet::new();
        for card in &input.interactions {
            if card.id.as_str().trim().is_empty() || !ids.insert(&card.id) || !valid_machine(card.machine_id.as_str()) {
                return Err("invalid or duplicate interaction");
            }
            let parent = card.folded_under.as_ref().filter(|id| !id.as_str().is_empty());
            let machine = card
                .folded_under_machine_id
                .as_ref()
                .filter(|id| !id.as_str().is_empty());
            // A question asked outside a session has no searchable row.
            if card.session_id.as_str().is_empty() && parent.is_none() && machine.is_none() {
                continue;
            }
            if card.session_id.as_str().trim().is_empty()
                || machine.is_some_and(|id| parent.is_none() || !valid_machine(id.as_str()))
                || parent.is_some_and(|id| id.as_str().trim().is_empty())
            {
                return Err("invalid interaction home");
            }
            pending.insert((machine.unwrap_or(&card.machine_id), parent.unwrap_or(&card.session_id)));
        }
        Ok(Self { names, pins, pending })
    }
}

#[derive(Default)]
struct Query<'a> {
    machines: Vec<&'a str>,
    projects: Vec<&'a str>,
    harnesses: Vec<&'a str>,
    models: Vec<&'a str>,
    states: Vec<AgentState>,
    pinned: bool,
    errors: bool,
    archived: bool,
    since: Option<Time>,
    terms: Vec<&'a str>,
    phrase: String,
    empty: bool,
}

// ECMAScript trim and /\s+/ include the byte-order mark but not NEXT LINE.
fn web_whitespace(c: char) -> bool {
    c == '\u{feff}' || (c != '\u{85}' && c.is_whitespace())
}

impl<'a> Query<'a> {
    fn parse(raw: &'a str, now: Time) -> Self {
        let mut q = Self {
            empty: true,
            ..Self::default()
        };
        for token in raw.split(web_whitespace).filter(|t| !t.is_empty()) {
            q.empty = false;
            let Some((key, value)) = token.split_once(':').filter(|(_, v)| !v.is_empty()) else {
                q.terms.push(token);
                continue;
            };
            match (key, value) {
                ("machine" | "host", _) => q.machines.push(value),
                ("project" | "repo" | "cwd" | "path", _) => q.projects.push(value),
                ("harness" | "agent" | "launcher", _) => q.harnesses.push(document::cli_alias(value)),
                ("model", _) => q.models.push(value),
                ("is", "pin" | "pinned") => q.pinned = true,
                ("is", "error" | "errors" | "failed" | "blocked") => q.errors = true,
                ("is", "archived") => q.archived = true,
                ("state" | "status" | "is", _) => {
                    let state = AgentState::from_client(Some(value), None);
                    // `state:unknown` is valid, but `is:unknown` and future spellings are literal words.
                    if state == AgentState::Unknown && (key == "is" || value != "unknown") {
                        q.terms.push(token);
                    } else {
                        q.states.push(state);
                    }
                }
                ("since" | "after" | "updated", _) => {
                    let days = match value {
                        "24h" | "1d" | "48h" | "2d" => 1, // Historical palette aliases, not durations.
                        "7d" | "1w" => 7,
                        "30d" | "1m" => 30,
                        _ => {
                            q.terms.push(token);
                            continue;
                        }
                    };
                    // Only the last recognized window applies. The cutoff itself is included.
                    q.since = Some(Time(now.0 - days * 86_400_000_000_000));
                }
                _ => q.terms.push(token),
            }
        }
        q.phrase = q.terms.join(" ");
        q
    }
}

// Go's ListID and the web's runtimeIdentity compare the UTF-8 bytes of an escaped JSON tuple, not
// concatenated path keys, local collation, or the order the machines happened to report their rows.
fn list_id(row: &Session) -> Result<String, &'static str> {
    let id = serde_json::to_string(&(&row.machine_id, &row.session_id)).map_err(|_| "invalid session key")?;
    if !id.contains(['<', '>', '&', '\u{2028}', '\u{2029}']) {
        return Ok(id);
    }
    Ok(id
        .replace('<', "\\u003c")
        .replace('>', "\\u003e")
        .replace('&', "\\u0026")
        .replace('\u{2028}', "\\u2028")
        .replace('\u{2029}', "\\u2029"))
}

/// A rejected snapshot is distinct from a successful search with no hits (`[]`).
pub fn project(input: &Input) -> Result<Vec<Hit>, &'static str> {
    let input = &input.0;
    let context = Context::new(input)?;
    let text = input.query.to_lowercase();
    let query = Query::parse(&text, input.now);
    let mut seen = BTreeSet::new();
    let mut ranked = Vec::new();
    for row in &input.sessions {
        if !row.valid() || !seen.insert((&row.machine_id, &row.session_id)) {
            return Err("invalid or duplicate session");
        }
        if let Some(score) = row.score(&query, &context) {
            let order = (Reverse(score), Reverse(row.updated_at), list_id(row)?);
            let hit = Hit {
                machine_id: row.machine_id.clone(),
                session_id: row.session_id.clone(),
                score,
            };
            ranked.push((order, hit));
        }
    }
    ranked.sort_by(|a, b| a.0.cmp(&b.0));
    Ok(ranked.into_iter().map(|(_, hit)| hit).collect())
}
