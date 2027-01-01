//! Resolve run evidence by the full machine/session pair, in link order, not session list order.

use serde::Deserialize;

use super::{MINUTE, Projection, Reason, Record, SessionKey, Time, optional_word, word};

#[derive(Deserialize)]
pub(super) struct Binding {
    #[serde(flatten)]
    pub key: SessionKey,
    #[serde(default)]
    title: String,
    pub linked_at: Option<Time>,
    released_at: Option<Time>,
    dismissed_at: Option<Time>,
    #[serde(default)]
    start_error: String,
}

impl Binding {
    pub(super) fn prior(&self, session: Option<&Session>) -> bool {
        self.dismissed_at.is_none()
            && self.start_error.is_empty()
            && session.is_none_or(|s| !s.starting && s.start_error.is_empty())
    }

    pub(super) fn active(&self) -> bool {
        self.released_at.is_none() && self.dismissed_at.is_none() && self.start_error.is_empty()
    }
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum State {
    NeedsYou,
    Working,
    Unread,
    Idle,
    Offline,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Status {
    Blocked,
    Working,
    Offline,
    #[serde(other)]
    Other,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Stop {
    UsageLimit,
    #[serde(other)]
    Other,
}

#[derive(Deserialize)]
pub(super) struct Session {
    #[serde(flatten)]
    pub key: SessionKey,
    #[serde(default)]
    title: String,
    #[serde(default, deserialize_with = "optional_word")]
    state: Option<State>,
    #[serde(default, deserialize_with = "optional_word")]
    status: Option<Status>,
    #[serde(default)]
    pending_interactions: u32,
    #[serde(default)]
    archived: bool,
    #[serde(default)]
    deleted: bool,
    #[serde(default)]
    starting: bool,
    #[serde(default)]
    start_error: String,
    #[serde(default)]
    background_working: bool,
    #[serde(default)]
    awaits_reply: bool,
    #[serde(default, deserialize_with = "super::instant")]
    state_since: Option<Time>,
    #[serde(default, deserialize_with = "super::instant")]
    updated_at: Option<Time>,
    #[serde(default)]
    turn_error: String,
    #[serde(default, deserialize_with = "optional_word")]
    turn_error_kind: Option<Stop>,
    #[serde(default, deserialize_with = "super::instant")]
    turn_error_resets_at: Option<Time>,
    work: Option<Record<Work>>,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Phase {
    Working,
    Blocked,
    Done,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum On {
    User,
    Agent,
    External,
    Transient,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
pub(super) struct Work {
    #[serde(deserialize_with = "word")]
    phase: Phase,
    #[serde(default, deserialize_with = "optional_word")]
    on: Option<On>,
    #[serde(default)]
    wait: String,
    #[serde(default)]
    line: String,
    #[serde(default)]
    then: String,
    #[serde(default, deserialize_with = "super::instant")]
    wake_at: Option<Time>,
    #[serde(default, deserialize_with = "super::instant")]
    turn_at: Option<Time>,
    #[serde(default, deserialize_with = "super::instant")]
    resets_at: Option<Time>,
    #[serde(default)]
    deferred: bool,
    closeout: Option<Record<Report>>,
    agent: Option<Record<Agent>>,
    ci: Option<Record<Check>>,
}

#[derive(Deserialize)]
struct Report {
    #[serde(deserialize_with = "word")]
    status: Closeout,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Closeout {
    Done,
    NotDone,
    Blocked,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Agent {
    #[serde(default)]
    label: String,
}

#[derive(Deserialize)]
struct Check {
    #[serde(default)]
    repo: String,
    #[serde(default)]
    number: i64,
    #[serde(default, deserialize_with = "super::instant")]
    fallback_at: Option<Time>,
}

pub(super) enum Run<'a> {
    Active,
    AwaitsReply,
    Ignored,
    Interrupted(Time),
    Limited(Option<Time>),
    Blocked(&'a Work),
    Finished,
    Idle,
}

impl Session {
    pub(super) fn read(&self, now: Time) -> Run<'_> {
        if self.archived || self.deleted {
            return Run::Ignored;
        }
        let state = self.state.unwrap_or(match self.status {
            Some(Status::Offline) => State::Offline,
            Some(Status::Working) => State::Working,
            Some(Status::Blocked) => State::NeedsYou,
            _ if self.pending_interactions > 0 => State::NeedsYou,
            _ => State::Idle,
        });
        let work = self.work.as_deref();
        if matches!(state, State::NeedsYou | State::Working)
            || self.starting
            || self.background_working
            || work.is_some_and(|w| w.phase == Phase::Working)
        {
            return Run::Active;
        }
        let retrying = state != State::Unread
            && work.is_some_and(|w| {
                w.phase == Phase::Blocked
                    && w.on == Some(On::Transient)
                    && w.wake_at.is_some_and(|at| now.0 < at.0 + 5 * MINUTE)
            });
        if matches!(state, State::Unread | State::Idle) {
            if !self.turn_error.is_empty() {
                let reset = self.turn_error_resets_at.or_else(|| work?.resets_at);
                let grace = reset
                    .filter(|_| self.turn_error_kind == Some(Stop::UsageLimit))
                    .map(|t| Time(t.0 + 10 * MINUTE));
                if self.turn_error_kind == Some(Stop::UsageLimit) && grace.is_none_or(|end| now < end) {
                    return Run::Limited(reset);
                }
                if !retrying && !work.is_some_and(|w| w.deferred) {
                    return Run::Interrupted(self.since().max(grace).unwrap_or(super::GO_ZERO));
                }
            }
            if self.awaits_reply {
                return Run::AwaitsReply;
            }
        }
        let report = work.and_then(|w| w.closeout.as_ref()).map(|r| r.status);
        if report == Some(Closeout::Done) {
            return Run::Finished;
        }
        // Unread rules out blockedOn even when the agent reported not_done or blocked.
        if state == State::Unread {
            return if matches!(report, Some(Closeout::NotDone | Closeout::Blocked)) {
                Run::Idle
            } else {
                Run::Finished
            };
        }
        if let Some(work) = work.filter(|w| w.phase == Phase::Blocked) {
            match work.on {
                Some(On::Agent) => return Run::Blocked(work),
                Some(On::External) if work.wait.is_empty() && work.agent.is_none() => return Run::Active,
                Some(On::External) if work.resets_at.is_none() => return Run::Blocked(work),
                Some(On::Transient) if retrying => return Run::Active,
                _ => (),
            }
        }
        Run::Idle
    }

    pub(super) fn since(&self) -> Option<Time> {
        self.work
            .as_ref()
            .and_then(|w| w.turn_at)
            .or(self.state_since)
            .or(self.updated_at)
    }

    pub(super) fn limit(&self, binding: &Binding, reset: Option<Time>) -> Projection<'_> {
        let mut out = Projection::new(Reason::UsageLimit);
        let title = if self.title.is_empty() {
            &binding.title
        } else {
            &self.title
        };
        out.details.waiting_on = title.trim().into();
        out.details.since = self.since();
        out.details.wake_at = self.work.as_ref().and_then(|w| w.wake_at).or(reset);
        out
    }

    pub(super) fn blocked<'a>(&self, work: &'a Work) -> Projection<'a> {
        let agent = work.on == Some(On::Agent);
        let mut out = Projection::new(if agent { Reason::Agent } else { Reason::ExternalEvent });
        let d = &mut out.details;
        d.since = self.since();
        d.wake_at = work.wake_at;
        d.reason = work.wait.trim();
        if d.reason.is_empty() {
            d.reason = work.line.trim();
        }
        d.wake_condition = work.then.trim();
        if agent && let Some(link) = &work.agent {
            d.waiting_on = link.label.trim().into();
        }
        if let Some(ci) = &work.ci {
            d.until = ci.fallback_at;
            if ci.number > 0 {
                if d.waiting_on.is_empty() {
                    d.waiting_on = format!("PR #{}", ci.number);
                }
                let repo = ci.repo.trim().trim_matches('/');
                if !repo.is_empty() {
                    d.url = format!("https://github.com/{repo}/pull/{}", ci.number);
                }
            }
        }
        out
    }
}
