//! Assistant composer entries (`spec/fixtures/entries`). One snapshot in, ordered row keys and counts out.
//! This is the shared local split, before screen-only filters, the conversation's own cards and Later.
//! It neither replaces a manager's tray nor computes a global Needs you badge.

#![forbid(unsafe_code)]

mod agents;
mod input;
mod tray;
mod triage;

use std::cmp::Reverse;
use std::collections::{BTreeMap, HashMap, HashSet};

use serde::Serialize;

use crate::ids_wire::TodoID;
use agents::{Agents, Work};
use input::{Time, Todo, View};

pub use agents::Activity;
pub use input::Input;
pub use tray::{Entry, Tray, TrayRow};

/// The shared split uses Apple's review timeout. When Android differs it replaces these lists together,
/// including empty lists. A calm verification is split out of `needs_you` by all three readers; Android
/// and web also separate Parked from `running`. Only web separates all supervisor reviews.
#[derive(Debug, Default, Eq, PartialEq, Serialize)]
pub struct Lists {
    pub needs_you: Vec<String>,
    pub running: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub supervisor_review: Vec<String>,
}

#[derive(Debug, Default, Serialize)]
pub struct Projection {
    #[serde(flatten)]
    pub shared: Lists,
    pub shelved: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub android: Option<Lists>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub finished: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub finished_new: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub web_review: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub web_verify: Vec<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub web_parked: Vec<String>,
    /// Active background work, or explicit null for an actual wait without work. Ordinary rows have no entry.
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub activity: BTreeMap<String, Option<Activity>>,
    pub tray: Tray,
}

/// The To-dos rank before decision/review overrides. Lower is earlier.
#[derive(Clone, Copy, Debug, Eq, Hash, Ord, PartialEq, PartialOrd)]
enum Status {
    NeedsYou = 0,
    Interrupted = 10,
    UsageLimit = 15,
    Failed = 30,
    Working = 40,
    Waiting = 45,
    NotStarted = 50,
    Unread = 60,
    FollowUp = 70,
}

impl Status {
    fn resting(self) -> bool {
        matches!(self, Self::NotStarted | Self::Unread | Self::FollowUp)
    }
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
enum Place {
    Hidden,
    Asking(Time),
    Decision,
    Verify,
    Review { overdue: bool, uncounted: bool },
    Running,
    Parked,
    Shelved,
    Finished { ended: Time, fresh: bool },
}

#[derive(Eq, Ord, PartialEq, PartialOrd)]
enum Order<'a> {
    Plan(&'a str, usize),
    Task(&'a TodoID),
}

struct Slot<'a> {
    todo: &'a Todo,
    view: Option<&'a View>,
    at: Time,
    order: Order<'a>,
    starting: bool,
    failed: bool,
    superseded: bool,
}

struct Row<'a> {
    slot: Slot<'a>,
    key: String,
    rank: u8,
    place: Place,
    work: Work,
}

impl Input {
    fn view<'a>(&'a self, todo: &'a Todo) -> Option<&'a View> {
        self.views.get(&todo.id).or(todo.view.as_ref())
    }

    fn slots(&self) -> Vec<Slot<'_>> {
        let covered = triage::superseded(self);
        let mut plan_slots = HashMap::new();
        for p in self.plans.values().filter(|p| p.conversation == self.conversation) {
            for (i, step) in p.tasks.iter().enumerate() {
                if let Some(id) = &step.todo_id {
                    plan_slots.entry(id).or_insert((p, i, step));
                }
            }
        }
        let cards: HashSet<_> = self
            .feed
            .iter()
            .filter(|item| {
                item.conversation == self.conversation
                    && matches!(item.kind.as_str(), "task" | "receipt" | "report" | "review")
            })
            .filter_map(|item| item.reference.as_deref())
            .collect();
        let mut slots = Vec::with_capacity(if self.conversation == self.main {
            self.todos.len()
        } else {
            0
        });
        slots.extend(self.todos.iter().filter_map(|t| {
            let plan = plan_slots.get(&t.id);
            let here = Some(&self.conversation);
            if self.conversation != self.main
                && t.origin.as_ref() != here
                && t.supervision.as_ref().and_then(|s| s.supervisor.as_ref()) != here
                && t.effective_direction_id.as_ref() != here
                && t.direction_id.as_ref() != here
                && plan.is_none()
                && !cards.contains(t.id.as_str())
            {
                return None;
            }
            let view = self.view(t);
            let superseded = covered.contains(&t.id)
                || t.failed_start_superseded == Some(true)
                || view.and_then(|v| v.reason.as_deref()) == Some("superseded");
            let (at, order) = plan.map_or((t.created_at, Order::Task(&t.id)), |(p, i, _)| {
                (p.created_at, Order::Plan(&p.id, *i))
            });
            let failed = t.failed(view)
                || (!t.closed()
                    && t.agents.is_empty()
                    && plan.is_some_and(|(p, _, step)| {
                        t.plan_id.as_ref() == Some(&p.id) && step.error.as_ref().is_some_and(|error| !error.is_empty())
                    }));
            let starting = t.plan_id.is_some() || plan.is_some_and(|(p, _, _)| p.state != "dismissed");
            Some(Slot {
                todo: t,
                view,
                at,
                order,
                starting,
                failed,
                superseded,
            })
        }));
        slots
    }

    fn allows_cross_chat_space(&self, space: Option<&str>) -> bool {
        match space {
            None | Some("") => true,
            Some(id) => self
                .excluded_cross_chat_spaces
                .as_ref()
                .is_some_and(|excluded| !excluded.contains(id)),
        }
    }

    fn waiting_plans(&self, policy: ReviewPolicy) -> Vec<String> {
        // Exclusions only affect other conversations in Main. Android always stays local.
        let cross_chat = matches!(policy, ReviewPolicy::Apple) && self.conversation == self.main;
        let mut plans: Vec<_> = self
            .plans
            .values()
            .filter(|plan| {
                (plan.conversation == self.conversation
                    || (cross_chat && self.allows_cross_chat_space(plan.space.as_deref())))
                    && (plan.state == "open"
                        || (plan.state == "started"
                            && plan.tasks.iter().any(|task| task.permission_deferred == Some(true))))
            })
            .collect();
        plans.sort_by_key(|p| (p.created_at, &p.id));
        plans.iter().map(|p| format!("plan:{}", p.id)).collect()
    }

    fn messages(&self) -> Vec<String> {
        self.feed
            .iter()
            .filter(|item| {
                item.conversation == self.conversation
                    && item.kind == "message"
                    && item.reference.as_ref().is_some_and(|r| !r.is_empty())
                    && item
                        .body
                        .as_ref()
                        .is_none_or(|b| b.sent_at.is_none() && b.filed_at.is_none() && b.dismissed_at.is_none())
            })
            .map(|item| format!("message:{}", item.id))
            .collect()
    }
}

/// A direct working step can start an untouched parent, but cannot unshelve an idle parent with its own Agent.
fn classify<'a>(slots: Vec<Slot<'a>>, agents: &Agents<'a>, now: Time) -> Vec<Row<'a>> {
    let mut child = HashMap::new();
    let mut work = Vec::with_capacity(slots.len());
    for slot in &slots {
        let todo = slot.todo;
        let mut facts = agents.work(todo);
        if slot.failed {
            facts.status = Status::Failed;
        }
        if !todo.closed()
            && !slot.superseded
            && matches!(facts.status, Status::Working | Status::Waiting)
            && let Some(parent) = &todo.part_of
        {
            let status = child.entry(parent).or_insert(facts.status);
            *status = (*status).min(facts.status);
        }
        work.push(facts);
    }
    slots
        .into_iter()
        .zip(work)
        .map(|(slot, mut work)| {
            // A running child changes its parent's rank, not an explicit hold on that parent.
            if work.status == Status::NotStarted
                && slot.todo.review() != input::ReviewState::Parked
                && slot.todo.wait.is_none()
                && let Some(&active) = child.get(&slot.todo.id)
            {
                work.status = active;
                work.live = true;
            }
            let key = format!("task:{}", slot.todo.id);
            let place = slot.place(&work, now);
            let rank = slot.rank(work.status);
            Row {
                slot,
                key,
                rank,
                place,
                work,
            }
        })
        .collect()
}

#[derive(Clone, Copy)]
enum ReviewPolicy {
    Apple,
    Android,
}

fn mobile_lists(
    input: &Input,
    rows: &[Row<'_>],
    first: &[String],
    messages: &[String],
    dock: &[String],
    policy: ReviewPolicy,
) -> Lists {
    let mut lists = Lists {
        needs_you: first.to_vec(),
        ..Lists::default()
    };
    lists.needs_you.extend(input.waiting_plans(policy));
    let mut ranked: Vec<_> = rows
        .iter()
        .filter(|r| {
            matches!(
                r.place,
                Place::Running | Place::Parked | Place::Decision | Place::Verify | Place::Review { .. }
            )
        })
        .collect();
    // Android ranks ties by the to-do's creation time, Apple by its card's anchor. Both preserve input order on ties.
    ranked.sort_by_key(|r| {
        (
            r.rank,
            Reverse(match policy {
                ReviewPolicy::Apple => r.slot.at,
                ReviewPolicy::Android => r.slot.todo.created_at,
            }),
        )
    });
    for row in ranked {
        match (row.place, policy) {
            (Place::Decision | Place::Verify, _) | (Place::Review { overdue: true, .. }, ReviewPolicy::Apple) => {
                lists.needs_you.push(row.key.clone())
            }
            (Place::Review { .. }, _) => {
                lists.running.push(row.key.clone());
                lists.supervisor_review.push(row.key.clone());
            }
            _ => lists.running.push(row.key.clone()),
        }
    }
    lists.needs_you.extend_from_slice(messages);
    lists.running.extend_from_slice(dock);
    lists
}

/// Project a caller-timed, single-manager snapshot. Reject ambiguous identities rather than silently losing rows.
pub fn project(input: &Input) -> Result<Projection, &'static str> {
    input.validate()?;
    let slots = input.slots();
    let agents = Agents::new(input, &slots);
    let mut rows = classify(slots, &agents, input.now);
    let mut asking = Vec::new();
    let mut activity = BTreeMap::new();
    for row in &mut rows {
        match row.place {
            Place::Asking(first) => asking.push((first, row.key.clone())),
            Place::Running if row.work.activity.is_some() || row.work.status == Status::Waiting => {
                activity.insert(row.key.clone(), row.work.activity.take());
            }
            _ => {}
        }
    }
    let mut dock = Vec::new();
    if input.conversation == input.main {
        // As in DockAgent.shown, a session tagged with an automatic task is not a free Agent just
        // because its task page has not arrived. Only a known manual task can release a tagged row.
        let manual_ids: HashSet<_> = input.todos.iter().filter(|t| !t.dispatched()).map(|t| &t.id).collect();
        let mut manual: Vec<_> = input
            .sessions
            .iter()
            .filter(|s| s.todo.as_ref().is_none_or(|tie| manual_ids.contains(&tie.id)))
            .filter_map(|s| agents.dock(s).map(|state| (s, state)))
            .collect();
        manual.sort_by_key(|(s, _)| (Reverse(s.state_since), &s.key));
        for (session, status) in manual {
            let key = session.row_key();
            if status == Status::NeedsYou {
                asking.push((agents.first_ask(session), key));
            } else {
                if let Some(work) = session.activity() {
                    activity.insert(key.clone(), Some(work));
                }
                dock.push(key);
            }
        }
    }
    asking.sort_by_key(|(first, _)| *first);
    let first: Vec<_> = asking.into_iter().map(|(_, key)| key).collect();
    let messages = input.messages();
    let shared = mobile_lists(input, &rows, &first, &messages, &dock, ReviewPolicy::Apple);
    // Only plans (cross-chat visibility and time anchors) and overdue reviews can change Android's
    // lists. In the common case avoid a second stable sort and a second owned copy of every key.
    let android = (!input.plans.is_empty()
        || rows
            .iter()
            .any(|r| matches!(r.place, Place::Review { overdue: true, .. })))
    .then(|| mobile_lists(input, &rows, &first, &messages, &dock, ReviewPolicy::Android))
    .filter(|lists| *lists != shared);
    let tray = tray::project(input, &rows, &dock);
    let mut shelved: Vec<_> = rows.iter().filter(|row| row.place == Place::Shelved).collect();
    shelved.sort_by_key(|row| (row.rank, Reverse(row.slot.at)));
    Ok(Projection {
        android,
        shared,
        shelved: shelved.iter().map(|row| row.key.clone()).collect(),
        finished: tray.finished.keys(),
        finished_new: tray
            .finished
            .rows
            .iter()
            .filter(|r| r.fresh)
            .map(|r| r.key.clone())
            .collect(),
        web_review: tray.review.keys(),
        web_parked: tray.parked.keys(),
        web_verify: tray.verify.keys(),
        activity,
        tray,
    })
}
