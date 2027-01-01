//! One settled, raw background round (`spec/fixtures/background-fold`), not a page splitter.
//! The server still owns live cards, page boundaries, timing and production timeline metadata.

#![forbid(unsafe_code)]

mod text;
mod tools;

use std::collections::{HashMap, HashSet};

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use crate::projection_input::{Record, Time};
use text::Prompt;
#[cfg(feature = "chat-replay")]
pub(crate) use text::cut_off;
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

#[derive(Debug, Deserialize, Eq, Hash, PartialEq)]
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
    client_msg_id: Option<String>,
    from: Option<String>,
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

// prompts.ItemSource accepts a persisted conversation only for the matching A2A delivery.
// Older supervision segments may lack relay_id, but a contradictory one is never trusted.
fn matches_delivery(id: &str, source: &crate::projection_input::MessageSource) -> bool {
    if id.is_empty() {
        return true;
    }
    match source.kind.as_str() {
        "conversation" => id.starts_with("persona-a2a-") && source.relay_id == id,
        "supervision" => id.strip_prefix("segment-once:").is_some_and(|relay| {
            relay.starts_with("relay-") && (source.relay_id.is_empty() || source.relay_id == relay)
        }),
        _ => false,
    }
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

    // FormalReplies marks automated stretches even when the source cannot authorize folding.
    // Resolve the opening once so the two decisions see the same legacy injection and owner level.
    fn provenance(&self) -> (Result<Origin, Lock>, bool) {
        let opening = text::opening(self.text());
        let client_id = self.client_msg_id.as_deref().unwrap_or_default();
        let local_text = self.kind == Kind::Text && self.from.as_deref().unwrap_or_default().is_empty();
        let metadata = opening.source.and_then(crate::projection_input::message_source);
        // An owner sentinel or malformed source vetoes text inference only. A quoted envelope
        // cannot erase the hub's explicit source or injection, including a failure's display mark.
        let pasted = opening.source.is_some() && metadata.is_none();
        let prompt = if self.injected.is_some() || !pasted {
            self.prompt(opening.body)
        } else {
            None
        };
        let persisted = metadata
            .filter(|meta| local_text && matches_delivery(client_id, meta))
            .map(|meta| Source {
                kind: Origin::deserialize(Value::String(meta.kind)).unwrap_or(Origin::Unknown),
                title: meta.title,
                owner_quoted: Some(meta.owner_quoted),
                owner_subscribed: Some(meta.owner_subscribed),
            });
        let source = self.source.as_deref().or(persisted.as_ref());
        if source.is_some_and(|s| s.owner_quoted == Some(true) || s.owner_subscribed == Some(true))
            || prompt == Some(Prompt::User)
        {
            return (Err(Lock::OwnerContent), false);
        }
        let relay = opening.relay && local_text && client_id.is_empty() && !pasted;
        let automated = prompt.is_some() || source.is_some_and(|s| s.kind != Origin::Unknown) || relay;
        if !automated || opening.quoted {
            return (Err(Lock::OwnerContent), automated);
        }
        let origin = match source {
            Some(source) => source.kind,
            None if relay && self.injected.is_none() => Origin::Conversation,
            None => match prompt {
                Some(Prompt::Supervision) => Origin::Supervision,
                Some(Prompt::Followup | Prompt::Continuation) => Origin::Followup,
                _ => return (Err(Lock::OwnerContent), automated),
            },
        };
        let fold = match origin {
            Origin::Followup if prompt == Some(Prompt::Continuation) => Err(Lock::OwnerContent),
            Origin::Followup
                if prompt.is_none()
                    && source
                        .and_then(|s| s.title.as_deref())
                        .is_none_or(|s| s.trim().is_empty()) =>
            {
                Err(Lock::Unknown)
            }
            Origin::Reaction | Origin::Notice | Origin::Extension | Origin::Unknown => Err(Lock::Unknown),
            _ => Ok(origin),
        };
        (fold, automated)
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
    let (origin, automated) = first.provenance();
    let mut facts = Evidence::default();
    if let Err(reason) = origin {
        facts.block(reason);
    }
    // The hub cannot publish a fold range without an opening instant. Go's zero time is not Unix epoch.
    const GO_ZERO: Time = Time(-62_135_596_800 * 1_000_000_000);
    if first.ts.is_none_or(|t| t == GO_ZERO) {
        facts.block(Lock::Unknown);
    }
    // Keep settled IDs to reject reuse, but retain call details only until their result.
    // Unpaired calls all apply the same lock and can only veto quiet evidence.
    let mut ids = HashSet::with_capacity(items.len());
    let mut seen_calls = HashSet::new();
    let mut calls = HashMap::new();
    let mut reply = None;
    let mut promoted = None;
    let mut seq = 0;
    for (i, item) in items.iter().enumerate() {
        if item.id.0.trim().is_empty() || !ids.insert(&item.id.0) || item.seq <= 0 || item.seq < seq {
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
                let id = item.tool_id()?;
                if !seen_calls.insert(id) {
                    return Err("duplicate tool call");
                }
                calls.insert(id, call);
            }
            Kind::ToolResult => {
                let call = calls.remove(item.tool_id()?).ok_or("unpaired tool result")?;
                facts.clean_finish = None;
                call.settle(item, i, &mut facts);
            }
            Kind::Text if item.formal_reply() => reply = Some(i),
            Kind::Notice if item.interrupt() && facts.clean_finish.is_none() => facts.promoted_or_failed = true,
            _ => (),
        }
    }
    for call in calls.values() {
        call.unpaired(&mut facts);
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
    let mark = visible.or(failure).filter(|_| automated).max(promoted);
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
