//! The projection reads one conversation's feed and one manager's inventory. Only the envelope is closed;
//! additive fields on the hub's records (including the content of messages and questions) are not needed here.

use std::collections::{BTreeMap, HashMap, HashSet};

use serde::Deserialize;
use serde::de::IgnoredAny;

use crate::ids_wire::{ConversationID, InteractionID, MachineID, SessionID, TodoID};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Input {
    pub(super) conversation: ConversationID,
    pub(super) conversation_machine: Option<MachineID>,
    pub(super) main: ConversationID,
    pub(super) now: Time,
    pub(super) todos: Vec<Todo>,
    pub(super) sessions: Vec<Session>,
    pub(super) interactions: Vec<Card>,
    pub(super) plans: BTreeMap<String, Plan>,
    /// Caller policy for Main. Absent on older snapshots, where only unscoped plans cross chats.
    pub(super) excluded_cross_chat_spaces: Option<HashSet<String>>,
    pub(super) feed: Vec<FeedItem>,
    #[serde(default)]
    pub(super) views: HashMap<TodoID, View>,
}

/// Nanoseconds, not a lexicographic comparison of possibly fractional timestamps.
#[derive(Clone, Copy, Debug, Default, Deserialize, Eq, Ord, PartialEq, PartialOrd)]
#[serde(try_from = "String")]
pub(super) struct Time(pub i128);

pub(super) const HOUR: i128 = 3_600_000_000_000;

impl TryFrom<String> for Time {
    type Error = &'static str;

    fn try_from(text: String) -> Result<Self, Self::Error> {
        Self::parse(&text).ok_or("expected an RFC 3339 timestamp")
    }
}

impl Time {
    pub fn parse(text: &str) -> Option<Self> {
        if text.ends_with('Z') {
            return crate::state::utc_timestamp(text).map(Self);
        }
        let (local, offset) = text.split_at_checked(text.len().checked_sub(6)?)?;
        let [sign @ (b'+' | b'-'), h1, h2, b':', m1, m2] = *offset.as_bytes() else {
            return None;
        };
        if ![h1, h2, m1, m2].iter().all(u8::is_ascii_digit) {
            return None;
        }
        let hours = (h1 - b'0') * 10 + h2 - b'0';
        let minutes = (m1 - b'0') * 10 + m2 - b'0';
        if hours > 23 || minutes > 59 {
            return None;
        }
        let delta = i128::from(hours) * HOUR + i128::from(minutes) * (HOUR / 60);
        let utc = crate::state::utc_timestamp(&format!("{local}Z"))?;
        Some(Self(if sign == b'+' { utc - delta } else { utc + delta }))
    }
}

#[derive(Debug, Deserialize, Eq, Hash, Ord, PartialEq, PartialOrd)]
pub(super) struct Key {
    pub machine_id: MachineID,
    pub session_id: SessionID,
}

pub(super) type Pair<'a> = (&'a MachineID, &'a SessionID);

impl Key {
    pub fn pair(&self) -> Pair<'_> {
        (&self.machine_id, &self.session_id)
    }

    fn valid(&self) -> bool {
        !self.machine_id.as_str().trim().is_empty()
            && !self.machine_id.as_str().contains('/')
            && !self.session_id.as_str().trim().is_empty()
    }
}

#[derive(Debug, Deserialize)]
pub(super) struct Binding {
    #[serde(flatten)]
    pub key: Key,
    pub released_at: Option<Time>,
    pub start_error: Option<String>,
}

/// Session rows and their cards use the same fold target. Entries snapshots do not enable side folding.
#[derive(Debug, Deserialize)]
pub(super) struct Fold {
    folded_under: Option<SessionID>,
    folded_under_machine_id: Option<MachineID>,
    folded_as: Option<String>,
    folded_side: Option<SessionID>,
}

impl Fold {
    pub fn parent<'a>(&'a self, key: &'a Key) -> Option<Pair<'a>> {
        if self.folded_as.as_deref() == Some("side") {
            return None;
        }
        if let Some(side) = self.folded_side.as_ref().filter(|id| !id.as_str().is_empty()) {
            return Some((&key.machine_id, side));
        }
        let id = self.folded_under.as_ref().filter(|id| !id.as_str().is_empty())?;
        let machine = self
            .folded_under_machine_id
            .as_ref()
            .filter(|id| !id.as_str().is_empty());
        Some((machine.unwrap_or(&key.machine_id), id))
    }
}

#[derive(Debug, Deserialize)]
pub(super) struct Card {
    #[serde(flatten)]
    pub fold: Fold,
    pub id: InteractionID,
    pub kind: String,
    pub mirror_of: Option<InteractionID>,
    #[serde(flatten)]
    pub key: Key,
    pub created_at: Time,
    pub delegating: Option<bool>,
    pub answer_delivery: Option<String>,
    pub question_source_unavailable: Option<bool>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Session {
    #[serde(flatten)]
    pub key: Key,
    #[serde(flatten)]
    pub fold: Fold,
    pub is_subagent: Option<bool>,
    pub awaits_reply: Option<bool>,
    pub view: Option<crate::agent_view_wire::AgentView>,
    pub state: Option<String>,
    pub status: Option<String>,
    pub state_since: Option<Time>,
    pub updated_at: Time,
    pub assistant: Option<bool>,
    pub starting: Option<bool>,
    pub todo: Option<Tie>,
    pub turn_error: Option<String>,
    pub turn_error_kind: Option<String>,
    pub turn_error_code: Option<String>,
    pub work: Option<Work>,
    pub waiting: Option<bool>,
    pub background_working: Option<bool>,
    pub background_waiting: Option<bool>,
    pub background_tasks_count: Option<u32>,
    pub background_count: Option<u32>,
    pub running_subagents: Option<u32>,
    pub running_workflows: Option<u32>,
    pub workflow_progress: Option<Workflow>,
    pub background: Option<Vec<Background>>,
    pub subagents: Option<Vec<crate::state::Subagent>>,
    pub children: Option<Children>,
    pub workflows: Option<Vec<Workflow>>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Tie {
    pub id: TodoID,
}

#[derive(Debug, Deserialize)]
pub(super) struct Work {
    pub phase: String,
    pub on: Option<String>,
    pub deferred: Option<bool>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Background {
    pub kind: String,
    pub daemon: Option<bool>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Children {
    pub working: Option<u32>,
    pub needs_you: Option<u32>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Workflow {
    pub running: bool,
    pub started_at: Option<Time>,
    pub phase: Option<String>,
    pub agents_started: Option<u32>,
    pub agents_done: Option<u32>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Todo {
    pub id: TodoID,
    pub title: String,
    pub origin: Option<ConversationID>,
    pub direction_id: Option<ConversationID>,
    pub effective_direction_id: Option<ConversationID>,
    pub created_at: Time,
    pub updated_at: Time,
    pub restored_at: Option<Time>,
    pub reopened_at: Option<Time>,
    pub due_at: Option<Time>,
    pub someday_until: Option<Time>,
    pub done_at: Option<Time>,
    pub done_by: Option<String>,
    pub cancelled_at: Option<Time>,
    pub seen_at: Option<Time>,
    pub plan_id: Option<String>,
    pub part_of: Option<TodoID>,
    #[serde(default)]
    pub after: Vec<TodoID>,
    pub item_type: Option<String>,
    pub kind: Option<String>,
    pub start_error: Option<String>,
    pub failed_start_superseded: Option<bool>,
    #[serde(default)]
    pub agents: Vec<Binding>,
    pub ask: Option<Ask>,
    pub supervision: Option<Supervision>,
    pub delivery: Option<Delivery>,
    pub view: Option<View>,
    pub wait: Option<Wait>,
    pub pr_url: Option<String>,
    pub pr_status: Option<PrStatus>,
}

#[derive(Debug, Deserialize)]
pub(super) struct View {
    pub phase: Option<String>,
    pub section: Option<String>,
    pub reason: Option<String>,
    pub can_wait: Option<bool>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Wait {
    pub kind: String,
}

#[derive(Debug, Deserialize)]
pub(super) struct PrStatus {
    pub url: String,
    pub state: String,
    pub draft: Option<bool>,
    pub checked_at: Time,
}

#[derive(Debug, Deserialize)]
pub(super) struct Ask {
    pub verdict: Option<String>,
    pub asked_at: Option<Time>,
    pub for_briefing: Option<bool>,
    pub outcome: Option<String>,
    pub question: Option<String>,
    pub options: Option<Vec<IgnoredAny>>,
    pub questions: Option<Vec<IgnoredAny>>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Supervision {
    pub supervisor: Option<ConversationID>,
    pub state: Option<ReviewState>,
    // Old hubs sometimes sent non-dates. They mean "unknown age", never updated_at.
    pub pending_since: Option<String>,
    pub updated_at: Option<Time>,
    pub progress: Option<Progress>,
    pub parked: Option<Parked>,
    #[serde(default)]
    pub reviews: Vec<Review>,
}

// Only the presence of a current hold matters to the tray, not its waiting text or fallback time.
#[derive(Debug, Deserialize)]
pub(super) struct Parked {}

#[derive(Debug, Deserialize)]
pub(super) struct Progress {
    pub at: Option<Time>,
}

#[derive(Clone, Copy, Debug, Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
pub(super) enum ReviewState {
    PendingReview,
    NeedsUser,
    Accepted,
    Cancelled,
    Parked,
    UserCheck,
    #[default]
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize)]
pub(super) struct Review {
    pub verdict: String,
    pub at: Time,
}

#[derive(Debug, Deserialize)]
pub(super) struct Delivery {
    pub state: String,
    pub unblock: Option<String>,
    pub at: Option<Time>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Plan {
    pub id: String,
    pub conversation: ConversationID,
    pub state: String,
    pub created_at: Time,
    pub space: Option<String>,
    pub tasks: Vec<Step>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Step {
    pub todo_id: Option<TodoID>,
    pub permission_deferred: Option<bool>,
    pub error: Option<String>,
}

#[derive(Debug, Deserialize)]
pub(super) struct FeedItem {
    pub id: String,
    pub kind: String,
    pub conversation: ConversationID,
    #[serde(rename = "ref")]
    pub reference: Option<String>,
    pub body: Option<Body>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Body {
    pub sent_at: Option<Time>,
    pub filed_at: Option<Time>,
    pub dismissed_at: Option<Time>,
}

impl Input {
    pub(super) fn validate(&self) -> Result<(), &'static str> {
        if self.conversation.as_str().trim().is_empty() || self.main.as_str().trim().is_empty() {
            return Err("missing conversation identity");
        }
        if self
            .excluded_cross_chat_spaces
            .as_ref()
            .is_some_and(|spaces| spaces.iter().any(|id| id.trim().is_empty()))
        {
            return Err("empty excluded space identity");
        }
        let mut ids = HashSet::new();
        for t in &self.todos {
            if t.id.as_str().trim().is_empty() || !ids.insert(&t.id) || t.agents.iter().any(|a| !a.key.valid()) {
                return Err("invalid or duplicate task identity");
            }
        }
        let mut keys = HashSet::new();
        for s in &self.sessions {
            let missing_state = s.view.is_none() && s.state.is_none() && s.status.is_none();
            if !s.key.valid() || !keys.insert(&s.key) || missing_state {
                return Err("invalid or duplicate session");
            }
        }
        if self.plans.iter().any(|(id, p)| id.trim().is_empty() || *id != p.id) {
            return Err("invalid plan identity");
        }
        let mut cards = HashSet::new();
        for c in &self.interactions {
            if c.id.as_str().trim().is_empty() || c.kind.trim().is_empty() || !c.key.valid() || !cards.insert(&c.id) {
                return Err("invalid or duplicate interaction");
            }
        }
        let mut feed = HashSet::new();
        if self
            .feed
            .iter()
            .any(|item| item.id.trim().is_empty() || !feed.insert(&item.id))
        {
            return Err("invalid or duplicate feed item");
        }
        Ok(())
    }
}
