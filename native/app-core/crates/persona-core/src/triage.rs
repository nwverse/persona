//! To-do list SOP (`spec/fixtures/triage`). This is a replay of the hub's list rules, not a
//! source of production counts. No local clock, user time zone, storage, or session lookups outside the snapshot.

#![forbid(unsafe_code)]

mod agents;
mod groups;
mod input;

use serde::Serialize;

use crate::projection_input::Time;
use crate::state::utc_timestamp;
use crate::todo::ReviewState;
use agents::Status;
pub use groups::Groups;
pub use input::Input;
use input::{DAY, Operation, Review, Sessions, Todo, index, present};

/// Declaration order is row urgency, not the order in which the rules are evaluated.
#[derive(Clone, Copy, Debug, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Section {
    Waiting,
    Working,
    Pr,
    Other,
    JustDone,
    Check,
    Shelved,
    Done,
    Cancelled,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Rule {
    Cancelled,
    FailedStart,
    Superseded,
    AgentAsks,
    OwnerDecides,
    AgentRunning,
    Closed,
    Parked,
    Accepted,
    FinishedUnseen,
    PrOpen,
    Seen,
    Stale,
    Rest,
}

struct Decision {
    section: Section,
    rule: Rule,
    last: Time,
}

/// Keep the fixture's ISO milliseconds for whole seconds and preserve finer hub precision.
fn last_text(last: Time) -> Result<String, &'static str> {
    let mut text = crate::turns::timestamp_text(last.0).ok_or("activity outside UTC year range")?;
    text.pop(); // UTC suffix
    let (seconds, fraction) = text.split_once('.').unwrap_or((&text, ""));
    Ok(format!("{seconds}.{fraction:0<3}Z"))
}

#[derive(Debug, Serialize)]
#[serde(untagged)]
pub enum Projection {
    Triage {
        section: Section,
        rule: Rule,
        last: String,
    },
    Groups {
        #[serde(flatten)]
        rows: Groups,
        /// Only for the old hub's different treatment of retries. Never used to render a list.
        #[serde(skip_serializing_if = "Option::is_none")]
        hub_legacy: Option<Groups>,
    },
    Related {
        keys: Vec<String>,
    },
}

/// Each request carries exactly one operation and its input. Related keys have no clock dependency.
pub fn project(input: &Input) -> Result<Projection, &'static str> {
    match &*input.0 {
        Operation::Triage(one) => {
            one.todo.validate()?;
            let sessions = index(&one.sessions)?;
            let d = one.todo.decide(&sessions, one.now, one.restored_at, false);
            Ok(Projection::Triage {
                section: d.section,
                rule: d.rule,
                last: last_text(d.last)?,
            })
        }
        Operation::Groups(list) => {
            let sessions = index(&list.sessions)?;
            Ok(groups::group(&list.visible()?, &sessions, list.now))
        }
        Operation::Related(one) => {
            one.todo.validate()?;
            Ok(Projection::Related { keys: one.todo.keys() })
        }
    }
}

impl Todo {
    fn latest_review(&self) -> Option<&Review> {
        self.supervision.as_ref()?.reviews.last().map(|r| &**r)
    }

    fn cancelled(&self) -> bool {
        self.cancelled_at.is_some()
            || self.done_by.as_deref() == Some("cancelled")
            || self.done_at.is_some_and(|done| {
                self.supervision.as_ref().and_then(|s| s.state) == Some(ReviewState::Cancelled)
                    && (self.done_by.as_deref() == Some("review")
                        || (!present(&self.done_by)
                            && present(&self.start_error)
                            && self
                                .latest_review()
                                .is_some_and(|r| r.verdict == ReviewState::Cancelled && r.at >= done)))
            })
    }

    /// A previous round's decision cannot ask again. Acceptance stands only while both the
    /// current state and the latest review say accepted, even after reopening.
    fn review(&self) -> ReviewState {
        let state = self.supervision.as_ref().and_then(|s| s.state).unwrap_or_default();
        let last = self.latest_review();
        match state {
            ReviewState::Accepted if !last.is_some_and(|r| r.verdict == state) => ReviewState::Unknown,
            ReviewState::NeedsUser
                if self.reopened_at.is_some_and(|at| last.is_none_or(|r| r.at < at))
                    || last.is_some_and(|r| {
                        r.verdict == state
                            && (r.recheck_at.is_some() || r.restate_at.is_some() && !present(&r.owner_response))
                    }) =>
            {
                ReviewState::Unknown
            }
            _ => state,
        }
    }

    fn shelvable(&self, now: Time) -> bool {
        let task = self.origin.as_ref().is_some_and(|id| !id.as_str().is_empty())
            || self.agents.iter().any(|a| a.dismissed_at.is_none());
        // A due instant wins. A day with no time is due at 23:59:59 UTC, inclusive.
        let due = self.due_at.or_else(|| {
            let day = self.due_date.as_deref()?;
            utc_timestamp(&format!("{day}T23:59:59Z")).map(Time)
        });
        task && !self.open_concern() && due.is_none_or(|at| at < now)
    }

    fn decide(&self, sessions: &Sessions<'_>, now: Time, restored: Option<Time>, superseded: bool) -> Decision {
        let last = self.last_activity(sessions, restored);
        let seen = |at| self.seen_at.is_some_and(|seen| seen >= at);
        let at = |section, rule| Decision { section, rule, last };
        let stale = now.0 - last.0 >= 2 * DAY;
        let concern = self.open_concern();
        if self.cancelled() {
            return at(Section::Cancelled, Rule::Cancelled);
        }
        // A failed first start can already have done_at. Only a real replacement covers it.
        if present(&self.start_error) {
            return if superseded {
                at(Section::Done, Rule::Superseded)
            } else if !stale {
                at(Section::Waiting, Rule::FailedStart)
            } else if concern {
                at(Section::Other, Rule::Rest)
            } else {
                at(Section::Done, Rule::FailedStart)
            };
        }
        // Closure masks old asks and sessions. A fresh concern report is visible but still closed.
        if let Some(done) = self.done_at {
            let fresh = self.kind.as_deref() == Some("concern") && now.0 - done.0 < DAY && !seen(done);
            return at(if fresh { Section::JustDone } else { Section::Done }, Rule::Closed);
        }
        let review = self.review();
        let status = self.status(sessions, now, review);
        if matches!(status, Status::Asks | Status::Interrupted) {
            return at(Section::Waiting, Rule::AgentAsks);
        }
        let ask = self
            .ask
            .as_ref()
            .filter(|a| present(&a.verdict) && a.asked_at.is_some());
        let owner_ask = matches!(
            self.ask.as_ref().and_then(|a| a.outcome.as_deref()),
            Some("decide" | "cannot")
        );
        let hidden =
            self.decision_later.is_some() || self.decision_review.as_ref().is_some_and(|r| present(&r.dismissal_id));
        let held = self.delivery.as_ref().is_some_and(|d| {
            matches!(d.state.as_str(), "pr" | "merged" | "off") && d.unblock.as_deref() == Some("user")
        });
        if held
            || !hidden
                && (matches!(review, ReviewState::NeedsUser | ReviewState::UserCheck) || ask.is_some() && owner_ask)
        {
            return at(Section::Waiting, Rule::OwnerDecides);
        }
        let parked = review == ReviewState::Parked;
        if parked && self.executing(sessions) {
            return at(Section::Working, Rule::AgentRunning);
        }
        let finished = status == Status::Unread
            || review == ReviewState::PendingReview
            || ask.is_some_and(|a| matches!(a.outcome.as_deref(), None | Some("" | "done")));
        let supervised = self
            .supervision
            .as_ref()
            .and_then(|s| s.supervisor.as_ref())
            .is_some_and(|id| !id.as_str().is_empty());
        let awaiting_review = finished && (!seen(last) || supervised || review == ReviewState::PendingReview);
        let accepted = !concern && review == ReviewState::Accepted;
        let live = !concern && self.delivery.as_ref().is_some_and(|d| d.state == "live");
        let running = matches!(status, Status::Running | Status::Waiting);
        // A parked supervisor has read the last turn. A stale unread flag then no longer hides a PR.
        if !accepted
            && !live
            && (!awaiting_review || parked)
            && !running
            && (hidden || !owner_ask)
            && self.has_open_pr(now)
        {
            return at(Section::Pr, Rule::PrOpen);
        }
        if parked {
            at(Section::Pr, Rule::Parked)
        } else if running {
            at(Section::Working, Rule::AgentRunning)
        } else if accepted {
            at(Section::Done, Rule::Accepted)
        } else if live || awaiting_review {
            at(Section::JustDone, Rule::FinishedUnseen)
        } else if stale && self.shelvable(now) {
            at(Section::Shelved, Rule::Stale)
        } else if finished && !concern {
            at(Section::Check, Rule::Seen)
        } else {
            at(Section::Other, Rule::Rest)
        }
    }
}
