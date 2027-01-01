//! Replay the side-session contract in `spec/fixtures/side-fold`. A full inventory has
//! already computed each session's own state. A page also carries its placements and counts.

#![forbid(unsafe_code)]

use std::collections::{BTreeMap, HashMap, HashSet};

use serde::{Deserialize, Deserializer, Serialize};

use crate::ids_wire::{InteractionID, MachineID, SessionID};
use crate::projection_input::{Record, SessionKey};
use crate::state::AgentState;

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Snapshot>);

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    sessions: Vec<Record<Session>>,
    interactions: Vec<Record<Interaction>>,
    #[serde(default)]
    paged: bool,
}

// Only the envelope is closed. Titles, times and question bodies do not affect this projection.
#[derive(Debug, Deserialize)]
struct Session {
    #[serde(flatten)]
    key: SessionKey,
    #[serde(deserialize_with = "state")]
    state: AgentState,
    #[serde(default)]
    awaits_reply: bool,
    #[serde(default)]
    archived: bool,
    #[serde(default)]
    assistant: bool,
    #[serde(default)]
    is_subagent: bool,
    parent_machine_id: Option<MachineID>,
    parent_session_id: Option<SessionID>,
    asking_parent_session_id: Option<SessionID>,
    root_session_id: Option<SessionID>,
    parent_agent_id: Option<SessionID>,
    #[serde(default)]
    agent_introduced: bool,
    subagent_origin: Option<String>,
    agent: Option<String>,
    source_kind: Option<String>,
    parent_thread_id: Option<String>,
    space_kind: Option<String>,
    space_id: Option<String>,
    slot_id: Option<String>,
    pane_index: Option<i32>,
    #[serde(flatten)]
    placement: Placement,
    children: Option<Record<Children>>,
}

fn state<'de, D: Deserializer<'de>>(d: D) -> Result<AgentState, D::Error> {
    let raw = String::deserialize(d)?;
    Ok(AgentState::from_client(Some(&raw), None))
}

#[derive(Debug, Deserialize)]
struct Interaction {
    id: InteractionID,
    #[serde(flatten)]
    key: SessionKey,
    #[serde(flatten)]
    placement: Placement,
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum FoldedAs {
    Side,
    Worker,
    #[serde(other)]
    Unknown,
}

// The snapshot owns each ID. A computed placement only points back into that snapshot.
#[derive(Clone, Copy, Debug, Deserialize, Serialize)]
struct Placement<T = SessionID> {
    #[serde(skip_serializing_if = "Option::is_none")]
    folded_under: Option<T>,
    #[serde(skip_serializing_if = "Option::is_none")]
    folded_as: Option<FoldedAs>,
    #[serde(skip_serializing_if = "Option::is_none")]
    folded_side: Option<T>,
}

impl Placement {
    // For page lookups only: an empty ID means absent. Pages never emit a fold delta.
    fn borrowed(&self) -> Placement<&SessionID> {
        Placement {
            folded_under: present(&self.folded_under),
            folded_as: self.folded_as,
            folded_side: present(&self.folded_side),
        }
    }
}

impl Default for Placement<&SessionID> {
    fn default() -> Self {
        Self {
            folded_under: None,
            folded_as: None,
            folded_side: None,
        }
    }
}

fn zero(n: &usize) -> bool {
    *n == 0
}

#[derive(Clone, Copy, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
struct Children {
    total: usize,
    #[serde(skip_serializing_if = "zero")]
    working: usize,
    #[serde(skip_serializing_if = "zero")]
    needs_you: usize,
    #[serde(skip_serializing_if = "zero")]
    workers: usize,
    #[serde(skip_serializing_if = "zero")]
    sides: usize,
    #[serde(skip_serializing_if = "zero")]
    sides_working: usize,
    #[serde(skip_serializing_if = "zero")]
    sides_needs_you: usize,
    #[serde(skip_serializing_if = "zero")]
    sides_unread: usize,
}

impl Children {
    fn count(&mut self, kind: Option<FoldedAs>, state: AgentState) {
        self.total += 1;
        self.working += usize::from(state == AgentState::Working);
        self.needs_you += usize::from(state == AgentState::NeedsYou);
        match kind {
            Some(FoldedAs::Worker) => self.workers += 1,
            Some(FoldedAs::Side) => {
                self.sides += 1;
                self.sides_working += usize::from(state == AgentState::Working);
                self.sides_needs_you += usize::from(state == AgentState::NeedsYou);
                self.sides_unread += usize::from(state == AgentState::Unread);
            }
            None | Some(FoldedAs::Unknown) => {}
        }
    }

    fn state(&self, own: AgentState, awaits_reply: bool) -> AgentState {
        use AgentState::{Idle, NeedsYou, Unread, Working};
        if own == NeedsYou || self.needs_you > 0 {
            NeedsYou
        } else if self.working > 0 && own != Unread && !(own == Idle && awaits_reply) {
            Working
        } else if self.sides_unread > 0 && own != Working {
            Unread
        } else {
            own
        }
    }
}

#[derive(Debug, Default, Serialize)]
struct Fold<'a> {
    #[serde(flatten)]
    placement: Placement<&'a SessionID>,
    #[serde(skip_serializing_if = "Option::is_none")]
    children: Option<Children>,
}

#[derive(Debug, Serialize)]
struct Row {
    id: String,
    state: AgentState,
}

#[derive(Debug, Serialize)]
struct Card<'a> {
    id: &'a InteractionID,
    home: String,
    chat: String,
}

#[derive(Debug, Default, Serialize)]
pub struct Projection<'a> {
    fold: BTreeMap<String, Fold<'a>>,
    rows: Vec<Row>,
    cards: Vec<Card<'a>>,
}

type Index<'a> = HashMap<(&'a MachineID, &'a SessionID), usize>;
type Tab<'a> = (&'a MachineID, &'a str, &'a str, &'a str);

fn present(id: &Option<SessionID>) -> Option<&SessionID> {
    id.as_ref().filter(|id| !id.as_str().is_empty())
}

impl Session {
    fn has_public_ancestry(&self) -> bool {
        present(&self.parent_session_id).is_some()
            || present(&self.root_session_id).is_some_and(|id| *id != self.key.session_id)
    }

    fn child(&self) -> bool {
        self.is_subagent || self.has_public_ancestry() || present(&self.asking_parent_session_id).is_some()
    }

    // Match the hub's indexed Subagent bit. A private thread ID can establish delegation but
    // cannot name a public fold parent. An asking-parent link alone is not delegation.
    fn subagent(&self) -> bool {
        self.is_subagent
            || (self.agent.as_deref() == Some("codex")
                || self.source_kind.as_ref().is_some_and(|s| s.starts_with("codex_")))
                && (self.has_public_ancestry() || self.parent_thread_id.as_ref().is_some_and(|id| !id.is_empty()))
    }

    fn introduced_pane(&self) -> bool {
        self.agent_introduced || self.subagent_origin.as_ref().is_some_and(|s| !s.is_empty()) || self.subagent()
    }

    fn listed(&self) -> bool {
        !self.archived || self.assistant
    }

    fn tab(&self) -> Option<Tab<'_>> {
        let space = self.space_id.as_deref()?;
        let slot = self.slot_id.as_deref()?;
        (!self.assistant && self.state != AgentState::Offline && !space.is_empty() && !slot.is_empty()).then_some((
            &self.key.machine_id,
            self.space_kind.as_deref().unwrap_or_default(),
            space,
            slot,
        ))
    }
}

// Each row gets at most one edge. Even an orphan child is not a side or a tab member. Determine
// sides before electing leads: a side in pane zero cannot take or invalidate the lead's seat.
fn parents(rows: &[Record<Session>], index: &Index<'_>) -> Vec<Option<(usize, Option<FoldedAs>)>> {
    let mut edges = vec![None; rows.len()];
    let mut leads = HashMap::new();
    let mut workers = Vec::new();
    for (i, s) in rows.iter().enumerate() {
        if !s.listed() {
            continue;
        }
        let listed = |id: &SessionID| {
            index
                .get(&(&s.key.machine_id, id))
                .copied()
                .filter(|&p| p != i && rows[p].listed())
        };
        if s.child() {
            // This contract has no cross-machine placement. Never take a local namesake instead.
            if s.parent_machine_id
                .as_ref()
                .is_some_and(|id| !id.as_str().is_empty() && *id != s.key.machine_id)
            {
                continue;
            }
            edges[i] = [&s.parent_session_id, &s.asking_parent_session_id, &s.root_session_id]
                .into_iter()
                .filter_map(present)
                .find_map(listed)
                .map(|p| (p, None));
        } else if let Some(p) = present(&s.parent_agent_id)
            .and_then(listed)
            .filter(|&p| s.assistant == rows[p].assistant)
        {
            edges[i] = Some((p, Some(FoldedAs::Side)));
        } else if let Some(tab) = s.tab() {
            if s.pane_index == Some(0) {
                leads.entry(tab).and_modify(|lead| *lead = None).or_insert(Some(i));
            } else if s.introduced_pane() {
                workers.push((i, tab));
            }
        }
    }
    for (i, tab) in workers {
        if let Some(&Some(p)) = leads.get(&tab) {
            edges[i] = Some((p, Some(FoldedAs::Worker)));
        }
    }
    edges
}

fn fold<'a>(rows: &'a [Record<Session>], index: &Index<'_>) -> Vec<Fold<'a>> {
    // Traverse *down* from roots. A cycle and all rows leading into it are unreachable, so none
    // of them get a placement or rollup. Each row has at most one parent: reuse that edge's
    // slot for the next sibling. Traversal order is immaterial; emission still uses row order.
    let mut below = vec![None; rows.len()];
    let mut stack = Vec::new();
    let mut siblings = parents(rows, index);
    for (i, edge) in siblings.iter_mut().enumerate() {
        if let Some((parent, kind)) = *edge {
            *edge = below[parent].replace((i, kind));
        } else {
            stack.push((i, i, None::<&SessionID>));
        }
    }
    let mut folds: Vec<_> = rows.iter().map(|_| Fold::default()).collect();
    while let Some((node, root, side)) = stack.pop() {
        let mut next = below[node];
        while let Some((i, kind)) = next {
            next = siblings[i];
            folds[root].children.get_or_insert_default().count(kind, rows[i].state);
            let is_side = kind == Some(FoldedAs::Side);
            folds[i].placement = Placement {
                folded_under: Some(&rows[root].key.session_id),
                folded_as: kind,
                folded_side: if is_side { None } else { side },
            };
            stack.push((i, root, if is_side { Some(&rows[i].key.session_id) } else { side }));
        }
    }
    folds
}

fn route(machine: &MachineID, session: &SessionID) -> String {
    let mut key = String::with_capacity(machine.as_str().len() + 1 + session.as_str().len());
    key.push_str(machine.as_str());
    key.push('/');
    key.push_str(session.as_str());
    key
}

/// A page uses its existing rollup and publishes no fold delta. Both lists retain input order.
pub fn project(input: &Input) -> Result<Projection<'_>, &'static str> {
    let snapshot = &input.0;
    let sessions = &snapshot.sessions;
    let mut index = Index::with_capacity(sessions.len());
    for (i, s) in sessions.iter().enumerate() {
        if !s.key.valid() || index.insert((&s.key.machine_id, &s.key.session_id), i).is_some() {
            return Err("invalid or duplicate session");
        }
    }
    let folds = if snapshot.paged {
        sessions
            .iter()
            .map(|s| Fold {
                placement: s.placement.borrowed(),
                children: s.children.as_deref().copied(),
            })
            .collect()
    } else {
        fold(sessions, &index)
    };
    let mut out = Projection {
        cards: Vec::with_capacity(snapshot.interactions.len()),
        ..Projection::default()
    };
    let mut ids = HashSet::with_capacity(snapshot.interactions.len());
    for ix in &snapshot.interactions {
        if !ix.key.valid() || ix.id.as_str().trim().is_empty() || !ids.insert(&ix.id) {
            return Err("invalid or duplicate interaction");
        }
        let SessionKey { machine_id, session_id } = &ix.key;
        let placement = if snapshot.paged && present(&ix.placement.folded_under).is_some() {
            ix.placement.borrowed()
        } else {
            index
                .get(&(machine_id, session_id))
                .map(|&i| folds[i].placement)
                .unwrap_or_default()
        };
        let home = placement.folded_under.unwrap_or(session_id);
        let chat = placement
            .folded_side
            .unwrap_or(if placement.folded_as == Some(FoldedAs::Side) {
                session_id
            } else {
                home
            });
        out.cards.push(Card {
            id: &ix.id,
            home: route(machine_id, home),
            chat: route(machine_id, chat),
        });
    }
    for (s, f) in sessions.iter().zip(folds) {
        let under = f.placement.folded_under;
        // A page may carry an old placement after its parent left the list. Only hide a row
        // behind a parent we still hold; the card's destination is a separate wire fact.
        let folded = under.is_some_and(|parent| {
            parent != &s.key.session_id
                && index
                    .get(&(&s.key.machine_id, parent))
                    .is_some_and(|&p| sessions[p].listed())
        });
        // Modern roots lists keep a subagent's pending card reachable, never a second root row.
        if s.listed() && !s.subagent() && !folded {
            let state = f.children.map_or(s.state, |c| c.state(s.state, s.awaits_reply));
            out.rows.push(Row {
                id: route(&s.key.machine_id, &s.key.session_id),
                state,
            });
        }
        if !snapshot.paged && (under.is_some() || f.children.is_some()) {
            out.fold.insert(route(&s.key.machine_id, &s.key.session_id), f);
        }
    }
    Ok(out)
}

/// Use the same request decoder in every binding. Errors must never include private snapshot text.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| "side_fold: invalid input")?;
    let projection = project(&input).map_err(|_| "side_fold: invalid snapshot")?;
    serde_json::to_string(&projection).map_err(|_| "side_fold: invalid result")
}
