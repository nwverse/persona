//! One manager's pending owner cards, before the counts view's transport budget.
//! Membership follows the asking session, not the row under which it folds.

use std::borrow::Cow;
use std::collections::HashSet;
use std::marker::PhantomData;

use serde::{Deserialize, Serialize};

use crate::ids_wire::{InteractionID, MachineID, SessionID};
use crate::projection_input::{CardDelivery, CardKind, Record, SessionKey, Text, encode_sized, replay_record};
use crate::state::CardOwner;

const INVALID: &str = "persona_cards: invalid input";

// Keep the wire ID types distinct, but don't copy plain strings out of a one-shot snapshot.
#[derive(Default, Deserialize, Eq, Hash, PartialEq, Serialize)]
#[serde(transparent)]
struct Id<'a, T>(#[serde(borrow)] Cow<'a, str>, #[serde(skip)] PhantomData<T>);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Inventory<'a> {
    #[serde(borrow)]
    sessions: Vec<Record<Asker<'a>>>,
    #[serde(borrow)]
    interactions: Vec<Record<Request<'a>>>,
    #[serde(default, borrow)]
    muted: HashSet<Text<'a>>,
}

#[derive(Deserialize)]
struct Key<'a> {
    #[serde(borrow)]
    machine_id: Id<'a, MachineID>,
    #[serde(borrow)]
    session_id: Id<'a, SessionID>,
}

#[derive(Deserialize)]
struct Asker<'a> {
    #[serde(flatten, borrow)]
    key: Key<'a>,
    #[serde(default)]
    assistant: bool,
    #[serde(default)]
    quiet: bool,
    #[serde(default)]
    hidden_in_agents: bool,
    #[serde(default)]
    hidden_by_directory: bool,
    #[serde(default)]
    session_hidden: bool,
}

#[derive(Deserialize)]
struct Request<'a> {
    #[serde(borrow)]
    id: Id<'a, InteractionID>,
    #[serde(default, borrow)]
    machine_id: Id<'a, MachineID>,
    #[serde(default, borrow)]
    session_id: Id<'a, SessionID>,
    kind: CardKind,
    #[serde(default)]
    delegating: bool,
    #[serde(flatten)]
    delivery: CardDelivery,
}

#[derive(Serialize)]
struct Counted<'a> {
    card_ids: Vec<&'a Id<'a, InteractionID>>,
}

impl Inventory<'_> {
    fn encode(&self) -> Result<String, &'static str> {
        let mut eligible = HashSet::with_capacity(self.sessions.len());
        let mut path = String::new();
        for asker in &self.sessions {
            let key = &asker.key;
            if !SessionKey::valid_parts(&key.machine_id.0, &key.session_id.0) {
                return Err(INVALID);
            }
            if asker.hidden_by_directory
                || asker.session_hidden
                || !(asker.assistant || asker.quiet || asker.hidden_in_agents)
            {
                continue;
            }
            if !self.muted.is_empty() {
                // Only the first slash separates the machine. Session IDs are opaque.
                path.clear();
                path.push_str(&key.machine_id.0);
                path.push('/');
                path.push_str(&key.session_id.0);
                if self.muted.contains(path.as_str()) {
                    continue;
                }
            }
            eligible.insert((&key.machine_id, &key.session_id));
        }

        // Interactions are already oldest first. Neither ringing nor mirroring an
        // original into the main conversation changes its place in that sequence.
        let mut card_ids = Vec::new();
        let mut size = 15;
        for card in &self.interactions {
            let sessionless = card.session_id.0.is_empty();
            if card.id.0.trim().is_empty()
                || matches!(&card.kind, CardKind::Unknown(raw) if raw.trim().is_empty())
                || (!sessionless && (card.machine_id.0.trim().is_empty() || card.session_id.0.trim().is_empty()))
            {
                return Err(INVALID);
            }
            let owner = CardOwner::from_delegation(card.kind == CardKind::Question, card.delegating);
            if owner != CardOwner::User || card.delivery.display_copy() {
                continue;
            }
            // Sessionless owner decisions also stay on the separate Agents surface.
            // A missing *named* asker, in contrast, has no known role or visibility.
            if sessionless || eligible.contains(&(&card.machine_id, &card.session_id)) {
                card_ids.push(&card.id);
                size += card.id.0.len() + 3;
            }
        }
        encode_sized(&Counted { card_ids }, size).ok_or(INVALID)
    }
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    let snapshot: Inventory<'_> = replay_record(input).ok_or(INVALID)?;
    snapshot.encode()
}
