//! Task-side precedence from the To-dos triage and the Assistant entry readers. A closed failed start is
//! retryable for 48 hours unless its work was covered; a supervisor's review is not an owner decision.

use std::collections::{HashMap, HashSet};

use super::agents::Work;
use super::input::{Binding, HOUR, ReviewState, Time, Todo, View};
use super::{Place, Slot, Status};
use crate::ids_wire::TodoID;

fn present(s: &Option<String>) -> bool {
    s.as_ref().is_some_and(|s| !s.is_empty())
}

fn pr(url: &str) -> String {
    url.trim()
        .split(['#', '?'])
        .next()
        .unwrap_or_default()
        .trim_end_matches('/')
        .to_lowercase()
}

impl Todo {
    pub(super) fn review(&self) -> ReviewState {
        // A stale state string without a hold is not a current park (tray.reviewState).
        match self.supervision.as_ref() {
            Some(s) if s.state == Some(ReviewState::Parked) && s.parked.is_none() => ReviewState::Unknown,
            Some(s) => s.state.unwrap_or_default(),
            None => ReviewState::Unknown,
        }
    }

    pub(super) fn current(&self) -> impl Iterator<Item = &Binding> {
        self.agents.iter().filter(|a| a.released_at.is_none())
    }

    pub(super) fn dispatched(&self) -> bool {
        self.origin.as_ref().is_some_and(|id| !id.as_str().is_empty())
    }

    fn cancelled(&self) -> bool {
        self.cancelled_at.is_some()
            || self.done_by.as_deref() == Some("cancelled")
            || (self.done_by.as_deref() == Some("review") && self.review() == ReviewState::Cancelled)
    }

    pub(super) fn closed(&self) -> bool {
        self.done_at.is_some() || self.cancelled() || self.failed_start_superseded == Some(true)
    }

    fn last_review(&self) -> Option<&super::input::Review> {
        self.supervision.as_ref()?.reviews.last()
    }

    pub(super) fn last_move(&self) -> Time {
        [
            self.restored_at,
            self.reopened_at,
            self.done_at,
            self.delivery.as_ref().and_then(|d| d.at),
            self.supervision.as_ref().and_then(|s| s.updated_at),
            self.supervision.as_ref().and_then(|s| s.progress.as_ref()?.at),
            self.last_review().map(|r| r.at),
            self.ask.as_ref().and_then(|a| a.asked_at),
        ]
        .into_iter()
        .flatten()
        .fold(self.created_at.max(self.updated_at), Time::max)
    }

    pub(super) fn failed(&self, view: Option<&View>) -> bool {
        if self.cancelled() || (self.done_at.is_some() && self.done_by.as_ref().is_some_and(|by| by != "reported")) {
            return false;
        }
        if let Some(covered) = self.failed_start_superseded {
            return !covered;
        }
        if let Some(v) = view {
            if v.reason.as_deref() == Some("failed_start") {
                return true;
            }
            if matches!(v.phase.as_deref(), Some("done" | "ready"))
                || self.agents.iter().any(|a| !present(&a.start_error))
            {
                return false;
            }
        }
        present(&self.start_error)
    }

    fn merge_wait(&self, now: Time) -> bool {
        self.pr_status.as_ref().is_some_and(|s| {
            s.state == "open"
                && s.draft != Some(true)
                && (0..=HOUR / 4).contains(&(now.0 - s.checked_at.0))
                && self
                    .pr_url
                    .as_deref()
                    .is_some_and(|url| !url.is_empty() && pr(url) == pr(&s.url))
        })
    }

    fn shelvable(&self, now: Time) -> bool {
        self.kind.as_deref() != Some("concern")
            && (self.dispatched() || !self.agents.is_empty())
            && self.due_at.is_none_or(|due| due < now)
    }

    fn untouched(&self) -> bool {
        match self.item_type.as_deref() {
            Some("personal" | "quick") => true,
            Some("task" | "goal" | "concern") => false,
            _ => self.agents.is_empty() && self.supervision.is_none() && !self.dispatched() && !present(&self.plan_id),
        }
    }
}

impl Slot<'_> {
    pub(super) fn uncounted(&self, status: Status, todos: &HashMap<&TodoID, &Todo>) -> bool {
        let t = self.todo;
        status == Status::NotStarted
            && t.kind.as_deref() != Some("concern")
            && t.item_type.as_deref() != Some("concern")
            && self
                .view
                .map_or_else(|| t.untouched(), |v| v.reason.as_deref() == Some("rest"))
            && t.wait.is_none()
            && t.pr_status.is_none()
            && t.review() == ReviewState::Unknown
            && t.current().next().is_none()
            && !self.starting
            && !t.after.iter().any(|id| todos.get(id).is_some_and(|dep| !dep.closed()))
    }

    /// The mobile ranking is stable on ties. Web first orders the card slots, then applies the same rank.
    pub(super) fn rank(&self, status: Status) -> u8 {
        let t = self.todo;
        if t.review() == ReviewState::NeedsUser
            || self
                .open_ask()
                .is_some_and(|a| matches!(a.outcome.as_deref(), Some("decide" | "cannot")))
        {
            return 0;
        }
        if status.resting()
            && (t.review() == ReviewState::PendingReview
                || self.open_ask().is_some()
                || t.delivery.as_ref().is_some_and(|d| d.state == "live"))
        {
            return 20;
        }
        status as u8
    }

    fn open_ask(&self) -> Option<&super::input::Ask> {
        self.todo
            .ask
            .as_ref()
            .filter(|ask| present(&ask.verdict) && ask.asked_at.is_some())
    }

    fn finished(&self, ended: Time, now: Time) -> Place {
        if self.todo.dispatched() && ended.0 > 0 && now.0 - ended.0 < 24 * HOUR {
            Place::Finished {
                ended,
                fresh: self.todo.seen_at.is_none_or(|at| at < ended),
            }
        } else {
            Place::Hidden
        }
    }

    pub(super) fn place(&self, work: &Work, now: Time) -> Place {
        let t = self.todo;
        let sup = t.supervision.as_ref();
        let supervised = sup
            .and_then(|s| s.supervisor.as_ref())
            .is_some_and(|id| !id.as_str().is_empty());
        let review = t.review();
        let stale = now.0 - work.last.0 >= 48 * HOUR;
        if self.superseded || t.cancelled() {
            return Place::Hidden;
        }
        if self.failed {
            return if stale {
                Place::Hidden
            } else if supervised {
                Place::Running
            } else {
                Place::Decision
            };
        }
        // Closing the task also closes any old ask, delivery gate and interruption, even on a later update.
        if let Some(at) = t.done_at {
            return self.finished(at, now);
        }
        if let Some(first) = work.first_ask {
            return Place::Asking(first);
        }

        let ask = self.open_ask();
        let hold = t
            .delivery
            .as_ref()
            .filter(|d| matches!(d.state.as_str(), "pr" | "merged" | "off"));
        let unblock = hold.and_then(|d| d.unblock.as_deref());
        if unblock == Some("user") {
            return Place::Decision;
        }
        let reason = self.view.and_then(|v| v.reason.as_deref());
        let section = self.view.and_then(|v| v.section.as_deref());
        let held = reason != Some("owner_decides")
            && (ask.is_some_and(|a| a.outcome.as_deref() == Some("decide") && a.for_briefing == Some(true))
                || section == Some("can_wait")
                || self.view.is_some_and(|v| v.can_wait == Some(true)));
        if held {
            return if work.live { Place::Running } else { Place::Hidden };
        }
        if work.status == Status::NeedsYou || (work.status == Status::Interrupted && !supervised) {
            return Place::Decision;
        }
        if review == ReviewState::UserCheck {
            let escalated = ask.is_some_and(|a| {
                present(&a.question)
                    || a.questions.as_ref().is_some_and(|q| !q.is_empty())
                    || a.options.as_ref().is_some_and(|o| !o.is_empty())
                    || matches!(a.outcome.as_deref(), Some("decide" | "cannot"))
            });
            return if section == Some("needs_you") || (escalated && section.is_none()) {
                Place::Decision
            } else {
                Place::Verify
            };
        }
        if ask.is_some() || review == ReviewState::NeedsUser || section == Some("needs_you") {
            return Place::Decision;
        }
        // A supervised interruption stays open for the supervisor to retry. An owner interruption
        // already went to Needs you above; a parked review suppresses the interruption in Agents::work.
        if work.status == Status::Interrupted {
            return Place::Running;
        }
        let awaiting_acceptance = review == ReviewState::PendingReview
            || (work.status == Status::Unread && (supervised || t.seen_at.is_none_or(|seen| seen < work.last)));
        if work.status.resting() && (review == ReviewState::PendingReview || unblock == Some("supervisor")) {
            // Apple alone escalates a supervisor-only review after one hour. A supervisor delivery hold
            // needs a real review first, irrespective of the age of the hold or the state of its PR.
            let overdue = unblock != Some("supervisor")
                && sup
                    .and_then(|s| s.pending_since.as_deref())
                    .and_then(Time::parse)
                    .is_none_or(|since| now.0 - since.0 >= HOUR);
            // A delivery hold stays listed even after To-dos shelves it. A pending review itself
            // keeps the task open; an explicit wait or a fresh PR is parked (also open) in triage.
            let uncounted = stale
                && t.shelvable(now)
                && !awaiting_acceptance
                && t.wait.is_none()
                && !t.merge_wait(now)
                && !work.active_agent;
            return Place::Review { overdue, uncounted };
        }
        if t.wait
            .as_ref()
            .is_some_and(|w| w.kind != "todo_handoff" || t.after.is_empty())
        {
            return Place::Parked;
        }
        // A resumed turn wins over a previous acceptance. A stopped session's residual background
        // counts do not: Go tray.triageDetail and web triage both settle the accepting review first.
        if matches!(work.status, Status::Working | Status::Waiting) {
            return Place::Running;
        }
        let concern = t.kind.as_deref() == Some("concern");
        if !concern
            && review == ReviewState::Accepted
            && let Some(r) = t.last_review().filter(|r| r.verdict == "accepted")
        {
            return self.finished(r.at, now);
        }
        // An unaccepted live delivery is already settled for the per-Agent fallback. A current park
        // still wins over that delivery. Summary counts alone do not prevent parking or shelving.
        let delivered = !concern && t.delivery.as_ref().is_some_and(|d| d.state == "live");
        if !delivered && work.active_agent {
            return Place::Running;
        }
        if review == ReviewState::Parked {
            return Place::Parked;
        }
        // `finished_unseen` describes a turn or delivery, not a closed task. The tray checks the
        // open bucket before Finished, even beyond 24 hours (todo-status-sop.md, rules 7 and 8).
        if awaiting_acceptance || delivered {
            return Place::Running;
        }
        if t.merge_wait(now) {
            return Place::Parked;
        }
        if stale && t.shelvable(now) {
            return Place::Shelved;
        }
        Place::Running
    }
}

/// Work identity crosses plans. Plan membership alone connects only closed siblings, never an unrelated
/// active sibling. Follow transitive matches in both graphs without repeatedly scanning all tasks.
fn identity(t: &Todo, closed: bool) -> Vec<String> {
    let mut keys = Vec::new();
    if let Some(url) = t.pr_url.as_deref().map(pr).filter(|s| !s.is_empty()) {
        keys.push(format!("pr:{url}"));
    }
    if let Some(issue) = t.title.split('#').skip(1).find_map(|part| {
        let n = part.bytes().take_while(u8::is_ascii_digit).count();
        ((2..=7).contains(&n)
            && !part
                .as_bytes()
                .get(n)
                .is_some_and(|c| c.is_ascii_alphanumeric() || *c == b'_'))
        .then_some(&part[..n])
    }) {
        keys.push(format!("issue:{issue}"));
    }
    let title: String = t
        .title
        .to_lowercase()
        .chars()
        .filter(|&c| {
            !c.is_whitespace()
                && !unicode_general_category::get_general_category(c)
                    .abbreviation()
                    .starts_with(['P', 'S'])
        })
        .collect();
    if title.chars().count() >= 6 {
        keys.push(format!("title:{title}"));
    }
    if closed && let Some(plan) = t.plan_id.as_deref().filter(|p| !p.is_empty()) {
        keys.push(format!("plan:{plan}"));
    }
    keys
}

pub(super) fn superseded(input: &super::Input) -> HashSet<&TodoID> {
    let mut covered = HashSet::new();
    if !input.todos.iter().any(|t| t.failed(input.view(t))) {
        return covered;
    }
    for closed in [false, true] {
        let mut pending = Vec::new();
        let mut failed: HashMap<String, Vec<&Todo>> = HashMap::new();
        for t in &input.todos {
            let view = input.view(t);
            let reason = view.and_then(|v| v.reason.as_deref());
            let is_failed = t.failed(view) || t.failed_start_superseded == Some(true) || reason == Some("superseded");
            let done = t.closed() || view.is_some_and(|v| v.phase.as_deref() == Some("done"));
            if t.cancelled()
                || reason == Some("canceled")
                || (closed && !done)
                || (!done && t.kind.as_deref() == Some("concern"))
            {
                continue;
            }
            if is_failed {
                for key in identity(t, closed) {
                    failed.entry(key).or_default().push(t);
                }
            } else if closed
                || !(view.is_some_and(|v| v.section.as_deref() == Some("someday"))
                    || t.someday_until.is_some_and(|at| at > input.now))
            {
                pending.extend(identity(t, closed));
            }
        }
        let mut visited = HashSet::new();
        while let Some(key) = pending.pop() {
            for t in failed.remove(&key).into_iter().flatten() {
                if visited.insert(&t.id) {
                    pending.extend(identity(t, closed));
                }
            }
        }
        covered.extend(visited);
    }
    covered
}
