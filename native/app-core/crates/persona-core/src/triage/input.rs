//! Only the operation envelope is closed. The nested records are the fields the list SOP reads from
//! the hub, not copies of the whole task, review or session protocols.

use std::collections::{HashMap, HashSet};

use serde::{Deserialize, Deserializer};

use crate::ids_wire::{ConversationID, TodoID};
use crate::projection_input::{Record, SessionKey, Time};
use crate::todo::{ReviewState, normalized_pr, related_keys};

pub(super) const MINUTE: i128 = 60_000_000_000;
pub(super) const DAY: i128 = 24 * 60 * MINUTE;

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(pub(super) Record<Operation>);

#[derive(Debug, Deserialize)]
#[serde(tag = "operation", content = "input", rename_all = "snake_case", deny_unknown_fields)]
pub(super) enum Operation {
    Triage(Record<Single>),
    Groups(Record<List>),
    Related(Record<Related>),
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Single {
    pub now: Time,
    pub sessions: Vec<Record<Session>>,
    pub todo: Box<Record<Todo>>,
    pub restored_at: Option<Time>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct List {
    pub now: Time,
    pub sessions: Vec<Record<Session>>,
    pub todos: Vec<Record<Todo>>,
    pub include_quiet: bool,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Related {
    pub todo: Box<Record<Todo>>,
}

/// A nested nil slice on older snapshots means no records. Never default an absent inventory
/// on the outer request, or a wrong-typed field, to a successful empty list.
fn records<'de, D: Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<Vec<Record<T>>, D::Error> {
    Ok(Option::<Vec<Record<T>>>::deserialize(d)?.unwrap_or_default())
}

#[derive(Debug, Deserialize)]
pub(super) struct Todo {
    pub id: TodoID,
    pub title: String,
    pub origin: Option<ConversationID>,
    pub plan_id: Option<String>,
    pub kind: Option<String>,
    pub quiet: Option<bool>,
    pub created_at: Time,
    pub updated_at: Time,
    pub reopened_at: Option<Time>,
    pub restored_at: Option<Time>,
    pub seen_at: Option<Time>,
    pub done_at: Option<Time>,
    pub done_by: Option<String>,
    pub cancelled_at: Option<Time>,
    pub someday_until: Option<Time>,
    pub due_at: Option<Time>,
    pub due_date: Option<String>,
    pub start_error: Option<String>,
    #[serde(default, deserialize_with = "records")]
    pub agents: Vec<Record<Binding>>,
    pub supervision: Option<Record<Supervision>>,
    pub decision_review: Option<Record<DecisionReview>>,
    pub decision_later: Option<Record<Marker>>,
    pub ask: Option<Record<Ask>>,
    pub delivery: Option<Record<Delivery>>,
    pub pr_url: Option<String>,
    pub pr_status: Option<Record<PrStatus>>,
    #[serde(default, deserialize_with = "records")]
    pub other_prs: Vec<Record<PrStatus>>,
    pub phase: Option<String>,
    pub wait_state: Option<Record<Marker>>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Binding {
    #[serde(flatten)]
    pub key: SessionKey,
    pub start_error: Option<String>,
    pub released_at: Option<Time>,
    pub dismissed_at: Option<Time>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Supervision {
    pub supervisor: Option<ConversationID>,
    pub state: Option<ReviewState>,
    pub updated_at: Option<Time>,
    pub progress: Option<Record<Progress>>,
    #[serde(default, deserialize_with = "records")]
    pub reviews: Vec<Record<Review>>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Progress {
    pub at: Time,
}

#[derive(Debug, Deserialize)]
pub(super) struct Review {
    pub at: Time,
    pub verdict: ReviewState,
    pub recheck_at: Option<Time>,
    pub restate_at: Option<Time>,
    pub owner_response: Option<String>,
}

#[derive(Debug, Deserialize)]
pub(super) struct DecisionReview {
    pub dismissal_id: Option<String>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Ask {
    pub outcome: Option<String>,
    pub verdict: Option<String>,
    pub asked_at: Option<Time>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Delivery {
    pub state: String,
    pub at: Option<Time>,
    pub unblock: Option<String>,
}

#[derive(Debug, Deserialize)]
pub(super) struct PrStatus {
    pub url: String,
    pub state: String,
    pub draft: Option<bool>,
    pub checked_at: Time,
}

#[derive(Debug, Deserialize)]
pub(super) struct Session {
    #[serde(flatten)]
    pub key: SessionKey,
    pub updated_at: Time,
    pub state_since: Option<Time>,
    pub state: Option<String>,
    pub status: Option<String>,
    #[serde(default)]
    pub pending_interactions: u32,
    pub starting: Option<bool>,
    pub start_error: Option<String>,
    pub turn_error: Option<String>,
    pub turn_error_kind: Option<String>,
    pub turn_error_code: Option<String>,
    pub turn_error_resets_at: Option<Time>,
    pub work: Option<Record<Work>>,
    pub background_working: Option<bool>,
    pub background: Option<Vec<Record<Background>>>,
    pub children: Option<Record<Children>>,
    pub workflows: Option<Vec<Record<crate::state::WorkflowRun>>>,
    pub subagents: Option<Vec<Record<crate::state::Subagent>>>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Work {
    pub phase: String,
    pub on: Option<String>,
    pub deferred: Option<bool>,
    pub resets_at: Option<Time>,
    pub by: Option<String>,
    pub wait: Option<String>,
    pub wake_at: Option<Time>,
    pub ci: Option<Record<Marker>>,
    pub closeout: Option<Record<Marker>>,
}

// Only the presence of these objects matters, never their private content.
#[derive(Debug, Deserialize)]
pub(super) struct Marker {}

#[derive(Debug, Deserialize)]
pub(super) struct Background {
    pub daemon: Option<bool>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Children {
    #[serde(default)]
    pub working: u32,
}

pub(super) type Sessions<'a> = HashMap<&'a SessionKey, &'a Session>;

pub(super) fn index(sessions: &[Record<Session>]) -> Result<Sessions<'_>, &'static str> {
    let mut lookup = Sessions::with_capacity(sessions.len());
    for s in sessions {
        if !s.key.valid() || lookup.insert(&s.key, s).is_some() {
            return Err("invalid or duplicate session identity");
        }
    }
    Ok(lookup)
}

pub(super) fn present(value: &Option<String>) -> bool {
    value.as_ref().is_some_and(|s| !s.is_empty())
}

impl Todo {
    pub fn validate(&self) -> Result<(), &'static str> {
        if self.id.as_str().trim().is_empty() || self.agents.iter().any(|a| !a.key.valid()) {
            return Err("invalid task or agent identity");
        }
        Ok(())
    }

    pub fn keys(&self) -> Vec<String> {
        related_keys(&self.title, self.pr_url.as_deref(), self.plan_id.as_deref())
    }

    pub fn open_concern(&self) -> bool {
        self.kind.as_deref() == Some("concern") && self.done_at.is_none()
    }

    pub fn has_open_pr(&self, now: Time) -> bool {
        let current = normalized_pr(self.pr_url.as_deref().unwrap_or_default());
        let fresh = |p: &PrStatus| {
            p.state == "open" && p.draft != Some(true) && (0..=15 * MINUTE).contains(&(now.0 - p.checked_at.0))
        };
        self.pr_status
            .as_ref()
            .is_some_and(|p| !current.is_empty() && fresh(p) && normalized_pr(&p.url) == current)
            || self
                .other_prs
                .iter()
                .any(|p| fresh(p) && normalized_pr(&p.url) != current)
    }
}

impl List {
    pub fn visible(&self) -> Result<Vec<&Todo>, &'static str> {
        let mut ids = HashSet::with_capacity(self.todos.len());
        let mut visible = Vec::with_capacity(self.todos.len());
        for t in &self.todos {
            t.validate()?;
            if !ids.insert(&t.id) {
                return Err("duplicate task identity");
            }
            if self.include_quiet || t.quiet != Some(true) {
                visible.push(&**t);
            }
        }
        Ok(visible)
    }
}
