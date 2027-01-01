//! Three different equivalence relations: work identity, closed siblings and visible rows.
//! They share the keys, never the components: a plan edge must not leak into active replacement work.

use std::cmp::Reverse;
use std::collections::{BTreeMap, HashMap};

use serde::Serialize;

use super::input::{Sessions, Todo, present};
use super::{Decision, Projection, Rule, Section};
use crate::ids_wire::TodoID;
use crate::projection_input::Time;

#[derive(Debug, Default, Eq, PartialEq, Serialize)]
pub struct Groups {
    pub sections: BTreeMap<Section, Vec<Vec<TodoID>>>,
    pub open: usize,
    pub shelved: usize,
    pub finished: usize,
    pub cancelled: usize,
}

#[derive(Clone, Copy, Eq, Hash, PartialEq)]
enum Side {
    Open,
    Retry,
    Closed,
    Cancelled,
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum RetryPolicy {
    Separate,
    HubLegacy,
}

impl Decision {
    fn side(&self, todo: &Todo, policy: RetryPolicy) -> Side {
        match self.section {
            Section::Cancelled => Side::Cancelled,
            Section::Waiting if policy == RetryPolicy::Separate && self.rule == Rule::FailedStart => Side::Retry,
            Section::Done
                if policy == RetryPolicy::Separate && matches!(self.rule, Rule::Superseded | Rule::FailedStart) =>
            {
                Side::Closed
            }
            _ if todo.done_at.is_some() => Side::Closed,
            _ => Side::Open,
        }
    }
}

/// Union by shared keys, with iterative path compression so long chains cannot exhaust the stack.
fn components(keys: &[Vec<String>], include_plan: bool, side: impl Fn(usize) -> Option<Side>) -> Vec<usize> {
    fn root(parent: &mut [usize], mut i: usize) -> usize {
        while parent[i] != i {
            parent[i] = parent[parent[i]];
            i = parent[i];
        }
        i
    }
    let mut parent: Vec<_> = (0..keys.len()).collect();
    let mut owner = HashMap::new();
    for (i, row) in keys.iter().enumerate() {
        let Some(side) = side(i) else { continue };
        for key in row {
            if !include_plan && key.starts_with("plan:") {
                continue;
            }
            let other = *owner.entry((side, key)).or_insert(i);
            let current = root(&mut parent, i);
            parent[current] = root(&mut parent, other);
        }
    }
    for i in 0..parent.len() {
        parent[i] = root(&mut parent, i);
    }
    parent
}

/// An initial failure needs a replacement; it cannot be one. The legacy hub's projection.Facts
/// additionally treats a failed follow-up with an earlier Agent round as open work. It can never
/// be the finished sibling that covers a failed start on plan alone.
#[derive(Clone, Copy, Eq, PartialEq)]
enum Coverage {
    Failed,
    Active,
    Finished,
    Excluded,
}

fn coverage(t: &Todo, sessions: &Sessions<'_>, now: Time, policy: RetryPolicy) -> Coverage {
    if t.cancelled() {
        return Coverage::Excluded;
    }
    if present(&t.start_error) && (policy == RetryPolicy::Separate || t.initial_failure(sessions)) {
        return Coverage::Failed;
    }
    if t.done_at.is_some() && !present(&t.start_error) {
        return Coverage::Finished;
    }
    if t.kind.as_deref() != Some("concern") && t.someday_until.is_none_or(|until| until <= now) {
        return Coverage::Active;
    }
    Coverage::Excluded
}

fn covered(
    todos: &[&Todo],
    keys: &[Vec<String>],
    sessions: &Sessions<'_>,
    now: Time,
    policy: RetryPolicy,
) -> Vec<bool> {
    let roles: Vec<_> = todos.iter().map(|t| coverage(t, sessions, now, policy)).collect();
    let mut result = vec![false; todos.len()];
    if !roles.contains(&Coverage::Failed) {
        return result;
    }
    // A replacement may cross plans on a PR, issue or title. Only a real completion can
    // cover a failed sibling on plan alone, and both must have a close time in that pass.
    for closed in [false, true] {
        let roots = components(keys, closed, |i| {
            let t = todos[i];
            if closed {
                return (t.done_at.is_some() && matches!(roles[i], Coverage::Failed | Coverage::Finished))
                    .then_some(Side::Closed);
            }
            let deferred = t.someday_until.is_some_and(|until| now < until);
            let concern = t.kind.as_deref() == Some("concern") && roles[i] != Coverage::Finished;
            (!concern && roles[i] != Coverage::Excluded && (roles[i] == Coverage::Failed || !deferred))
                .then_some(Side::Open)
        });
        let mut replacement = vec![false; todos.len()];
        for (i, &root) in roots.iter().enumerate() {
            if roles[i] == Coverage::Finished || !closed && roles[i] == Coverage::Active {
                replacement[root] = true;
            }
        }
        for (i, &root) in roots.iter().enumerate() {
            result[i] |= roles[i] == Coverage::Failed && replacement[root];
        }
    }
    result
}

pub(super) fn group(todos: &[&Todo], sessions: &Sessions<'_>, now: Time) -> Projection {
    let keys: Vec<_> = todos.iter().map(|t| t.keys()).collect();
    let rows = partition(todos, &keys, sessions, now, RetryPolicy::Separate);
    let hub_legacy = todos
        .iter()
        .any(|t| present(&t.start_error))
        .then(|| partition(todos, &keys, sessions, now, RetryPolicy::HubLegacy))
        .filter(|legacy| *legacy != rows);
    Projection::Groups { rows, hub_legacy }
}

fn partition(todos: &[&Todo], keys: &[Vec<String>], sessions: &Sessions<'_>, now: Time, policy: RetryPolicy) -> Groups {
    let superseded = covered(todos, keys, sessions, now, policy);
    let placed: Vec<_> = todos
        .iter()
        .zip(superseded)
        .map(|(t, covered)| t.decide(sessions, now, None, covered))
        .collect();
    let roots = components(keys, true, |i| {
        let t = todos[i];
        (!t.open_concern()).then(|| placed[i].side(t, policy))
    });
    let mut result = Groups::default();
    // Roots are dense indices into the snapshot. No second hash table or per-group lookup is needed.
    let mut rows = vec![Vec::new(); todos.len()];
    for (i, root) in roots.into_iter().enumerate() {
        rows[root].push(i);
        // Count individual placements, even when a more urgent sibling leads a different section.
        let d = &placed[i];
        match d.section {
            Section::Cancelled => result.cancelled += 1,
            Section::Shelved => result.shelved += 1,
            Section::Done => result.finished += 1,
            Section::JustDone if d.rule == Rule::Closed => result.finished += 1,
            _ => result.open += 1,
        }
    }
    let mut ordered = Vec::with_capacity(rows.iter().filter(|row| !row.is_empty()).count());
    for mut row in rows.into_iter().filter(|row| !row.is_empty()) {
        row.sort_unstable_by_key(|&i| {
            let d = &placed[i];
            (d.section, d.rule == Rule::Superseded, Reverse(d.last), &todos[i].id)
        });
        let lead = row[0];
        let last = row.iter().map(|&i| placed[i].last).max().unwrap();
        ordered.push((placed[lead].section, Reverse(last), &todos[lead].id, row));
    }
    ordered.sort_unstable_by_key(|&(section, last, lead, _)| (section, last, lead));
    for (section, _, _, row) in ordered {
        let members = row.into_iter().map(|i| todos[i].id.clone()).collect();
        result.sections.entry(section).or_default().push(members);
    }
    result
}
