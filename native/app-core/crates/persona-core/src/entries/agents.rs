//! Index cards by session before assigning a single task home. Activity uses distinct current bindings, not cards.

use std::collections::{HashMap, HashSet};

use serde::Serialize;

use super::input::{Pair, ReviewState, Session, Time, Todo, Workflow};
use super::{Input, Slot, Status};
use crate::agent_view_wire::{AgentPhase, AgentReason};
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
    // A manager view is already folded. Read it as activityOf does, without applying the child counts twice.
    fn state(&self) -> AgentState {
        if let Some(view) = &self.view {
            return match (&view.phase, &view.reason) {
                (AgentPhase::Working, _) => AgentState::Working,
                (AgentPhase::NeedsYou, _) => AgentState::NeedsYou,
                (AgentPhase::Unknown(_), _) => AgentState::Unknown,
                (_, Some(AgentReason::Unseen(_))) => AgentState::Unread,
                (_, Some(AgentReason::Asks(ask))) if ask.unseen == Some(true) => AgentState::Unread,
                (_, Some(AgentReason::NotRunning(_))) => AgentState::Offline,
                (_, Some(AgentReason::HostUnknown(_))) => AgentState::Unknown,
                _ => AgentState::Idle,
            };
        }
        AgentState::from_client(self.state.as_deref(), self.status.as_deref())
    }

    // A legacy parent's effective state, not its displayed number of subagents (tray.foldedStateWith).
    fn folded_state(&self, own: AgentState) -> AgentState {
        let Some(children) = &self.children else { return own };
        if self.view.is_some() || own == AgentState::NeedsYou {
            return own;
        }
        if children.needs_you.unwrap_or_default() > 0 {
            return AgentState::NeedsYou;
        }
        if children.working.unwrap_or_default() > 0
            && own != AgentState::Unread
            && !(own == AgentState::Idle && self.awaits_reply == Some(true))
        {
            return AgentState::Working;
        }
        own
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
        let own = self.state();
        let state = self.folded_state(own);
        if state == AgentState::NeedsYou {
            return Status::NeedsYou;
        }
        if own == AgentState::Working || self.starting == Some(true) {
            return if self.background_working == Some(true) {
                Status::Waiting
            } else {
                Status::Working
            };
        }
        // Turn errors and waits belong to the parent itself, not to its children.
        let stopped = matches!(own, AgentState::Idle | AgentState::Unread);
        let error = stopped
            && self.turn_error.as_ref().is_some_and(|e| !e.is_empty())
            && !self.work.as_ref().is_some_and(|work| work.deferred == Some(true));
        // The summary's `waiting` bit selects the count format; only a blocked turn makes an idle
        // parent wait in tray.agentWaits. A folded child does not suppress a real parent error.
        let waiting = own != AgentState::Unread
            && self.work.as_ref().is_some_and(|w| {
                w.phase == "blocked" && matches!(w.on.as_deref(), Some("agent" | "external" | "transient"))
            });
        // A replacement may itself be retrying. A sealed attempt's stale retry record is not a replacement.
        if error {
            if self.turn_error_kind.as_deref() == Some("usage_limit") {
                return Status::UsageLimit;
            }
            if !multiple
                || !waiting
                || state == AgentState::Working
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
        } else if state == AgentState::Working {
            Status::Working
        } else {
            Status::FollowUp
        }
    }
}

// A folded request can block both runs, but only its routed home gets the card's place in line.
#[derive(Default)]
struct Cards {
    user_pending: bool,
    first_ask: Option<Time>,
}

pub(super) struct Agents<'a> {
    sessions: HashMap<Pair<'a>, &'a Session>,
    cards: HashMap<Pair<'a>, Cards>,
    homes: HashMap<Pair<'a>, &'a TodoID>,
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

impl Todo {
    // Even after the hold record is gone, the raw park state settles an old turn error. The tray
    // separately uses review() to decide whether the task still belongs in Parked.
    fn raw_parked(&self) -> bool {
        self.supervision
            .as_ref()
            .is_some_and(|s| s.state == Some(ReviewState::Parked))
    }
}

impl<'a> Agents<'a> {
    pub fn new(input: &'a Input, slots: &[Slot<'a>]) -> Self {
        let sessions: HashMap<_, _> = input.sessions.iter().map(|s| (s.key.pair(), s)).collect();
        // Oldest card first, using numeric plan slots rather than task ids or the input array's order.
        let mut ordered: Vec<_> = slots.iter().collect();
        ordered.sort_by_key(|s| (s.at, &s.order));
        let mut homes = HashMap::new();
        for slot in ordered {
            if slot.todo.closed() || slot.superseded {
                continue;
            }
            for agent in slot.todo.current() {
                let key = agent.key.pair();
                let tied = sessions.get(&key).and_then(|s| s.todo.as_ref());
                let home = homes.entry(key).or_insert(&slot.todo.id);
                if tied.is_some_and(|tie| tie.id == slot.todo.id) {
                    *home = &slot.todo.id;
                }
            }
        }
        let conversation = input.conversation.as_str();
        let machine = input
            .conversation_machine
            .as_ref()
            .filter(|id| !id.as_str().is_empty())
            .or_else(|| {
                input
                    .sessions
                    .iter()
                    .find(|s| s.key.session_id.as_str() == conversation)
                    .map(|s| &s.key.machine_id)
            });
        let mut cards: HashMap<_, Cards> = HashMap::new();
        for c in &input.interactions {
            if c.mirror_of.as_ref().is_some_and(|id| !id.as_str().is_empty())
                || c.question_source_unavailable == Some(true)
                || matches!(c.answer_delivery.as_deref(), Some("queued" | "unconfirmed"))
            {
                continue;
            }
            let origin = c.key.pair();
            let home = c.fold.parent(&c.key).unwrap_or(origin);
            let user = CardOwner::of(&c.kind, c.delegating == Some(true)) == CardOwner::User;
            cards.entry(origin).or_default().user_pending |= user;
            if home != origin {
                cards.entry(home).or_default().user_pending |= user;
            }
            // A worker folded directly under this conversation keeps its own task's request.
            // A session with the same ID on another machine is not this conversation.
            if user {
                let under_chat = machine == Some(home.0) && home.1.as_str() == conversation;
                let routed = if under_chat && !homes.contains_key(&home) && homes.contains_key(&origin) {
                    origin
                } else {
                    home
                };
                let first = &mut cards.entry(routed).or_default().first_ask;
                *first = Some(first.unwrap_or(c.created_at).min(c.created_at));
            }
        }
        Self { sessions, cards, homes }
    }

    pub fn dock(&self, session: &Session) -> Option<Status> {
        let key = session.key.pair();
        if session.assistant == Some(true) || self.homes.contains_key(&key) {
            return None;
        }
        // A counted manager view can represent an independent request on another computer.
        if !session.view.as_ref().is_some_and(|view| view.counted == Some(true))
            && (session.is_subagent == Some(true)
                || session
                    .fold
                    .parent(&session.key)
                    .is_some_and(|parent| self.sessions.contains_key(&parent)))
        {
            return None;
        }
        match session.folded_state(session.state()) {
            AgentState::NeedsYou if self.cards.get(&key).is_some_and(|cards| !cards.user_pending) => {
                Some(Status::Working)
            }
            AgentState::NeedsYou => Some(Status::NeedsYou),
            AgentState::Working => Some(Status::Working),
            _ => None,
        }
    }

    pub fn first_ask(&self, session: &Session) -> Time {
        self.cards
            .get(&session.key.pair())
            .and_then(|cards| cards.first_ask)
            .unwrap_or_default()
    }

    pub fn work(&self, todo: &Todo) -> Work {
        let mut last = todo.last_move();
        let mut background = Background::default();
        let mut background_working = false;
        let mut first_ask = None::<Time>;
        // The common one-binding case needs neither a deduplication table nor a hash set of
        // statuses. Repeated bindings for the same key still take the first occurrence only.
        let mut first_state = None;
        let mut other_states = HashSet::new();
        let mut seen = HashSet::new();
        let mut shared_ask = false;
        let mut current = todo.current();
        let first = current.next();
        let multiple = first.is_some_and(|first| current.any(|other| other.key != first.key));
        for agent in todo.current().take(if multiple { usize::MAX } else { 1 }) {
            let key = agent.key.pair();
            if multiple && !seen.insert(key) {
                continue;
            }
            let own = self.homes.get(&key).copied() == Some(&todo.id);
            let cards = self.cards.get(&key);
            if own && let Some(at) = cards.and_then(|c| c.first_ask) {
                first_ask = Some(first_ask.unwrap_or(at).min(at));
            }
            let session = self.sessions.get(&key);
            if let Some(session) = session {
                last = last
                    .max(session.updated_at)
                    .max(session.state_since.unwrap_or_default());
                background.add(session);
            }
            if agent.start_error.as_ref().is_some_and(|error| !error.is_empty()) {
                continue;
            }
            background_working |= session.is_some_and(|s| s.background_working == Some(true));
            // A pending card can precede the session page that contains its source.
            let state = match (cards, session) {
                (Some(c), _) if c.user_pending => Status::NeedsYou,
                (Some(_), _) => Status::Working,
                (None, Some(s)) => s.status(multiple),
                (None, None) => continue,
            };
            if !own && state == Status::NeedsYou {
                shared_ask = true;
            } else if *first_state.get_or_insert(state) != state {
                other_states.insert(state);
            }
        }
        let has = |state| first_state == Some(state) || other_states.contains(&state);
        let activity = background.finish();
        let active_turn = has(Status::Working) || has(Status::Waiting);
        let live = activity.is_some() || active_turn;
        let status = if first_ask.is_some() || has(Status::NeedsYou) {
            Status::NeedsYou
        } else if has(Status::Interrupted) && !active_turn && !todo.raw_parked() {
            Status::Interrupted
        } else if has(Status::UsageLimit) {
            Status::UsageLimit
        } else if has(Status::Unread) {
            Status::Unread
        } else if has(Status::Working) || (shared_ask && first_state.is_none()) {
            Status::Working
        } else if has(Status::Waiting) {
            Status::Waiting
        } else if first.is_none() {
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

#[cfg(test)]
#[test]
fn stale_park_suppresses_the_interruption_without_holding_the_task() {
    let suite: serde_json::Value =
        serde_json::from_str(include_str!("../../../../../../spec/fixtures/entries/tray/cases.json")).unwrap();
    let case = suite["cases"]
        .as_array()
        .unwrap()
        .iter()
        .find(|c| c["name"] == "a_park_state_without_a_hold_suppresses_old_interruptions")
        .unwrap();
    let input: Input = serde_json::from_value(case["input"].clone()).unwrap();
    let agents = Agents::new(&input, &input.slots());
    for todo in &input.todos[..2] {
        assert_eq!(todo.review(), ReviewState::Unknown);
        assert_eq!(agents.work(todo).status, Status::FollowUp, "{}", todo.id);
    }
}
