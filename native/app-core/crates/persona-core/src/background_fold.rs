//! One settled, raw background round (`spec/fixtures/background-fold`), not a page splitter.
//! The server still owns live cards, page boundaries, timing and production timeline metadata.

#![forbid(unsafe_code)]

mod text;
mod tools;

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use crate::projection_input::{Record, Time};
use tools::Call;

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Round>);

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Round {
    items: Vec<Record<Item>>,
}

#[derive(Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
pub struct ItemId(String);

#[derive(Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd)]
#[serde(transparent)]
struct ToolId(String);

#[derive(Debug, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Role {
    User,
    Assistant,
    System,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Text,
    Image,
    ToolUse,
    ToolResult,
    Notice,
    Thinking,
    TurnDuration,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Origin {
    Patrol,
    Followup,
    Supervision,
    Conversation,
    ScheduledTask,
    // These are automated for display marks too, but this replay does not classify their folds.
    Reaction,
    Notice,
    Extension,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize)]
struct Source {
    kind: Origin,
    title: Option<String>,
    owner_quoted: Option<bool>,
    owner_subscribed: Option<bool>,
}

#[derive(Debug, Deserialize)]
struct Injection {
    kind: Option<String>,
    state: Option<String>,
    level: Option<String>,
}

#[derive(Debug, Deserialize)]
struct Stored {
    complete: bool,
}

// Only the record fields read by this projection. Other hub data on a row is additive.
#[derive(Debug, Deserialize)]
struct Item {
    id: ItemId,
    seq: i64,
    ts: Option<Time>,
    role: Role,
    kind: Kind,
    source: Option<Record<Source>>,
    injected: Option<Record<Injection>>,
    text: Option<String>,
    is_error: Option<bool>,
    narration: Option<bool>,
    codex_heartbeat_quiet: Option<bool>,
    model_refusal: Option<Map<String, Value>>,
    supervision_user: Option<bool>,
    task: Option<Map<String, Value>>,
    wake: Option<bool>,
    queued: Option<bool>,
    tool_use_id: Option<ToolId>,
    tool_name: Option<String>,
    #[serde(default, deserialize_with = "tools::tool_input")]
    tool_input: Option<Value>,
    full_size: Option<u64>,
    stored: Option<Record<Stored>>,
}

/// The settled timeline reason, in the precedence order used by `timelinewire.Decide`.
#[derive(Clone, Copy, Debug, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Lock {
    OwnerContent,
    Pending,
    FailureOrAlert,
    Unknown,
}

#[derive(Debug, Serialize)]
pub struct Projection<'a> {
    pub folds: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub lock: Option<Lock>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub marked: Option<&'a ItemId>,
}

impl Item {
    fn text(&self) -> &str {
        self.text.as_deref().unwrap_or_default()
    }

    fn opening(&self) -> bool {
        self.role == Role::User
            && matches!(self.kind, Kind::Text | Kind::Image)
            && self.tool_use_id.is_none()
            && self.task.is_none()
    }

    fn owner_input(&self) -> bool {
        self.source
            .as_ref()
            .is_some_and(|s| s.owner_quoted == Some(true) || s.owner_subscribed == Some(true))
            || self.injected.as_ref().and_then(|i| i.level.as_deref()) == Some("user")
            || crate::turns::protects_user(self.text())
    }

    // FormalReplies marks automated stretches even when the source alone cannot authorize folding.
    fn automated(&self) -> bool {
        !self.owner_input()
            && (self.injected.is_some() || self.source.as_ref().is_some_and(|s| s.kind != Origin::Unknown))
    }

    fn origin(&self) -> Result<Origin, Lock> {
        let injected = self.injected.as_deref();
        let state = injected.and_then(|i| i.state.as_deref());
        let text = self.text().trim();
        let leading = &text[..text.len() - crate::turns::leading_context_stripped(text).len()];
        // A historical relay can carry the owner's quote only in its leading context blocks.
        if !self.automated() || leading.contains("kind=\"owner-request\"") {
            return Err(Lock::OwnerContent);
        }
        let origin = match self.source.as_deref() {
            Some(source) => source.kind,
            None => match (injected.and_then(|i| i.kind.as_deref()), state) {
                (Some("system"), Some("supervise")) => Origin::Supervision,
                (Some("followup"), _) => Origin::Followup,
                _ => return Err(Lock::OwnerContent),
            },
        };
        match origin {
            Origin::Followup if matches!(state, Some("limit_continue" | "limit_fallback" | "wake")) => {
                Err(Lock::OwnerContent)
            }
            Origin::Followup
                if injected.is_none()
                    && self
                        .source
                        .as_ref()
                        .and_then(|s| s.title.as_deref())
                        .is_none_or(|s| s.trim().is_empty()) =>
            {
                Err(Lock::Unknown)
            }
            Origin::Reaction | Origin::Notice | Origin::Extension | Origin::Unknown => Err(Lock::Unknown),
            _ => Ok(origin),
        }
    }

    fn tool_id(&self) -> Result<&ToolId, &'static str> {
        self.tool_use_id
            .as_ref()
            .filter(|id| !id.0.trim().is_empty())
            .ok_or("missing tool identity")
    }

    fn incomplete(&self) -> bool {
        self.full_size.unwrap_or_default() != 0 || self.stored.as_ref().is_some_and(|s| !s.complete)
    }
}

#[derive(Default)]
struct Evidence {
    lock: Option<Lock>,
    // A quiet close can retire prose. Suppressing a trailing runtime error needs stronger proof:
    // a clean supervision finish with no later tool work or attempted owner alert.
    silent: bool,
    quiet_schedule: Option<bool>,
    clean_finish: Option<usize>,
    promoted_or_failed: bool,
}

impl Evidence {
    fn block(&mut self, reason: Lock) {
        self.lock = Some(self.lock.map_or(reason, |old| old.min(reason)));
    }
}

/// Compare a single round with `FoldBackground`, `TimelineEntries` and `MarkFormalReplies`.
/// Malformed input is never a successful decision to hide a round.
pub fn project(input: &Input) -> Result<Projection<'_>, &'static str> {
    let items = &input.0.items;
    let Some(first) = items.first() else {
        return Err("empty round");
    };
    if !first.opening() || first.queued == Some(true) || items.len() > 10_000 {
        return Err("expected one bounded round");
    }
    let origin = first.origin();
    let mut facts = Evidence::default();
    if let Err(reason) = origin {
        facts.block(reason);
    }
    // The hub cannot publish a fold range without an opening instant. Go's zero time is not Unix epoch.
    const GO_ZERO: Time = Time(-62_135_596_800 * 1_000_000_000);
    if first.ts.is_none_or(|t| t == GO_ZERO) {
        facts.block(Lock::Unknown);
    }
    let mut ids = BTreeSet::new();
    let mut calls = BTreeMap::new();
    let mut reply = None;
    let mut promoted = None;
    let mut seq = 0;
    for (i, item) in items.iter().enumerate() {
        if item.id.0.trim().is_empty() || !ids.insert(&item.id) || item.seq <= 0 || item.seq < seq {
            return Err("invalid round identity or order");
        }
        seq = item.seq;
        if item.wake == Some(true) || (i > 0 && item.opening()) {
            return Err("multiple round boundaries");
        }
        if item.kind == Kind::Unknown || item.role == Role::Unknown {
            facts.block(Lock::Unknown);
        }
        if item.supervision_user == Some(true) {
            promoted = Some(i);
            facts.promoted_or_failed = true;
            if !item.failure() {
                facts.block(Lock::OwnerContent);
            }
        }
        match item.kind {
            Kind::ToolUse => {
                let call = Call::read(item)?;
                facts.clean_finish = None;
                if !call.closes_round() {
                    reply = None;
                }
                call.observe(&mut facts);
                if calls.insert(item.tool_id()?, Some(call)).is_some() {
                    return Err("duplicate tool call");
                }
            }
            Kind::ToolResult => {
                let call = calls
                    .get_mut(item.tool_id()?)
                    .and_then(Option::take)
                    .ok_or("unpaired tool result")?;
                facts.clean_finish = None;
                call.settle(item, i, &mut facts);
            }
            Kind::Text if item.formal_reply() => reply = Some(i),
            Kind::Notice if item.interrupt() && facts.clean_finish.is_none() => facts.promoted_or_failed = true,
            _ => (),
        }
    }
    if calls.values().any(Option::is_some) {
        facts.block(Lock::Unknown);
    }
    let silent = facts
        .clean_finish
        .filter(|_| origin == Ok(Origin::Supervision) && !facts.promoted_or_failed);
    let failure = items
        .iter()
        .enumerate()
        .rfind(|(i, item)| item.failure() && !(silent.is_some_and(|at| *i > at) && item.tail_noise()))
        .map(|(i, _)| i);
    if failure.is_some() {
        facts.block(Lock::FailureOrAlert);
    }
    let visible = reply.filter(|_| !facts.silent && facts.quiet_schedule != Some(true));
    if visible.is_some() {
        facts.block(Lock::OwnerContent);
    }
    // FormalReplies marks a closing answer before considering the last failure. A pre-existing
    // promotion is never removed, including on a non-automated input.
    let mark = visible.or(failure).filter(|_| first.automated()).max(promoted);
    Ok(Projection {
        folds: facts.lock.is_none(),
        lock: facts.lock,
        marked: mark.map(|i| &items[i].id),
    })
}

/// All bridges use the same closed request and report only static errors, never transcript content.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| "background_fold: invalid input")?;
    let result = project(&input).map_err(|_| "background_fold: invalid round")?;
    serde_json::to_string(&result).map_err(|_| "background_fold: invalid result")
}
