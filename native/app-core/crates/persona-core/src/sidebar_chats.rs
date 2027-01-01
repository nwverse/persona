//! The shared Persona chat sections, before any client-specific attention fold
//! (`spec/fixtures/sidebar-chats`). All references name logical chats in one assistant's snapshot.

#![forbid(unsafe_code)]

use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet, HashMap};

use serde::{Deserialize, Serialize};

use crate::agent_view_wire::{AgentPhase, AgentReason, AgentView};
use crate::ids_wire::{MachineID, SessionID};
use crate::projection_input::{Record, Time};
use crate::state::AgentState;

// A never-saved setting can be missing in a cached snapshot and null in a live one.
// Unlike a lossy decoder, this still rejects values of the wrong type.
fn nullable<'de, T: Deserialize<'de> + Default, D: serde::Deserializer<'de>>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

/// Only the envelope is closed. Assistant settings and session rows can carry other hub fields.
#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Snapshot>);

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    assistant: Record<Assistant>,
    conversations: Vec<Record<Chat>>,
    #[serde(default, deserialize_with = "nullable")]
    running: BTreeSet<SessionID>,
    #[serde(default, deserialize_with = "nullable")]
    needs_you: BTreeSet<SessionID>,
    // Resolved legacy task membership, after excluding chats continued by a task.
    #[serde(default, deserialize_with = "nullable")]
    task_chats: Vec<SessionID>,
    #[serde(default, deserialize_with = "nullable")]
    filed: BTreeMap<SessionID, Vec<SessionID>>,
    recent_limit: Option<usize>,
}

#[derive(Debug, Deserialize)]
struct Assistant {
    machine_id: MachineID,
    main: Option<SessionID>,
    background_supervisor: Option<SessionID>,
    #[serde(default, deserialize_with = "nullable")]
    leaders: Vec<SessionID>,
    #[serde(default, deserialize_with = "nullable")]
    pinned_conversations: Vec<Record<Pin>>,
    #[serde(default, deserialize_with = "nullable")]
    conversation_pins_orthogonal: bool,
    #[serde(default, deserialize_with = "nullable")]
    recent_task_chats: bool,
    #[serde(default, deserialize_with = "nullable")]
    conversation_order: Vec<SessionID>,
    conversation_groups: Option<Vec<Record<SavedGroup>>>,
    #[serde(default, deserialize_with = "nullable")]
    conversation_groups_conditional: bool,
    #[serde(default, deserialize_with = "nullable")]
    conversation_tag_filters: Vec<String>,
}

#[derive(Debug, Deserialize)]
struct Pin {
    conversation_id: SessionID,
    // Routing hint, not part of a pin's logical identity. A chat can move to another machine.
    #[serde(rename = "machine_id")]
    _machine_id: Option<MachineID>,
}

#[derive(Debug, Deserialize)]
struct SavedGroup {
    tag: String,
    color: String,
}

#[derive(Debug, Deserialize)]
struct Chat {
    machine_id: MachineID,
    session_id: SessionID,
    updated_at: Option<Time>,
    origin: Option<String>,
    assistant: Option<bool>,
    space: Option<String>,
    #[serde(default, deserialize_with = "nullable")]
    archived: bool,
    #[serde(default, deserialize_with = "nullable")]
    deleted: bool,
    #[serde(default, deserialize_with = "nullable")]
    unlisted: bool,
    #[serde(default, deserialize_with = "nullable")]
    listed_in_agents: bool,
    #[serde(default, deserialize_with = "nullable")]
    tags: Vec<String>,
    view: Option<Record<AgentView>>,
    state: Option<String>,
    status: Option<String>,
    pending_interactions: Option<u32>,
    awaits_reply: Option<bool>,
    start_error: Option<String>,
    start_error_code: Option<String>,
    turn_error: Option<String>,
    turn_error_kind: Option<String>,
    turn_error_resets_at: Option<Time>,
    work: Option<Record<Work>>,
}

#[derive(Debug, Deserialize)]
struct Work {
    resets_at: Option<Time>,
}

#[derive(Debug, Default, Eq, PartialEq, Serialize)]
pub struct Projection<'a> {
    pub directions: Vec<&'a SessionID>,
    pub pinned: Vec<&'a SessionID>,
    pub groups: Vec<Group<'a>>,
    pub waiting: Vec<&'a SessionID>,
    pub recent: Vec<&'a SessionID>,
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Group<'a> {
    pub tag: &'a str,
    pub color: &'a str,
    pub chats: Vec<&'a SessionID>,
}

impl Assistant {
    fn groups(&self) -> Vec<Group<'_>> {
        if let Some(saved) = &self.conversation_groups {
            return saved
                .iter()
                .map(|g| Group {
                    tag: &g.tag,
                    color: &g.color,
                    chats: vec![],
                })
                .collect();
        }
        // With no saved list, a conditional manager uses its first 20 filters verbatim. Older
        // managers have display-only filters: trim, skip blanks and keep the first of each, uncapped.
        const COLORS: [&str; 8] = ["blue", "green", "amber", "orange", "pink", "purple", "teal", "gray"];
        let mut groups = vec![];
        let mut seen = BTreeSet::new();
        for raw in &self.conversation_tag_filters {
            let tag = if self.conversation_groups_conditional {
                if groups.len() == 20 {
                    break;
                }
                raw.as_str()
            } else {
                let tag = raw.trim();
                if tag.is_empty() || !seen.insert(tag) {
                    continue;
                }
                tag
            };
            groups.push(Group {
                tag,
                color: COLORS[groups.len() % COLORS.len()],
                chats: vec![],
            });
        }
        groups
    }
}

enum Attention {
    Waiting,
    RunningOrUnread,
    Ordinary,
}

impl Chat {
    fn listed(&self) -> bool {
        !self.archived
            && !self.deleted
            && !self.unlisted
            && !self.listed_in_agents
            && self.assistant != Some(false)
            && self.space.as_deref().is_none_or(str::is_empty)
            && self.origin.as_deref() != Some("aside")
    }

    fn attention(&self, snapshot: &Snapshot) -> Result<Attention, &'static str> {
        if snapshot.assistant.conversation_pins_orthogonal && snapshot.needs_you.contains(&self.session_id) {
            return Ok(Attention::Waiting);
        }
        let running = snapshot.running.contains(&self.session_id);
        // A current view supersedes stale state, status and reply flags.
        if let Some(view) = &self.view {
            return Ok(match (&view.phase, &view.reason) {
                (AgentPhase::Unknown(_), _) if !running => Attention::Ordinary,
                (AgentPhase::Unknown(_), _) => Attention::RunningOrUnread,
                (AgentPhase::NeedsYou, _) | (_, Some(AgentReason::Asks(_))) => Attention::Waiting,
                (AgentPhase::Working, _) | (_, Some(AgentReason::Unseen(_))) => Attention::RunningOrUnread,
                _ if running => Attention::RunningOrUnread,
                _ => Attention::Ordinary,
            });
        }

        // With no view, explicit state wins over old status and card inference. A stale
        // awaits_reply flag on a working, stopped-on-error or still-carded turn is not an ask.
        let explicit = self.state.as_deref().filter(|s| !s.trim().is_empty());
        let state = AgentState::from_client(explicit, self.status.as_deref());
        let cards = self.pending_interactions.unwrap_or_default() > 0;
        let turn_error = self.turn_error.as_deref().is_some_and(|s| !s.is_empty())
            && self.turn_error_kind.as_deref() != Some("stopped");
        let failed = turn_error
            || self.start_error.as_deref().is_some_and(|s| !s.is_empty())
            || self.start_error_code.as_deref().is_some_and(|s| !s.is_empty());
        let asks = self.awaits_reply == Some(true)
            && matches!(state, AgentState::Idle | AgentState::Unread)
            && !cards
            && !failed;
        if state == AgentState::NeedsYou || (explicit.is_none() && cards) || asks {
            return Ok(Attention::Waiting);
        }
        if running || state == AgentState::Working {
            return Ok(Attention::RunningOrUnread);
        }
        if state != AgentState::Unread || (explicit.is_none() && failed) {
            return Ok(Attention::Ordinary);
        }
        if turn_error && self.turn_error_kind.as_deref() == Some("usage_limit") {
            // Web hides the unread dot until reset plus a grace period. A dated reset needs
            // a clock, which this contract does not have. Leave it to the native reader.
            if self.turn_error_resets_at.is_some() || self.work.as_ref().is_some_and(|w| w.resets_at.is_some()) {
                return Err("sidebar usage limit requires a timed reader");
            }
            return Ok(Attention::Ordinary);
        }
        Ok(Attention::RunningOrUnread)
    }
}

impl Snapshot {
    fn open_chats(&self) -> Result<HashMap<&str, &Chat>, &'static str> {
        let a = &self.assistant;
        let mut references = a
            .main
            .iter()
            .chain(&a.background_supervisor)
            .chain(&a.leaders)
            .chain(&a.conversation_order)
            .chain(a.pinned_conversations.iter().map(|pin| &pin.conversation_id))
            .chain(&self.running)
            .chain(&self.needs_you)
            .chain(&self.task_chats)
            .chain(self.filed.keys())
            .chain(self.filed.values().flatten());
        if a.machine_id.as_str().trim().is_empty() || references.any(|id| id.as_str().trim().is_empty()) {
            return Err("blank sidebar identity");
        }
        // Lookup only. The final sort includes the unique session ID even for equal timestamps.
        let mut chats = HashMap::with_capacity(self.conversations.len());
        for row in &self.conversations {
            if row.machine_id.as_str().trim().is_empty()
                || row.session_id.as_str().trim().is_empty()
                || chats.insert(row.session_id.as_str(), &**row).is_some()
            {
                return Err("invalid or duplicate sidebar conversation");
            }
        }
        chats.retain(|_, row| row.listed() && Some(&row.session_id) != a.main.as_ref());
        Ok(chats)
    }
}

/// Arrange one snapshot. Each drawn row is consumed once, except that an unpinned direction in
/// orthogonal mode is just another candidate for a group, Waiting or Recent.
pub fn project(input: &Input) -> Result<Projection<'_>, &'static str> {
    let snapshot = &input.0;
    let a = &snapshot.assistant;
    let mut open = snapshot.open_chats()?;
    let mut out = Projection {
        groups: a.groups(),
        ..Projection::default()
    };
    let leaders: BTreeSet<_> = a.leaders.iter().collect();
    let mut filed = BTreeSet::new();
    let mut show_direction = |id: &SessionID| {
        if let Some(children) = snapshot.filed.get(id) {
            filed.extend(children);
        }
    };
    if !a.conversation_pins_orthogonal {
        for id in &a.leaders {
            if Some(id) != a.background_supervisor.as_ref() && open.remove(id.as_str()).is_some() {
                out.directions.push(id);
                show_direction(id);
            }
        }
    }
    // Resolve before filtering scheduled chats. Removing the row also deduplicates repeated pins.
    for pin in &a.pinned_conversations {
        let id = pin.conversation_id.as_str().trim();
        if Some(id) != a.background_supervisor.as_ref().map(SessionID::as_str)
            && let Some(row) = open.remove(id)
        {
            out.pinned.push(&row.session_id);
            if leaders.contains(&row.session_id) {
                show_direction(&row.session_id);
            }
        }
    }

    // Normalize preferences like the hub: if a stale list repeats a row, its first place wins.
    let mut rank = HashMap::with_capacity(a.conversation_order.len());
    for (i, id) in a.conversation_order.iter().enumerate() {
        rank.entry(id.as_str().trim()).or_insert(i);
    }
    let tasks: BTreeSet<_> = snapshot.task_chats.iter().map(|id| id.as_str().trim()).collect();
    let mut rows = Vec::with_capacity(open.len());
    rows.extend(
        open.into_values()
            .filter(|row| {
                if a.recent_task_chats {
                    return true;
                }
                if Some(&row.session_id) == a.background_supervisor.as_ref() {
                    return false;
                }
                match row.origin.as_deref().unwrap_or_default().trim() {
                    "task" => false,
                    "" => !tasks.contains(row.session_id.as_str().trim()),
                    _ => true,
                }
            })
            .map(|row| {
                let position = rank.get(row.session_id.as_str()).copied().unwrap_or(usize::MAX);
                // Unlike session search, the shared sidebar breaks ties at millisecond precision.
                let updated = Reverse(row.updated_at.map(|time| time.0.div_euclid(1_000_000)));
                (position, updated, row)
            }),
    );
    rows.sort_unstable_by_key(|&(position, updated, row)| (position, updated, &row.session_id));

    let mut group_index = BTreeMap::new();
    for (index, group) in out.groups.iter().enumerate() {
        group_index.entry(group.tag).or_insert(index);
    }
    let mut remaining = match snapshot.recent_limit {
        None => 5,
        Some(0) => usize::MAX,
        Some(n) => n,
    };
    for (_, _, row) in rows {
        let id = &row.session_id;
        if let Some(&index) = row.tags.iter().filter_map(|tag| group_index.get(tag.as_str())).min() {
            out.groups[index].chats.push(id);
            continue;
        }
        match row.attention(snapshot)? {
            Attention::Waiting => out.waiting.push(id),
            _ if filed.contains(id) => continue,
            Attention::RunningOrUnread => out.recent.push(id),
            Attention::Ordinary if remaining > 0 => {
                remaining -= 1;
                out.recent.push(id);
            }
            Attention::Ordinary => (),
        }
    }
    Ok(out)
}
