//! Only the start signals that can change a plan card. A retry before the first
//! write covers the task by title; after a write, use the to-do's work identity.

use std::collections::{HashMap, HashSet};

use serde::{Deserialize, Deserializer};

use super::{Dispatch, DispatchState, Link, Page, PlanKey, Record, Step, Time, TodoID, nonempty};
use crate::projection_input::web_whitespace;
use crate::todo::{components, related_keys_with};

// Only an omitted roster means a narrow summary that can use placement.
// The hub may encode a known, empty slice as either null or [].
fn roster<'de, D: Deserializer<'de>>(d: D) -> Result<Option<Vec<Record<Link>>>, D::Error> {
    Ok(Some(Option::<Vec<Record<Link>>>::deserialize(d)?.unwrap_or_default()))
}

#[derive(Deserialize)]
pub(super) struct Work {
    pub id: TodoID,
    pub plan_id: Option<PlanKey>,
    #[serde(default, deserialize_with = "roster")]
    pub agents: Option<Vec<Record<Link>>>,
    #[serde(default)]
    title: String,
    pr_url: Option<String>,
    kind: Option<String>,
    done_at: Option<String>,
    done_by: Option<String>,
    cancelled_at: Option<String>,
    supervision: Option<Record<Review>>,
    start_error: Option<String>,
    failed_start_superseded: Option<bool>,
    phase: Option<String>,
    needs: Option<Record<Need>>,
    idle: Option<Record<Idle>>,
    view: Option<Record<Summary>>,
    someday_until: Option<Time>,
}

#[derive(Deserialize)]
struct Review {
    state: Option<String>,
}

#[derive(Deserialize)]
struct Need {
    kind: Option<String>,
}

#[derive(Deserialize)]
struct Idle {
    reason: Option<String>,
}

#[derive(Deserialize)]
struct Summary {
    phase: Option<String>,
    reason: Option<String>,
    section: Option<String>,
    line: Option<Record<SummaryLine>>,
}

#[derive(Deserialize)]
struct SummaryLine {
    key: Option<String>,
}

fn present(text: &Option<String>) -> bool {
    text.as_ref().is_some_and(|s| !s.is_empty())
}

impl Work {
    pub(super) fn links(&self) -> &[Record<Link>] {
        self.agents.as_deref().unwrap_or_default()
    }

    pub(super) fn done(&self) -> bool {
        present(&self.done_at)
    }

    fn cancelled(&self) -> bool {
        present(&self.cancelled_at)
            || self.done_by.as_deref() == Some("cancelled")
            || (self.done()
                && self.done_by.as_deref() == Some("review")
                && self.supervision.as_ref().and_then(|s| s.state.as_deref()) == Some("cancelled"))
    }

    fn reason(&self) -> Option<&str> {
        self.view.as_ref()?.reason.as_deref()
    }

    pub(super) fn superseded(&self) -> bool {
        self.failed_start_superseded == Some(true)
            || self.reason() == Some("superseded")
            || self.view.as_ref().and_then(|v| v.line.as_ref()?.key.as_deref()) == Some("superseded")
    }

    fn terminal(&self) -> bool {
        present(&self.cancelled_at)
            || self.done_by.as_deref() == Some("cancelled")
            || (self.done() && present(&self.done_by) && self.done_by.as_deref() != Some("reported"))
            || self.view.as_ref().map_or_else(
                || matches!(self.phase.as_deref(), Some("done" | "cancelled")),
                |v| v.phase.as_deref() == Some("done") && self.reason() != Some("failed_start"),
            )
    }

    // A diagnostic on a later round is not necessarily an initial failure.
    pub(super) fn failed(&self) -> bool {
        if self.terminal() {
            return false;
        }
        let retry = self.needs.as_ref().and_then(|n| n.kind.as_deref()) == Some("retry");
        if self.failed_start_superseded == Some(false) || (retry && self.failed_start_superseded.is_none()) {
            return true;
        }
        let prior = || {
            self.links()
                .iter()
                .any(|a| !present(&a.dismissed_at) && a.start_error.is_empty())
        };
        if let Some(v) = &self.view {
            return self.reason() == Some("failed_start")
                || (present(&self.start_error)
                    && !prior()
                    && v.phase.as_deref() != Some("ready")
                    && !self.reason().is_some_and(|s| s.starts_with("finished")));
        }
        let idle = self.idle.as_ref().and_then(|s| s.reason.as_deref());
        let reason = self.phase.as_deref().filter(|s| !s.is_empty() && *s != "idle").or(idle);
        match reason {
            Some("needs_you") => {
                present(&self.start_error)
                    && self.failed_start_superseded != Some(true)
                    && (self.needs.is_none() || retry)
                    && !prior()
            }
            Some("start_failed" | "") | None => {
                present(&self.start_error) || (self.failed_start_superseded.is_none() && idle == Some("start_failed"))
            }
            _ => false,
        }
    }

    // A failed attempt can write done_at without closing the task for history.
    // Such a row can connect related work but need not be a replacement itself.
    fn closed_for_history(&self) -> bool {
        self.terminal()
            || self.superseded()
            || (self.done() && (self.cancelled() || !(present(&self.start_error) || self.failed())))
    }

    pub(super) fn failure<'a>(&'a self, page: &Page<'a>, from: Option<i128>) -> Option<&'a str> {
        let mut mine = self
            .links()
            .iter()
            .filter(|a| a.start_error.is_empty() || !matches!((a.linked_at, from), (Some(at), Some(from)) if at < from))
            .peekable();
        if present(&self.start_error) {
            if self.failed() {
                return self.start_error.as_deref();
            }
        } else if mine.peek().is_none()
            && !self.closed_for_history()
            && let Some(plan) = self.plan_id.as_ref().and_then(|id| page.plans.get(id))
            && let Some(task) = plan.tasks.iter().find(|t| nonempty(&t.todo_id) == Some(&self.id))
            && !task.error.is_empty()
        {
            return Some(&task.error);
        }
        mine.find(|a| !a.start_error.is_empty()).map(|a| a.start_error.as_str())
    }
}

// Only presence of a replacement affects this replay. Its title, rank and
// action would belong to a different projection. No clock for someday rows:
// without an explicit snapshot time, a positive deferral stays deferred.
pub(super) fn covered(todos: &[Record<Work>], now: Option<Time>) -> HashSet<&TodoID> {
    let mut ids = HashSet::new();
    let failed_start = |t: &Record<Work>| t.failed() || t.reason() == Some("failed_start") || t.superseded();
    let Some(first) = todos.iter().position(failed_start) else {
        return ids;
    };
    let mut failed = Vec::with_capacity(todos.len());
    failed.resize(first, false);
    failed.push(true);
    failed.extend(todos[first + 1..].iter().map(failed_start));
    let keys: Vec<_> = todos
        .iter()
        .map(|t| {
            related_keys_with(
                &t.title,
                t.pr_url.as_deref(),
                t.plan_id.as_ref().map(|p| p.0.as_str()),
                web_whitespace,
            )
        })
        .collect();
    for closed in [false, true] {
        let mut replacement = vec![false; todos.len()];
        let roots = components(&keys, closed, |i| {
            let t = &todos[i];
            if t.cancelled() || t.reason() == Some("canceled") {
                return None;
            }
            let view_done = t.view.as_ref().is_some_and(|v| v.phase.as_deref() == Some("done"));
            let finished = !failed[i] && (t.closed_for_history() || view_done);
            if closed {
                replacement[i] = finished;
                return (t.done() || finished).then_some(());
            }
            let deferred = t.view.as_ref().is_some_and(|v| v.section.as_deref() == Some("someday"))
                || t.someday_until.is_some_and(|at| at.0 > 0 && now.is_none_or(|n| n < at));
            let concern = !t.done() && t.kind.as_deref() == Some("concern");
            let open = !failed[i] && !deferred && !concern && !t.done() && !view_done;
            replacement[i] = open || finished;
            (!concern && (failed[i] || !deferred)).then_some(())
        });
        // Roots are indices in this same page, not arbitrary IDs.
        let mut covered = vec![false; roots.len()];
        for (i, &root) in roots.iter().enumerate() {
            covered[root] |= replacement[i];
        }
        for (i, root) in roots.into_iter().enumerate() {
            if failed[i] && covered[root] {
                ids.insert(&todos[i].id);
            }
        }
    }
    ids
}

// Index only when a visible page can ask about an unwritten failure. A title
// match alone is not enough: continuation IDs and chronology still have to agree.
pub(super) type Retries<'a> = HashMap<&'a str, Vec<(&'a Dispatch, usize, Option<&'a TodoID>)>>;

impl<'a> Page<'a> {
    pub(super) fn index_retries(&self, feed: &'a super::Feed) -> Retries<'a> {
        let mut retries = Retries::new();
        let local = || feed.plans.iter().filter(|p| p.conversation == feed.conversation);
        if !local().any(|p| p.tasks.iter().any(|t| !t.error.is_empty() && t.title_key.is_some())) {
            return retries;
        }
        for plan in local().filter(|p| p.state == DispatchState::Started) {
            for (index, step) in plan.tasks.iter().enumerate() {
                if let Some(title) = step.title_key.as_deref()
                    && step.error.is_empty()
                    && let Some(id) = self.task_id(plan, step, false)
                    && self
                        .todos
                        .get(id)
                        .is_none_or(|t| !present(&t.start_error) && !t.cancelled() && !t.superseded())
                {
                    retries.entry(title).or_default().push((plan, index, step.continued()));
                }
            }
        }
        retries
    }

    pub(super) fn retried(&self, plan: &Dispatch, index: usize, step: &Step) -> bool {
        if step.error.is_empty() {
            return false;
        }
        let Some(candidates) = step.title_key.as_deref().and_then(|key| self.retries.get(key)) else {
            return false;
        };
        candidates.iter().any(|&(other, j, continued)| {
            let later = if other.id == plan.id {
                j > index
            } else {
                matches!((other.created_at, plan.created_at), (Some(a), Some(b)) if a > b)
            };
            later && !matches!((step.continued(), continued), (Some(a), Some(b)) if a != b)
        })
    }
}
