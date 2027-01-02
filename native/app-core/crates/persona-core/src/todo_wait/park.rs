//! A park carries evidence, not a command to execute or a relative deadline.

use serde::{Deserialize, Serialize};

use super::{Projection, Reason, Record, ReviewState, Time, TodoID, word};
use crate::ids_wire::{ConversationID, MachineID};

#[derive(Deserialize)]
pub(super) struct Supervision {
    #[serde(default)]
    supervisor: ConversationID,
    #[serde(default, deserialize_with = "word")]
    pub state: ReviewState,
    pub parked: Option<Record<Park>>,
    #[serde(default, deserialize_with = "super::records")]
    reviews: Vec<Record<Review>>,
}

impl Supervision {
    pub(super) fn supervised(&self) -> bool {
        !self.supervisor.as_str().is_empty()
    }

    pub(super) fn cancelled_after(&self, failed: Time) -> bool {
        self.state == ReviewState::Cancelled
            && self
                .reviews
                .last()
                .is_some_and(|r| r.verdict == ReviewState::Cancelled && r.at >= failed)
    }

    pub(super) fn accepted(&self) -> bool {
        self.reviews.last().is_some_and(|r| r.verdict == ReviewState::Accepted)
    }
}

#[derive(Deserialize)]
struct Review {
    at: Time,
    #[serde(deserialize_with = "word")]
    verdict: ReviewState,
}

#[derive(Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum WaitingOn {
    SomeoneElse,
    ExternalEvent,
    Date,
    TodoHandoff,
    #[default]
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
pub(super) struct Park {
    #[serde(default)]
    reason: String,
    #[serde(default, deserialize_with = "super::instant")]
    until: Option<Time>,
    #[serde(default, deserialize_with = "super::instant")]
    follow_up_at: Option<Time>,
    #[serde(default, deserialize_with = "word")]
    waiting_on: WaitingOn,
    evidence: Option<Record<Evidence>>,
    handoff: Option<Record<Handoff>>,
    watch_observation: Option<Record<Observation>>,
    #[serde(default)]
    watch_stopped: bool,
}

#[derive(Deserialize)]
struct Handoff {
    todo_id: TodoID,
    #[serde(default)]
    title: String,
    #[serde(default)]
    check: String,
}

#[derive(Clone, Copy, Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum EvidenceType {
    Watch,
    PersonReply,
    MergeReview,
    ExternalEvent,
    Date,
    #[default]
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Evidence {
    #[serde(default, deserialize_with = "word")]
    kind: EvidenceType,
    #[serde(default)]
    target: String,
    #[serde(default)]
    wake: String,
    #[serde(default)]
    url: String,
    contact: Option<Record<Contact>>,
    watch: Option<Record<Check>>,
}

#[derive(Deserialize, Serialize)]
pub(super) struct Contact {
    channel: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    sender: String,
    #[serde(
        default,
        deserialize_with = "super::instant",
        skip_serializing_if = "Option::is_none"
    )]
    sent_at: Option<Time>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    request: String,
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
enum Trigger {
    ExitCode,
    Changed,
    Match,
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
enum Risk {
    Low,
    High,
    Forbidden,
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
enum FailureCode {
    Unavailable,
    Timeout,
    Cancelled,
    InvalidResult,
    ExecutionFailed,
}

fn zero(n: &i64) -> bool {
    *n == 0
}

#[derive(Deserialize, Serialize)]
struct Check {
    #[serde(skip_serializing)]
    park_at: Option<Time>,
    machine: MachineID,
    command: String,
    interval_s: i64,
    timeout_s: i64,
    #[serde(default, skip_serializing_if = "zero")]
    max_wait_s: i64,
    #[serde(default, skip_serializing_if = "zero")]
    stall_after_s: i64,
    #[serde(deserialize_with = "word")]
    trigger: Trigger,
    #[serde(default)]
    exit_code: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    r#match: String,
    #[serde(deserialize_with = "word")]
    risk: Risk,
}

#[derive(Deserialize, Serialize)]
struct Observation {
    #[serde(
        default,
        deserialize_with = "super::instant",
        skip_serializing_if = "Option::is_none"
    )]
    checked_at: Option<Time>,
    #[serde(skip_serializing_if = "Option::is_none")]
    result: Option<Record<Reading>>,
    #[serde(default, skip_serializing_if = "zero")]
    failures: i64,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    hit: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    failure: Option<Record<Failure>>,
}

#[derive(Deserialize, Serialize)]
struct Reading {
    exit_code: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    output_hash: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    summary: String,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    matched: bool,
}

#[derive(Deserialize, Serialize)]
struct Failure {
    #[serde(deserialize_with = "word")]
    code: FailureCode,
    message: String,
}

#[derive(Serialize)]
pub(super) struct Watch<'a> {
    #[serde(flatten)]
    check: &'a Check,
    park_at: Time,
    #[serde(skip_serializing_if = "Option::is_none")]
    observation: Option<&'a Observation>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    stopped: bool,
}

impl Park {
    fn kind(&self) -> Reason {
        if self.handoff.is_some() || self.waiting_on == WaitingOn::TodoHandoff {
            return Reason::TodoHandoff;
        }
        match self.evidence.as_ref().map(|e| e.kind).unwrap_or_default() {
            EvidenceType::Watch | EvidenceType::ExternalEvent => Reason::ExternalEvent,
            EvidenceType::PersonReply => Reason::PersonReply,
            EvidenceType::MergeReview => Reason::MergeReview,
            EvidenceType::Date => Reason::Date,
            EvidenceType::Unknown => match self.waiting_on {
                WaitingOn::SomeoneElse => Reason::PersonReply,
                WaitingOn::ExternalEvent => Reason::ExternalEvent,
                WaitingOn::Date => Reason::Date,
                WaitingOn::TodoHandoff => Reason::TodoHandoff,
                WaitingOn::Unknown => Reason::Parked,
            },
        }
    }

    pub(super) fn project(&self, sv: &Supervision, now: Time) -> Option<Projection<'_>> {
        // A passed deadline is still a wait until the hub acts. An exhausted reminder is an owner ask.
        if self.handoff.is_none() && self.follow_up_at.is_some_and(|at| now >= at) {
            return None;
        }
        let mut out = Projection::new(self.kind());
        let d = &mut out.details;
        let review = sv.reviews.last();
        d.reason = self.reason.trim();
        d.until = self.until;
        if out.kind == Reason::Date {
            d.wake_at = self.until;
        }
        d.since = review
            .filter(|r| r.verdict == ReviewState::Parked && r.at != super::GO_ZERO)
            .map(|r| r.at);
        if let Some(h) = &self.handoff {
            d.waiting_on = h.title.trim().into();
            d.wake_condition = h.check.trim();
            d.handoff_todo_id = (!h.todo_id.as_str().trim().is_empty()).then(|| h.todo_id.clone());
        } else if let Some(e) = &self.evidence {
            d.waiting_on = e.target.trim().into();
            d.wake_condition = e.wake.trim();
            d.url = e.url.trim().into();
            if e.kind == EvidenceType::Watch
                && let Some(check) = e.watch.as_deref()
            {
                d.watch = Some(Watch {
                    check,
                    // A legacy watch can predate its review. The required field then keeps its
                    // original value (Go's zero time when absent); never invent a review or wake.
                    park_at: review.map(|r| r.at).or(check.park_at).unwrap_or(super::GO_ZERO),
                    observation: self.watch_observation.as_deref(),
                    stopped: self.watch_stopped,
                });
            }
            if let Some(c) = e.contact.as_deref().filter(|c| !c.channel.trim().is_empty()) {
                d.since = c.sent_at.or(d.since);
                if d.url.is_empty() {
                    d.url = c.url.trim().into();
                }
                d.contact = Some(Contact {
                    channel: c.channel.trim().into(),
                    sender: c.sender.trim().into(),
                    sent_at: c.sent_at,
                    url: c.url.trim().into(),
                    request: c.request.trim().into(),
                });
            }
        }
        Some(out)
    }
}
