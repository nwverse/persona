//! Offline projection of the facts in `spec/fixtures/todo-wait`. This does not file the live list:
//! the manager still owns placement, clocks, reminders and the actual wake-up policy.

#![forbid(unsafe_code)]

mod park;
mod pull;
mod runs;

use std::collections::{HashMap, HashSet};

use serde::{Deserialize, Serialize};

use crate::ids_wire::TodoID;
use crate::projection_input::{Record, SessionKey, Time, optional_word, word};
use crate::todo::ReviewState;
use park::{Contact, Supervision, Watch};
use pull::{Blocker, Pull};
use runs::{Binding, Run, Session};

const INVALID: &str = "todo_wait: invalid facts";
const MINUTE: i128 = 60_000_000_000;
// A Go time.Time value at year one is the zero value, not a Unix epoch timestamp.
const GO_ZERO: Time = Time(-62_135_596_800_000_000_000);

fn instant<'de, D: serde::Deserializer<'de>>(d: D) -> Result<Option<Time>, D::Error> {
    Ok(Option::<Time>::deserialize(d)?.filter(|at| *at != GO_ZERO))
}

/// Reasons the supported facts can produce. Other input words cannot introduce a new wire kind.
#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Reason {
    PersonReply,
    MergeReview,
    PrMerge,
    ExternalEvent,
    Date,
    TodoHandoff,
    Agent,
    UsageLimit,
    Parked,
}

/// Only projected detail leaves the reducer. Omit empty text and absent instants like Go.
#[derive(Serialize)]
pub struct Projection<'a> {
    kind: Reason,
    #[serde(flatten)]
    details: Box<Details<'a>>,
}

#[derive(Default, Serialize)]
struct Details<'a> {
    #[serde(skip_serializing_if = "String::is_empty")]
    waiting_on: String,
    #[serde(skip_serializing_if = "str::is_empty")]
    reason: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    wake_condition: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    wake_at: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    until: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    since: Option<Time>,
    #[serde(skip_serializing_if = "String::is_empty")]
    url: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    handoff_todo_id: Option<TodoID>,
    #[serde(skip_serializing_if = "Option::is_none")]
    contact: Option<Contact>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pr_blockers: Vec<Blocker>,
    #[serde(skip_serializing_if = "str::is_empty")]
    step: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    watch: Option<Watch<'a>>,
}

impl Projection<'_> {
    fn new(kind: Reason) -> Self {
        Self {
            kind,
            details: Box::default(),
        }
    }

    pub fn kind(&self) -> Reason {
        self.kind
    }
}

#[derive(Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Request>);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    now: Time,
    todo: Box<Record<Row>>,
    #[serde(default)]
    sessions: Vec<Record<Session>>,
    #[serde(default)]
    steps: Vec<Record<Row>>,
}

// Nil child slices on old snapshots are empty; the outer inventory must still be an array.
fn records<'de, D: serde::Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<Vec<Record<T>>, D::Error> {
    Ok(Option::<Vec<Record<T>>>::deserialize(d)?.unwrap_or_default())
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum RowKind {
    Concern,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Row {
    id: TodoID,
    title: String,
    #[serde(default, deserialize_with = "optional_word")]
    kind: Option<RowKind>,
    part_of: Option<TodoID>,
    created_at: Option<Time>,
    updated_at: Option<Time>,
    done_at: Option<Time>,
    #[serde(default)]
    done_by: String,
    #[serde(default)]
    start_error: String,
    #[serde(default, deserialize_with = "records")]
    agents: Vec<Record<Binding>>,
    supervision: Option<Record<Supervision>>,
    #[serde(default)]
    pr_url: String,
    pr_status: Option<Record<Pull>>,
    #[serde(default, deserialize_with = "records")]
    other_prs: Vec<Record<Pull>>,
    #[serde(default, deserialize_with = "optional_word")]
    phase: Option<Phase>,
    wait_state: Option<Record<Runtime>>,
    #[serde(default, deserialize_with = "optional_word")]
    waiting_kind: Option<Ledger>,
    #[serde(default)]
    waiting_on: String,
    ask: Option<Record<Ask>>,
    delivery: Option<Record<Delivery>>,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Ledger {
    External,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Ask {
    #[serde(default)]
    verdict: String,
    asked_at: Option<Time>,
    #[serde(default, deserialize_with = "optional_word")]
    outcome: Option<Outcome>,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Outcome {
    Decide,
    Cannot,
    Done,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Delivery {
    #[serde(deserialize_with = "word")]
    state: DeliveryState,
    #[serde(default)]
    owner: bool,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum DeliveryState {
    Live,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Phase {
    Preparing,
    Working,
    Reviewing,
    NeedsYou,
    Ready,
    Waiting,
    Todo,
    Someday,
    Done,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Runtime {
    #[serde(deserialize_with = "word")]
    waiting_on: RuntimeCause,
    wait_target: Record<Target>,
    #[serde(default)]
    reason: String,
    #[serde(default, deserialize_with = "instant")]
    until: Option<Time>,
}

#[derive(Deserialize)]
struct Target {
    #[serde(default, deserialize_with = "optional_word")]
    kind: Option<TargetType>,
    #[serde(rename = "ref")]
    reference: String,
    #[serde(default)]
    summary: String,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum TargetType {
    Todo,
    Pr,
    Issue,
    Chat,
    Url,
    Time,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum RuntimeCause {
    User,
    Date,
    External,
    Dependency,
    #[serde(other)]
    Unknown,
}

fn first_line(text: &str) -> &str {
    text.lines().map(str::trim).find(|s| !s.is_empty()).unwrap_or_default()
}

impl Runtime {
    fn project(&self) -> Option<Projection<'_>> {
        let target = &self.wait_target;
        let reference = target.reference.trim();
        let summary = first_line(&target.summary);
        let mut out = Projection::new(match self.waiting_on {
            RuntimeCause::User => Reason::PersonReply,
            RuntimeCause::Date => Reason::Date,
            RuntimeCause::Dependency if target.kind == Some(TargetType::Todo) => Reason::TodoHandoff,
            RuntimeCause::External | RuntimeCause::Dependency => Reason::ExternalEvent,
            RuntimeCause::Unknown => return None,
        });
        let d = &mut out.details;
        d.reason = first_line(&self.reason);
        d.until = self.until;
        d.waiting_on = summary.into();
        if out.kind == Reason::Date {
            d.wake_at = self.until;
        }
        if out.kind == Reason::TodoHandoff {
            d.handoff_todo_id = (!reference.is_empty()).then(|| TodoID::new(reference));
        } else if summary.is_empty() {
            d.waiting_on = reference.into();
        }
        if matches!(
            target.kind,
            Some(TargetType::Pr | TargetType::Issue | TargetType::Chat | TargetType::Url)
        ) && pull::http_url(reference)
        {
            d.url = reference.into();
            if summary.is_empty()
                && target.kind == Some(TargetType::Pr)
                && let Some(label) = pull::label(reference)
            {
                d.waiting_on = label;
            }
        }
        Some(out)
    }
}

// For this projection Needs you and Working have the same effect: either outranks any wait.
// A ledger wait is lower than a leading step and only fills an otherwise idle row.
enum Placement<'a> {
    Active,
    CanWait,
    Waiting(Projection<'a>),
    Idle,
    Closed,
}

impl Row {
    fn place<'a>(&'a self, sessions: &HashMap<&SessionKey, &'a Session>, now: Time) -> Placement<'a> {
        use Placement::*;
        let sv = self.supervision.as_deref();
        if let Some(at) = self.done_at
            && (self.start_error.is_empty() || self.done_by.is_empty() && sv.is_some_and(|s| s.cancelled_after(at)))
        {
            return Closed;
        }
        if !self.start_error.is_empty() && !self.agents.iter().any(|a| a.prior(sessions.get(&a.key).copied())) {
            // A failed first launch retains done_at as its failure time, not as evidence of closing.
            let failed = self.done_at.or(self.updated_at).unwrap_or(GO_ZERO);
            return if now.0 < failed.0 + 48 * 60 * MINUTE {
                Active
            } else {
                Idle
            };
        }
        let review = sv.map(|s| s.state).unwrap_or_default();
        let ask = self
            .ask
            .as_ref()
            .filter(|a| !a.verdict.is_empty() && a.asked_at.is_some());
        // Row.phase is a runtime report, not a filed list phase. Only the structured wait
        // below reads it. Independent park, PR and child evidence can still decide the row.
        if matches!(review, ReviewState::NeedsUser | ReviewState::PendingReview)
            || ask.is_some_and(|a| matches!(a.outcome, Some(Outcome::Decide | Outcome::Cannot)))
            || self.delivery.as_ref().is_some_and(|d| d.owner)
        {
            return Active;
        }
        let mut limited = None;
        let mut blocked = None;
        let mut finished = false;
        let mut awaits_reply = false;
        let mut interrupted = false;
        let mut newer_activity = None;
        for link in self.agents.iter().filter(|a| a.active()) {
            let Some(&session) = sessions.get(&link.key) else {
                continue;
            };
            match session.read(now) {
                Run::Active => return Active,
                Run::AwaitsReply => awaits_reply = true,
                Run::Ignored => continue,
                Run::Interrupted(at) => {
                    // Links are newest first. A clean run supersedes an older error only
                    // if the new link or its progress came strictly after the interruption.
                    interrupted |= newer_activity <= Some(at);
                    continue;
                }
                Run::Limited(reset) => {
                    limited.get_or_insert((session, link, reset));
                    continue;
                }
                Run::Blocked(work) => {
                    blocked.get_or_insert((session, work));
                }
                Run::Finished => finished = true,
                Run::Idle => (),
            }
            newer_activity = newer_activity.max(session.since()).max(link.linked_at);
        }
        // Without a supervisor the interruption is an owner ask. Otherwise a park or
        // runtime wait still stands unless the worker is actually running or retrying.
        if interrupted && !sv.is_some_and(Supervision::supervised) {
            return Active;
        }
        if awaits_reply {
            return CanWait;
        }
        if let Some(sv) = sv
            && review == ReviewState::Parked
            && let Some(parked) = sv.parked.as_deref()
        {
            return parked.project(sv, now).map_or(Active, Waiting);
        }
        let accepted = review == ReviewState::Accepted && sv.is_some_and(|s| s.accepted());
        if !accepted
            && review != ReviewState::UserCheck
            && self.phase == Some(Phase::Waiting)
            && let Some(wait) = self.wait_state.as_ref().and_then(|w| w.project())
        {
            return Waiting(wait);
        }
        // Standing acceptance still gates a runtime wait above. Neither it nor a live
        // delivery settles an open concern, which can still be waiting for a PR.
        let settled = self.kind != Some(RowKind::Concern)
            && (accepted || self.delivery.as_ref().is_some_and(|d| d.state == DeliveryState::Live));
        if interrupted && !settled && !matches!(review, ReviewState::Parked | ReviewState::UserCheck) {
            return Active;
        }
        if finished || settled || ask.is_some_and(|a| matches!(a.outcome, None | Some(Outcome::Done))) {
            return Idle;
        }
        if let Some(pr) = self.open_pull(now) {
            return Waiting(pr.project());
        }
        if let Some((session, link, reset)) = limited {
            return Waiting(session.limit(link, reset));
        }
        if let Some((session, work)) = blocked {
            return Waiting(session.blocked(work));
        }
        Idle
    }

    fn ledger(&self) -> Option<Projection<'_>> {
        (self.waiting_kind == Some(Ledger::External)).then(|| {
            let mut wait = Projection::new(Reason::ExternalEvent);
            wait.details.reason = first_line(&self.waiting_on);
            wait
        })
    }
}

pub fn project(input: &Input) -> Result<Option<Projection<'_>>, &'static str> {
    let request = &*input.0;
    let mut sessions = HashMap::new();
    for s in &request.sessions {
        if !s.key.valid() || sessions.insert(&s.key, &**s).is_some() {
            return Err(INVALID);
        }
    }
    let parent = &**request.todo;
    let mut seen = HashSet::new();
    for row in std::iter::once(parent).chain(request.steps.iter().map(|s| &**s)) {
        if row.id.as_str().trim().is_empty() || !seen.insert(&row.id) || row.agents.iter().any(|a| !a.key.valid()) {
            return Err(INVALID);
        }
    }
    let own = parent.place(&sessions, request.now);
    if matches!(own, Placement::Active | Placement::CanWait | Placement::Closed) {
        return Ok(None);
    }
    let mut lead = None;
    let mut reply_step = false;
    for step in request
        .steps
        .iter()
        .filter(|s| s.part_of.as_ref() == Some(&parent.id) && !s.id.as_str().starts_with("todo_od_"))
    {
        let wait = match step.place(&sessions, request.now) {
            Placement::Active => return Ok(None),
            Placement::CanWait => {
                reply_step = true;
                continue;
            }
            Placement::Waiting(w) => Some(w),
            Placement::Idle => step.ledger(),
            Placement::Closed => None,
        };
        if let Some(mut wait) = wait {
            let key = (step.created_at, &step.id);
            if lead.as_ref().is_none_or(|(previous, _)| key < *previous) {
                wait.details.step = &step.title;
                lead = Some((key, wait));
            }
        }
    }
    // A plain reply is Can wait, below both the parent's own wait and a waiting
    // sibling. It still leads an idle row before the lower-priority ledger fallback.
    Ok(match own {
        Placement::Waiting(wait) => Some(wait),
        _ if lead.is_some() => lead.map(|(_, wait)| wait),
        _ if reply_step => None,
        _ => parent.ledger(),
    })
}

/// A non-waiting row is a successful JSON `null`, distinct from a native error.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > 4 << 20 {
        return Err(INVALID);
    }
    let input = serde_json::from_str(json).map_err(|_| INVALID)?;
    serde_json::to_string(&project(&input)?).map_err(|_| INVALID)
}
