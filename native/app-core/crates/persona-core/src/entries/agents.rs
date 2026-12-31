//! Index cards by session before assigning a single task home. Activity uses distinct current bindings, not cards.

use std::collections::{HashMap, HashSet};

use serde::Serialize;

use super::input::{Key, ReviewState, Session, Time, Todo, Workflow};
use super::{Input, Slot, Status};
use crate::ids_wire::TodoID;
use crate::state::{AgentState, CardOwner};

#[derive(Debug, Default, Serialize)]
pub struct Activity {
    pub tasks: u64,
    pub subagents: u64,
    pub workflows: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub phase: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub progress: Option<String>,
}

#[derive(Default)]
struct Background<'a> {
    counts: Activity,
    latest: Option<&'a Workflow>,
    active: bool,
}

impl<'a> Background<'a> {
    fn add(&mut self, session: &'a Session) {
        // Summary counts replace (often absent) details. A legacy raw total includes Agents and workflows;
        // it can establish activity, but not how many independent commands are running.
        let summary = session.waiting.is_some();
        let (mut tasks, mut subagents, mut workflows) = (0, 0, 0);
        let workflow = if summary {
            subagents = u64::from(session.running_subagents.unwrap_or_default());
            workflows = u64::from(session.running_workflows.unwrap_or_default());
            self.active |= session.background_tasks_count.is_none() && session.background_count.unwrap_or_default() > 0;
            session.workflow_progress.as_ref()
        } else {
            for task in session
                .background
                .iter()
                .flatten()
                .filter(|task| task.daemon != Some(true))
            {
                match task.kind.as_str() {
                    "agent" => subagents += 1,
                    "workflow" => workflows += 1,
                    _ => tasks += 1,
                }
            }
            if let Some(children) = &session.subagents {
                subagents = children.iter().filter(|c| c.running).count() as u64;
            }
            session.workflows.as_ref().and_then(|runs| {
                let mut running = runs.iter().filter(|run| run.running);
                workflows = running.clone().count() as u64;
                running.next()
            })
        };
        let children = session.children.as_ref().and_then(|c| c.working).unwrap_or_default();
        self.counts.tasks += session.background_tasks_count.map_or(tasks, u64::from);
        self.counts.subagents += subagents.max(u64::from(children));
        self.counts.workflows += workflows;
        self.active |= session.background_working == Some(true) && session.background_waiting != Some(true);
        if let Some(run) = workflow
            && self.latest.is_none_or(|prior| prior.started_at < run.started_at)
        {
            self.latest = Some(run);
        }
    }

    fn finish(self) -> Option<Activity> {
        let mut counts = self.counts;
        if !self.active && counts.tasks == 0 && counts.subagents == 0 && counts.workflows == 0 {
            return None;
        }
        if let Some(run) = self.latest
            && let Some(phase) = run.phase.as_ref().filter(|phase| !phase.is_empty())
        {
            counts.phase = Some(phase.clone());
            counts.progress = Some(format!(
                "{}/{}{}",
                run.agents_done.unwrap_or_default(),
                run.agents_started.unwrap_or_default(),
                if run.running { "+" } else { "" }
            ));
        }
        Some(counts)
    }
}

impl Session {
    pub(super) fn state(&self) -> AgentState {
        AgentState::from_client(self.state.as_deref(), self.status.as_deref())
    }

    pub(super) fn row_key(&self) -> String {
        format!("agent:{}/{}", self.key.machine_id, self.key.session_id)
    }

    pub(super) fn activity(&self) -> Option<Activity> {
        let mut work = Background::default();
        work.add(self);
        work.finish()
    }

    fn status(&self, multiple: bool) -> Status {
        let state = self.state();
        if state == AgentState::NeedsYou {
            return Status::NeedsYou;
        }
        if state == AgentState::Working || self.starting == Some(true) {
            return if self.background_working == Some(true) {
                Status::Waiting
            } else {
                Status::Working
            };
        }
        let stopped = matches!(state, AgentState::Idle | AgentState::Unread);
        let error = stopped
            && self.turn_error.as_ref().is_some_and(|e| !e.is_empty())
            && !self.work.as_ref().is_some_and(|work| work.deferred == Some(true));
        let waiting = state != AgentState::Unread
            && (self.waiting == Some(true)
                || self.work.as_ref().is_some_and(|w| {
                    w.phase == "blocked" && matches!(w.on.as_deref(), Some("agent" | "external" | "transient"))
                }));
        // A replacement may itself be retrying. A sealed attempt's stale retry record is not a replacement.
        if error {
            if self.turn_error_kind.as_deref() == Some("usage_limit") {
                return Status::UsageLimit;
            }
            if !multiple
                || !waiting
                || self.turn_error_kind.as_deref() == Some("unrecoverable")
                || self.turn_error_code.as_deref() == Some("compaction_sealed")
            {
                return Status::Interrupted;
            }
        }
        if state == AgentState::Unread {
            Status::Unread
        } else if waiting {
            Status::Waiting
        } else {
            Status::FollowUp
        }
    }
}

pub(super) struct Agents<'a> {
    sessions: HashMap<&'a Key, &'a Session>,
    // A pending card without an owner timestamp is held by the Assistant or supervisor.
    cards: HashMap<&'a Key, Option<Time>>,
    homes: HashMap<&'a Key, &'a TodoID>,
}

pub(super) struct Work {
    pub status: Status,
    pub first_ask: Option<Time>,
    pub last: Time,
    pub activity: Option<Activity>,
    // Triage checks active bindings. The entry display and parent grouping also use activity summaries.
    pub active_agent: bool,
    pub live: bool,
}

impl<'a> Agents<'a> {
    pub fn new(input: &'a Input, slots: &[Slot<'a>]) -> Self {
        let sessions: HashMap<_, _> = input.sessions.iter().map(|s| (&s.key, s)).collect();
        let mut cards = HashMap::new();
        for c in &input.interactions {
            if c.mirror_of.as_ref().is_some_and(|id| !id.as_str().is_empty())
                || c.question_source_unavailable == Some(true)
                || matches!(c.answer_delivery.as_deref(), Some("queued" | "unconfirmed"))
            {
                continue;
            }
            let first = cards.entry(&c.key).or_insert(None::<Time>);
            if CardOwner::of(&c.kind, c.delegating == Some(true)) == CardOwner::User {
                *first = Some(first.unwrap_or(c.created_at).min(c.created_at));
            }
        }
        // Oldest card first, using numeric plan slots rather than task ids or the input array's order.
        let mut ordered: Vec<_> = slots.iter().collect();
        ordered.sort_by_key(|s| (s.at, &s.order));
        let mut homes = HashMap::new();
        for slot in ordered {
            if slot.todo.closed() || slot.superseded {
                continue;
            }
            for agent in slot.todo.current() {
                let tied = sessions.get(&agent.key).and_then(|s| s.todo.as_ref());
                let home = homes.entry(&agent.key).or_insert(&slot.todo.id);
                if tied.is_some_and(|tie| tie.id == slot.todo.id) {
                    *home = &slot.todo.id;
                }
            }
        }
        Self { sessions, cards, homes }
    }

    pub fn dock(&self, session: &Session) -> Option<Status> {
        if session.assistant == Some(true) || self.homes.contains_key(&session.key) {
            return None;
        }
        match session.state() {
            AgentState::NeedsYou if self.cards.get(&session.key) == Some(&None) => Some(Status::Working),
            AgentState::NeedsYou => Some(Status::NeedsYou),
            AgentState::Working => Some(Status::Working),
            _ => None,
        }
    }

    pub fn first_ask(&self, session: &Session) -> Time {
        self.cards.get(&session.key).copied().flatten().unwrap_or_default()
    }

    pub fn work(&self, todo: &Todo) -> Work {
        let mut last = todo.last_move();
        let mut background = Background::default();
        let mut background_working = false;
        let mut first_ask = None::<Time>;
        let mut states = HashSet::new();
        let mut seen = HashSet::new();
        let mut shared_ask = false;
        let mut current = todo.current();
        let multiple = current
            .next()
            .is_some_and(|first| current.any(|other| other.key != first.key));
        for agent in todo.current() {
            if !seen.insert(&agent.key) {
                continue;
            }
            let own = self.homes.get(&agent.key).copied() == Some(&todo.id);
            let card = self.cards.get(&agent.key);
            if own && let Some(&Some(at)) = card {
                first_ask = Some(first_ask.unwrap_or(at).min(at));
            }
            let Some(session) = self.sessions.get(&agent.key) else {
                continue;
            };
            last = last
                .max(session.updated_at)
                .max(session.state_since.unwrap_or_default());
            background.add(session);
            if agent.start_error.as_ref().is_some_and(|error| !error.is_empty()) {
                continue;
            }
            background_working |= session.background_working == Some(true);
            let state = match card {
                Some(Some(_)) => Status::NeedsYou,
                Some(None) => Status::Working,
                None => session.status(multiple),
            };
            if !own && state == Status::NeedsYou {
                shared_ask = true;
            } else {
                states.insert(state);
            }
        }
        let activity = background.finish();
        let active_turn = states.contains(&Status::Working) || states.contains(&Status::Waiting);
        let live = activity.is_some() || active_turn;
        let status = if first_ask.is_some() || states.contains(&Status::NeedsYou) {
            Status::NeedsYou
        } else if states.contains(&Status::Interrupted) && !live && todo.review() != ReviewState::Parked {
            Status::Interrupted
        } else if states.contains(&Status::UsageLimit) {
            Status::UsageLimit
        } else if states.contains(&Status::Unread) {
            Status::Unread
        } else if states.contains(&Status::Working) || (shared_ask && states.is_empty()) {
            Status::Working
        } else if states.contains(&Status::Waiting) {
            Status::Waiting
        } else if seen.is_empty() {
            Status::NotStarted
        } else {
            Status::FollowUp
        };
        Work {
            status,
            first_ask,
            last,
            activity,
            active_agent: active_turn || background_working,
            live,
        }
    }
}
