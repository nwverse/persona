//! The two conversations' own pending requests, not task/Agent rows or badge totals.
//! The caller supplies a single hub snapshot, with the default manager named by `manager`.

#![forbid(unsafe_code)]

use std::collections::{BTreeSet, HashMap, HashSet};

use crate::ids_wire::{InteractionID, MachineID, SessionID};
use crate::projection_input::{CardDelivery, CardKind, Record, SessionKey};
use crate::state::CardOwner;
use serde::{Deserialize, Serialize};

const INVALID: &str = "passed_up_cards: invalid input";

#[derive(Deserialize, PartialEq, Eq, Hash)]
struct ManagerId(String);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input {
    main: SessionID,
    lead: SessionID,
    manager: ManagerId,
    sessions: Vec<Record<Row>>,
    interactions: Vec<Record<Card>>,
    mutes: Option<Record<Mutes>>,
}

#[derive(Deserialize)]
struct Row {
    #[serde(flatten)]
    key: SessionKey,
    manager: Option<ManagerId>,
    #[serde(default)]
    assistant: bool,
    #[serde(default)]
    hidden_by_directory: bool,
    #[serde(default)]
    session_hidden: bool,
    space_name: Option<String>,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct Mutes {
    sessions: BTreeSet<String>,
    spaces: BTreeSet<String>,
    allowed: BTreeSet<String>,
}

impl Mutes {
    fn silenced(&self, key: &SessionKey, asker: Option<&Row>) -> bool {
        if asker.is_some_and(|row| row.hidden_by_directory || row.session_hidden) {
            return true;
        }
        let path = format!("{}/{}", key.machine_id, key.session_id);
        self.sessions.contains(&path)
            || !self.allowed.contains(&path)
                && asker.and_then(|r| r.space_name.as_ref()).is_some_and(|space| {
                    !space.is_empty() && self.spaces.contains(&format!("{}/{space}", key.machine_id))
                })
    }
}

#[derive(Deserialize)]
struct Words {
    what: Option<String>,
    why_now: Option<String>,
    recommend: Option<String>,
    cost: Option<String>,
    reason: Option<String>,
    deadline: Option<String>,
}

impl Words {
    fn present(&self) -> bool {
        [
            &self.what,
            &self.why_now,
            &self.recommend,
            &self.cost,
            &self.reason,
            &self.deadline,
        ]
        .into_iter()
        .flatten()
        .any(|s| !s.trim().is_empty())
    }
}

#[derive(Deserialize)]
struct Card {
    id: InteractionID,
    #[serde(flatten)]
    key: SessionKey,
    manager: Option<ManagerId>,
    kind: CardKind,
    folded_under: Option<SessionID>,
    #[serde(default)]
    delegating: bool,
    delegate: Option<Record<Words>>,
    #[serde(flatten)]
    delivery: CardDelivery,
}

impl Card {
    fn home(&self) -> &SessionID {
        self.folded_under
            .as_ref()
            .filter(|s| !s.as_str().trim().is_empty())
            .unwrap_or(&self.key.session_id)
    }

    fn listed(&self) -> bool {
        // A reviewer-held question remains answerable where asked. A held approval
        // belongs to the supervisor. Mirrors never stand for an extra request.
        CardOwner::from_delegation(self.kind == CardKind::Question, self.delegating) != CardOwner::Supervisor
            && !self.delivery.display_copy()
    }
}

#[derive(Default, Serialize)]
struct Lists<'a> {
    main: Vec<&'a InteractionID>,
    lead: Vec<&'a InteractionID>,
}

// GroupKeys.namespaceOf: this replay's conversation keys belong to the primary hub.
fn local_group(machine: &MachineID) -> bool {
    !machine.as_str().rsplit_once("~g").is_some_and(|(base, suffix)| {
        !base.is_empty()
            && suffix.len() == 8
            && suffix.bytes().all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
    })
}

impl Input {
    fn lists(&self) -> Result<Lists<'_>, &'static str> {
        if self.main.as_str().trim().is_empty()
            || self.lead.as_str().trim().is_empty()
            || self.manager.0.trim().is_empty()
        {
            return Err(INVALID);
        }
        let mut sessions = HashMap::new();
        let mut others = HashSet::new();
        for row in &self.sessions {
            if !row.key.valid() || sessions.insert(&row.key, &**row).is_some() {
                return Err(INVALID);
            }
            if row.assistant
                && local_group(&row.key.machine_id)
                && row.key.session_id != self.main
                && row.manager.as_ref().unwrap_or(&self.manager) == &self.manager
            {
                others.insert(&row.key.session_id);
            }
        }
        let none = Mutes::default();
        let mutes = self.mutes.as_deref().unwrap_or(&none);
        let mut seen = HashSet::new();
        let mut lists = Lists::default();
        for card in &self.interactions {
            let key = &card.key;
            let owner = card.manager.as_ref().unwrap_or(&self.manager);
            if card.id.as_str().trim().is_empty()
                || matches!(&card.kind, CardKind::Unknown(raw) if raw.trim().is_empty())
                || !seen.insert((owner, &card.id))
                || (!key.session_id.as_str().is_empty() && !key.valid())
            {
                return Err(INVALID);
            }
            if !card.listed() || !local_group(&key.machine_id) {
                continue;
            }
            let direct = key.machine_id.as_str() == "hub";
            // Only the original asker is checked for silence. The destination of
            // a fold establishes membership but cannot mute or unmute its child.
            let passed = owner == &self.manager
                && !card.delegating
                && others.contains(card.home())
                && card.delegate.as_deref().is_some_and(Words::present)
                && !mutes.silenced(key, sessions.get(key).copied());
            let sessionless = key.session_id.as_str().is_empty() && owner == &self.manager && !card.delegating;
            let main = direct && key.session_id == self.main || sessionless || passed;
            if main {
                lists.main.push(&card.id);
            }
            if direct && key.session_id == self.lead || self.lead == self.main && main {
                lists.lead.push(&card.id);
            }
        }
        Ok(lists)
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > crate::REPLAY_LIMIT {
        return Err(INVALID);
    }
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| INVALID)?;
    serde_json::to_string(&input.lists()?).map_err(|_| "passed_up_cards: invalid result")
}
