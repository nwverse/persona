//! Session signals used by the list SOP. This is the hub's ShownState fallback, not the
//! Agents list's client-side status mapping (notably pending cards and old `done` sessions).

use super::input::{MINUTE, Session, Sessions, Todo, present};
use crate::projection_input::Time;
use crate::state::AgentState;
use crate::todo::ReviewState;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub(super) enum Status {
    Asks,
    Interrupted,
    Limited,
    Unread,
    Running,
    Waiting,
    Stopped,
}

impl Session {
    fn shown(&self) -> AgentState {
        if present(&self.state) {
            return AgentState::from_client(self.state.as_deref(), None);
        }
        match self.status.as_deref() {
            Some("offline") => AgentState::Offline,
            Some("working") => AgentState::Working,
            Some("blocked") => AgentState::NeedsYou,
            _ if self.pending_interactions > 0 => AgentState::NeedsYou,
            _ => AgentState::Idle,
        }
    }

    fn executing(&self) -> bool {
        self.shown() == AgentState::Working
            || self.starting == Some(true)
            || self.background_working == Some(true)
            || self.work.as_ref().is_some_and(|w| w.phase == "working")
            || self.children.as_ref().is_some_and(|c| c.working > 0)
            || self.background.iter().flatten().any(|b| b.daemon != Some(true))
            || self.subagents.iter().flatten().any(|a| a.running)
            || self.workflows.iter().flatten().any(|w| w.running == Some(true))
    }

    fn waits(&self, state: AgentState, task_waiting: bool) -> bool {
        if state == AgentState::Working {
            return self.background_working == Some(true);
        }
        let Some(w) = &self.work else { return false };
        if matches!(state, AgentState::NeedsYou | AgentState::Unread) || w.phase != "blocked" {
            return false;
        }
        match w.on.as_deref() {
            Some("agent" | "transient") => true,
            // A stale runtime-only wait with no wake, watch or task hold cannot keep a task running.
            Some("external") => {
                task_waiting
                    || w.by.as_deref() != Some("rule")
                    || !present(&w.wait)
                    || w.resets_at.is_some()
                    || w.closeout.is_some()
                    || w.wake_at.is_some()
                    || w.ci.is_some()
            }
            _ => false,
        }
    }

    fn permanent_error(&self) -> bool {
        if self.turn_error_kind.as_deref() == Some("unrecoverable")
            || self.turn_error_code.as_deref() == Some("compaction_sealed")
        {
            return true;
        }
        let text = self.turn_error.as_deref().unwrap_or_default().to_ascii_lowercase();
        ["compacted natively", "compaction is sealed", "to that account"]
            .iter()
            .all(|m| text.contains(m))
    }

    fn status(&self, now: Time, multiple: bool, task_waiting: bool) -> Status {
        let state = self.shown();
        if state == AgentState::NeedsYou {
            return Status::Asks;
        }
        let waiting = self.waits(state, task_waiting);
        if matches!(state, AgentState::Idle | AgentState::Unread) && present(&self.turn_error) {
            let reset = self.turn_error_resets_at.or_else(|| self.work.as_ref()?.resets_at);
            if self.turn_error_kind.as_deref() == Some("usage_limit")
                && reset.is_none_or(|at| now.0 <= at.0 + 10 * MINUTE)
            {
                return Status::Limited;
            }
            // A replacement may itself be retrying. A permanent error cannot be such a retry.
            if !self.work.as_ref().is_some_and(|w| w.deferred == Some(true))
                && (!multiple || !waiting || self.permanent_error())
            {
                return Status::Interrupted;
            }
        }
        if state == AgentState::Unread {
            Status::Unread
        } else if waiting {
            Status::Waiting
        } else if state == AgentState::Working || self.starting == Some(true) {
            Status::Running
        } else {
            Status::Stopped
        }
    }
}

impl Todo {
    fn active(&self) -> impl Iterator<Item = &super::input::Binding> {
        self.agents
            .iter()
            .filter(|a| a.dismissed_at.is_none() && a.released_at.is_none())
            .map(|a| &**a)
    }

    pub fn last_activity(&self, sessions: &Sessions<'_>, restored: Option<Time>) -> Time {
        let sup = self.supervision.as_ref();
        let mut last = [
            restored,
            self.restored_at,
            self.reopened_at,
            self.done_at,
            sup.and_then(|s| s.updated_at),
            sup.and_then(|s| s.progress.as_ref()).map(|p| p.at),
            self.latest_review().map(|r| r.at),
            self.delivery.as_ref().and_then(|d| d.at),
            self.ask.as_ref().and_then(|a| a.asked_at),
        ]
        .into_iter()
        .flatten()
        .fold(self.created_at.max(self.updated_at), Time::max);
        for session in self.active().filter_map(|a| sessions.get(&a.key)) {
            last = last.max(session.updated_at).max(session.state_since.unwrap_or(last));
        }
        last
    }

    pub fn executing(&self, sessions: &Sessions<'_>) -> bool {
        self.active()
            .any(|a| !present(&a.start_error) && sessions.get(&a.key).is_some_and(|s| s.executing()))
    }

    /// The hub's coverage pass alone distinguishes the first start from a follow-up diagnostic.
    /// A released, non-dismissed round still counts, even if the session left the inventory.
    pub fn initial_failure(&self, sessions: &Sessions<'_>) -> bool {
        present(&self.start_error)
            && !self.agents.iter().any(|a| {
                a.dismissed_at.is_none()
                    && !present(&a.start_error)
                    && sessions
                        .get(&a.key)
                        .is_none_or(|s| !present(&s.start_error) && s.starting != Some(true))
            })
    }

    pub fn status(&self, sessions: &Sessions<'_>, now: Time, review: ReviewState) -> Status {
        let multiple = self.active().nth(1).is_some();
        let task_waiting = self.phase.as_deref() == Some("waiting") && self.wait_state.is_some();
        let (mut interrupted, mut limited, mut unread, mut running, mut waiting) = (false, false, false, false, false);
        for a in self.active().filter(|a| !present(&a.start_error)) {
            let Some(s) = sessions.get(&a.key) else { continue };
            match s.status(now, multiple, task_waiting) {
                Status::Asks => return Status::Asks,
                Status::Interrupted => interrupted = true,
                Status::Limited => limited = true,
                Status::Unread => unread = true,
                Status::Running => running = true,
                Status::Waiting => waiting = true,
                Status::Stopped => {}
            }
        }
        if interrupted && !running && !waiting && review != ReviewState::Parked {
            Status::Interrupted
        } else if limited {
            Status::Limited
        } else if unread {
            Status::Unread
        } else if running {
            Status::Running
        } else if waiting {
            Status::Waiting
        } else {
            Status::Stopped
        }
    }
}
