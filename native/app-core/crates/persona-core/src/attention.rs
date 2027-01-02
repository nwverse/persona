//! Persona Link's settled Needs you summary, without localized text. Input is one manager's
//! complete inventory and the pending cards already announced to its clients. Unlike the
//! Agents list (`needs_you`), this surface neither folds children nor discounts muted rows.

#![forbid(unsafe_code)]

use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use crate::ids_wire::{InteractionID, MachineID, SessionID};
use crate::projection_input::{CardDelivery, CardKind, Record, SessionKey, Time, word};
use crate::state::{AgentState, CardOwner};

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Snapshot>);

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    sessions: Vec<Record<Session>>,
    interactions: Vec<Record<Card>>,
    mutes: Record<Mutes>,
    cap: Option<usize>,
}

#[derive(Debug, Deserialize)]
struct Session {
    #[serde(flatten)]
    key: SessionKey,
    #[serde(deserialize_with = "word")]
    state: AgentState,
    state_since: Option<Time>,
    updated_at: Option<Time>,
    space_name: Option<String>,
    #[serde(default)]
    assistant: bool,
    #[serde(default)]
    quiet: bool,
    #[serde(default)]
    hidden_by_directory: bool,
    #[serde(default)]
    session_hidden: bool,
    #[serde(default)]
    hidden_in_agents: bool,
}

impl Session {
    fn counts(&self) -> bool {
        self.state == AgentState::NeedsYou
            && !self.assistant
            && !self.quiet
            && !self.hidden_by_directory
            && !self.session_hidden
            && !self.hidden_in_agents
    }
}

#[derive(Debug, Deserialize)]
struct Mutes {
    sessions: BTreeSet<String>,
    spaces: BTreeSet<String>,
    #[serde(default)]
    allowed: BTreeSet<String>,
}

impl Mutes {
    fn muted(&self, session: &Session) -> bool {
        let key = &session.key;
        let id = format!("{}/{}", key.machine_id, key.session_id);
        self.sessions.contains(&id)
            || (!self.allowed.contains(&id)
                && session.space_name.as_ref().is_some_and(|space| {
                    !space.is_empty() && self.spaces.contains(&format!("{}/{space}", key.machine_id))
                }))
    }
}

#[derive(Debug, Deserialize)]
struct Card {
    id: InteractionID,
    #[serde(default)]
    machine_id: MachineID,
    #[serde(default)]
    session_id: SessionID,
    kind: CardKind,
    created_at: Option<Time>,
    #[serde(default)]
    delegating: bool,
    #[serde(flatten)]
    delivery: CardDelivery,
}

impl Card {
    fn owner(&self) -> CardOwner {
        CardOwner::from_delegation(self.kind == CardKind::Question, self.delegating)
    }

    fn priority(&self) -> (bool, Time, &InteractionID) {
        // fillLink compares Go time.Time before converting to UnixNano. Missing and
        // explicit zero times tie by ID; other instants keep their chronological order.
        (self.delegating, self.created_at.unwrap_or(GO_ZERO), &self.id)
    }
}

#[derive(Default)]
struct Cards<'a> {
    supervised: bool,
    other: bool,
    handed: bool,
    oldest: Option<&'a Card>,
}

impl<'a> Cards<'a> {
    fn observe(&mut self, card: &'a Card) {
        match card.owner() {
            CardOwner::Supervisor => self.supervised = true,
            CardOwner::Assistant => self.other = true,
            CardOwner::User => {
                self.other = true;
                self.handed = true;
            }
        }
        // A form can ring but cannot represent the row. Prefer a handed card before comparing times.
        if card.kind != CardKind::Elicitation && self.oldest.is_none_or(|old| card.priority() < old.priority()) {
            self.oldest = Some(card);
        }
    }

    fn representative(&self) -> Option<&'a Card> {
        // A handed form beside a delegated question forces a terminal row, not the question.
        self.oldest.filter(|card| !self.handed || !card.delegating)
    }
}

#[derive(Debug, Serialize)]
pub struct Projection<'a> {
    needs_you: usize,
    more: usize,
    items: Vec<Item<'a>>,
}

#[derive(Debug, Serialize)]
struct Item<'a> {
    machine_id: &'a MachineID,
    session_id: &'a SessionID,
    kind: CardKind,
    muted: bool,
    notify: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    interaction_id: Option<&'a InteractionID>,
    #[serde(skip_serializing_if = "Option::is_none")]
    since: Option<String>,
    route: String,
}

// Go's time.Time{} is 0001-01-01T00:00:00Z, independent of the wire offset.
const GO_ZERO: Time = Time(-62_135_596_800 * 1_000_000_000);

// fleetcountadapt.wireTime maps absent, zero and non-representable instants to unknown.
fn instant(time: Option<Time>) -> i64 {
    match time {
        None | Some(GO_ZERO) => 0,
        Some(Time(ns)) => i64::try_from(ns).unwrap_or_default(),
    }
}

/// Count against row state, not card presence. Rank at full precision before rendering UTC seconds.
pub fn project(input: &Input) -> Result<Projection<'_>, &'static str> {
    let snapshot = &input.0;
    let mut seen = BTreeSet::new();
    let mut cards = BTreeMap::new();
    for c in &snapshot.interactions {
        if c.id.as_str().trim().is_empty()
            || !seen.insert(&c.id)
            || matches!(&c.kind, CardKind::Unknown(raw) if raw.trim().is_empty())
        {
            return Err("attention: invalid interaction");
        }
        if c.session_id.as_str().is_empty() || c.delivery.display_copy() {
            continue;
        }
        if c.machine_id.as_str().trim().is_empty() || c.session_id.as_str().trim().is_empty() {
            return Err("attention: invalid asking session");
        }
        cards
            .entry((&c.machine_id, &c.session_id))
            .or_insert_with(Cards::default)
            .observe(c);
    }
    let mut rows = Vec::new();
    let mut sessions = BTreeSet::new();
    for session in &snapshot.sessions {
        let key = &session.key;
        if !key.valid() || !sessions.insert(key) {
            return Err("attention: invalid session identity");
        }
        if !session.counts() {
            continue;
        }
        let group = cards.remove(&(&key.machine_id, &key.session_id)).unwrap_or_default();
        if group.supervised && !group.other {
            continue;
        }
        let card = group.representative();
        let since = match card {
            Some(card) => instant(card.created_at),
            None => match instant(session.state_since) {
                0 => instant(session.updated_at),
                ns => ns,
            },
        };
        rows.push((since, session, card, group.handed));
    }
    rows.sort_by_key(|&(since, session, _, _)| (Reverse(since), &session.key));
    let needs_you = rows.len();
    rows.truncate(snapshot.cap.unwrap_or(20)); // linkwire.AttentionMaxItems
    let mut items = Vec::with_capacity(rows.len());
    for (ns, session, card, handed) in rows {
        let key = &session.key;
        let muted = snapshot.mutes.muted(session);
        let seconds = i128::from(ns.div_euclid(1_000_000_000));
        items.push(Item {
            machine_id: &key.machine_id,
            session_id: &key.session_id,
            kind: card.map_or(CardKind::Screen, |c| c.kind.clone()),
            muted,
            notify: !muted && handed,
            interaction_id: card.map(|c| &c.id),
            since: if ns == 0 {
                None
            } else {
                crate::turns::timestamp_text(seconds * 1_000_000_000)
            },
            route: crate::deep_links::session_path(&key.machine_id, &key.session_id, "")
                .map_err(|_| "attention: invalid session path")?,
        });
    }
    Ok(Projection {
        needs_you,
        more: needs_you - items.len(),
        items,
    })
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| "attention: invalid input")?;
    serde_json::to_string(&project(&input)?).map_err(|_| "attention: invalid result")
}
