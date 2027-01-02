//! One manager's pending owner cards, before the counts view's transport budget.
//! Membership follows the asking session, not the row under which it folds.

use std::collections::HashSet;

use serde::{Deserialize, Serialize};

use crate::ids_wire::{InteractionID, MachineID, SessionID};
use crate::projection_input::{CardDelivery, CardKind, Record, SessionKey, replay_record};
use crate::state::CardOwner;

const INVALID: &str = "persona_cards: invalid input";

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Inventory {
    sessions: Vec<Record<Asker>>,
    interactions: Vec<Record<Request>>,
    #[serde(default)]
    muted: HashSet<String>,
}

#[derive(Deserialize)]
struct Asker {
    #[serde(flatten)]
    key: SessionKey,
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
struct Request {
    id: InteractionID,
    #[serde(default)]
    machine_id: MachineID,
    #[serde(default)]
    session_id: SessionID,
    kind: CardKind,
    #[serde(default)]
    delegating: bool,
    #[serde(flatten)]
    delivery: CardDelivery,
}

#[derive(Serialize)]
struct Counted<'a> {
    card_ids: Vec<&'a InteractionID>,
}

impl Inventory {
    fn counted(&self) -> Result<Counted<'_>, &'static str> {
        let mut eligible = HashSet::new();
        for asker in &self.sessions {
            let key = &asker.key;
            if !key.valid() {
                return Err(INVALID);
            }
            if !asker.hidden_by_directory
                && !asker.session_hidden
                && (asker.assistant || asker.quiet || asker.hidden_in_agents)
                && (self.muted.is_empty() || !self.muted.contains(&format!("{}/{}", key.machine_id, key.session_id)))
            {
                eligible.insert((&key.machine_id, &key.session_id));
            }
        }

        // Interactions are already oldest first. Neither ringing nor mirroring an
        // original into the main conversation changes its place in that sequence.
        let mut card_ids = Vec::new();
        for card in &self.interactions {
            let sessionless = card.session_id.as_str().is_empty();
            if card.id.as_str().trim().is_empty()
                || matches!(&card.kind, CardKind::Unknown(raw) if raw.trim().is_empty())
                || (!sessionless
                    && (card.machine_id.as_str().trim().is_empty() || card.session_id.as_str().trim().is_empty()))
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
            }
        }
        Ok(Counted { card_ids })
    }
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    let snapshot: Inventory = replay_record(input).ok_or(INVALID)?;
    serde_json::to_string(&snapshot.counted()?).map_err(|_| INVALID)
}
