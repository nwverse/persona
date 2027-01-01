//! Agents' Needs You rows for one manager's complete snapshot (`spec/fixtures/needs-you`).
//! This is the local fallback for a manager without counts or AgentViews, not a replacement for either.
//! As in `fleetcount.badgeRows`, a card suppresses a terminal wait on the *asking* session, whereas
//! mutes, quiet tasks and bot Home Chats apply to the *listed* session after folding.

#![forbid(unsafe_code)]

use std::collections::{BTreeSet, HashMap, HashSet};

use serde::{Deserialize, Serialize};

use crate::ids_wire::{InteractionID, MachineID, SessionID};
use crate::state::{AgentState, CardOwner, utc_timestamp};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Input {
    sessions: Vec<Session>,
    interactions: Vec<Card>,
    mutes: Mutes,
    quiet: BTreeSet<String>,
}

#[derive(Debug, Deserialize)]
struct Mutes {
    sessions: BTreeSet<String>,
    spaces: BTreeSet<String>,
    allowed: BTreeSet<String>,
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

#[derive(Debug, Deserialize)]
struct Bot {
    #[serde(default)]
    home: bool,
}

// Read only the fields this projection owns. In a complete inventory the children themselves tell
// us which waits are real; adding `children.needs_you` would resurrect supervisor-held dialogs.
#[derive(Debug, Deserialize)]
struct Session {
    machine_id: MachineID,
    session_id: SessionID,
    // A manager-sent view is authoritative. Fail back to its reader instead of recalculating it.
    view: Option<serde::de::IgnoredAny>,
    state: Option<String>,
    status: Option<String>,
    state_since: Option<Time>,
    updated_at: Option<Time>,
    space_name: Option<String>,
    folded_under: Option<SessionID>,
    folded_under_machine_id: Option<MachineID>,
    bot: Option<Bot>,
    #[serde(default)]
    assistant: bool,
    #[serde(default)]
    hidden_by_directory: bool,
    #[serde(default)]
    session_hidden: bool,
    #[serde(default)]
    archived: bool,
    #[serde(default)]
    quiet: bool,
    #[serde(default)]
    hidden_in_agents: bool,
}

type Key<'a> = (&'a MachineID, &'a SessionID);

impl Session {
    fn key(&self) -> Key<'_> {
        (&self.machine_id, &self.session_id)
    }

    fn listed(&self) -> bool {
        !self.assistant && !self.hidden_by_directory && !self.session_hidden && !self.archived
    }

    // A side, worker and child all name the same destination via folded_under, even across machines.
    fn parent(&self) -> Option<Key<'_>> {
        let parent = self.folded_under.as_ref().filter(|id| !id.as_str().is_empty())?;
        let machine = self
            .folded_under_machine_id
            .as_ref()
            .filter(|id| !id.as_str().is_empty());
        Some((machine.unwrap_or(&self.machine_id), parent))
    }

    fn suppressed(&self, input: &Input, key: &str) -> bool {
        let mutes = &input.mutes;
        self.quiet
            || self.hidden_in_agents
            || input.quiet.contains(key)
            || mutes.sessions.contains(key)
            || (!mutes.spaces.is_empty()
                && !mutes.allowed.contains(key)
                && self.space_name.as_ref().is_some_and(|space| {
                    !space.is_empty() && mutes.spaces.contains(&format!("{}/{space}", self.machine_id))
                }))
    }
}

// Match proto.AnswerDelivery.AfterAttempt: an unknown delivery is uncertain, never a fresh request.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "snake_case")]
enum AnswerDelivery {
    #[serde(rename = "")]
    Open,
    Queued,
    Unconfirmed,
    InputDraft,
    DialogOpen,
    CodexAnswerGone,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize)]
struct Card {
    id: InteractionID,
    machine_id: MachineID,
    session_id: SessionID,
    kind: String,
    created_at: Option<Time>,
    mirror_of: Option<InteractionID>,
    #[serde(default)]
    delegating: bool,
    #[serde(default)]
    question_source_unavailable: bool,
    answer_delivery: Option<AnswerDelivery>,
}

impl Card {
    // fleetcountadapt.Card drops display copies before recording a card on its asking session.
    fn display_copy(&self) -> bool {
        self.mirror_of.as_ref().is_some_and(|id| !id.as_str().is_empty())
            || self.question_source_unavailable
            || matches!(
                self.answer_delivery,
                Some(AnswerDelivery::Queued | AnswerDelivery::Unconfirmed | AnswerDelivery::Unknown)
            )
    }
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct Row {
    pub id: String,
    pub cards: Vec<InteractionID>,
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Projection {
    pub rows: Vec<Row>,
    pub badge_rows: Vec<Row>,
    pub badge: usize,
    pub header: usize,
    /// Subset of `badge`, not an additional count (`docs/protocol/counts.md`).
    #[serde(skip_serializing_if = "is_zero")]
    pub bot_homes: usize,
}

fn is_zero(n: &usize) -> bool {
    *n == 0
}

/// Resolve each chain once. Missing or unlisted parents leave the visible child its own row.
fn row_hosts(sessions: &[Session], index: &HashMap<Key<'_>, usize>) -> Result<Vec<usize>, &'static str> {
    let mut hosts: Vec<_> = (0..sessions.len()).collect();
    let mut resolved = vec![false; sessions.len()];
    let mut path = Vec::new();
    for start in 0..sessions.len() {
        let mut at = start;
        while !resolved[at] {
            if path.len() == sessions.len() {
                return Err("cyclic session fold");
            }
            path.push(at);
            let Some(&parent) = sessions[at].parent().and_then(|key| index.get(&key)) else {
                break;
            };
            if !sessions[parent].listed() {
                break;
            }
            at = parent;
        }
        for i in path.drain(..) {
            hosts[i] = hosts[at];
            resolved[i] = true;
        }
    }
    Ok(hosts)
}

struct Pending {
    row: Row,
    since: Option<Time>,
    host: Option<usize>,
    owner_wait: bool,
}

/// Cards come first on ties, then cardless dialogs in session order. All sorts are stable; an
/// unknown time sorts first. A row's oldest card always takes precedence over its dialog time.
pub fn project(input: &Input) -> Result<Projection, &'static str> {
    let sessions = &input.sessions;
    // These indexes are lookup-only. Row and card order comes from the input and the stable sorts below.
    let mut index = HashMap::with_capacity(sessions.len());
    for (i, session) in sessions.iter().enumerate() {
        if session.view.is_some() {
            return Err("manager view already present");
        }
        if session.machine_id.as_str().trim().is_empty()
            || session.session_id.as_str().trim().is_empty()
            || index.insert(session.key(), i).is_some()
        {
            return Err("missing or duplicate session key");
        }
    }
    let hosts = row_hosts(sessions, &index)?;
    let mut seen = HashSet::with_capacity(input.interactions.len());
    let mut carded = vec![false; sessions.len()];
    let mut positions = vec![None; sessions.len()];
    let mut rows = Vec::<Pending>::new();
    let mut join = |rows: &mut Vec<Pending>, host: usize, since: Option<Time>| {
        *positions[host].get_or_insert_with(|| {
            let session = &sessions[host];
            rows.push(Pending {
                row: Row {
                    // The same machine/session key is used for mutes after folding.
                    id: ["agent:", session.machine_id.as_str(), "/", session.session_id.as_str()].concat(),
                    cards: Vec::new(),
                },
                since,
                host: Some(host),
                owner_wait: false,
            });
            rows.len() - 1
        })
    };

    let mut cards: Vec<_> = input.interactions.iter().collect();
    cards.sort_by_key(|card| card.created_at);
    for card in cards {
        if card.id.as_str().trim().is_empty()
            || !seen.insert(&card.id)
            || card.kind.trim().is_empty()
            || (!card.session_id.as_str().is_empty()
                && (card.machine_id.as_str().trim().is_empty() || card.session_id.as_str().trim().is_empty()))
        {
            return Err("invalid or duplicate interaction");
        }
        if card.display_copy() {
            continue;
        }
        let owner = CardOwner::of(&card.kind, card.delegating);
        if card.session_id.as_str().is_empty() {
            if owner != CardOwner::Supervisor {
                rows.push(Pending {
                    row: Row {
                        id: format!("card:{}", card.id),
                        cards: vec![card.id.clone()],
                    },
                    since: card.created_at,
                    host: None,
                    owner_wait: owner == CardOwner::User,
                });
            }
            continue;
        }
        let Some(&asker) = index.get(&(&card.machine_id, &card.session_id)) else {
            continue; // A named session outside this list is not a sessionless card.
        };
        // D11: even a supervisor's screen card accounts for the dialog behind it.
        carded[asker] = true;
        if owner == CardOwner::Supervisor || !sessions[asker].listed() {
            continue;
        }
        let at = join(&mut rows, hosts[asker], card.created_at);
        rows[at].row.cards.push(card.id.clone());
        rows[at].owner_wait |= owner == CardOwner::User;
    }
    for (i, session) in sessions.iter().enumerate() {
        if carded[i]
            || !session.listed()
            || AgentState::from_client(session.state.as_deref(), session.status.as_deref()) != AgentState::NeedsYou
        {
            continue;
        }
        let since = session.state_since.or(session.updated_at);
        let at = join(&mut rows, hosts[i], since);
        let row = &mut rows[at];
        if row.row.cards.is_empty() {
            row.since = row.since.min(since);
        }
        row.owner_wait = true;
    }

    rows.sort_by_key(|row| row.since);
    let mut listed = Vec::with_capacity(rows.len());
    let mut badge_rows = Vec::new();
    let mut bot_homes = 0;
    for pending in rows {
        let host = pending.host.map(|i| &sessions[i]);
        if pending.owner_wait
            && !host.is_some_and(|session| {
                let key = pending
                    .row
                    .id
                    .strip_prefix("agent:")
                    .expect("a session host has an agent row");
                session.suppressed(input, key)
            })
        {
            badge_rows.push(pending.row.clone());
            if host
                .and_then(|session| session.bot.as_ref())
                .is_some_and(|bot| bot.home)
            {
                bot_homes += 1;
            }
        }
        listed.push(pending.row);
    }
    let badge = badge_rows.len();
    Ok(Projection {
        rows: listed,
        badge_rows,
        badge,
        header: badge,
        bot_homes,
    })
}
