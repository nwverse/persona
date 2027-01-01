//! Offline replay of fleetstate's node-row decoration. A client reading a published
//! row still consumes its state and reply flags as given, never by running this code.

#![forbid(unsafe_code)]

mod asks;
mod closeout;

use crate::background_fold::cut_off;
use crate::projection_input::{Record, Time, optional_word, word};
use crate::state::{AgentState, utc_timestamp};
use serde::{Deserialize, Serialize};
use std::borrow::Cow;

const INVALID: &str = "bot_sessions: invalid input";
// Go time.Time{} is not the Unix epoch. A receipt for the zero instant is absent.
const ZERO: Time = Time(-62_135_596_800_000_000_000);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input {
    row: Record<Row>,
    seen_at: String,
}

#[derive(Deserialize, Serialize, Default)]
struct BotId(String);

#[derive(Deserialize, Serialize, Default)]
#[serde(default)]
struct BotMark {
    id: BotId,
    name: String,
    home: bool,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    untitled: bool,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    blocked: bool,
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum HostStatus {
    Working,
    Blocked,
    Done,
    Idle,
    Interrupted,
    Offline,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum Source {
    Runtime,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum Phase {
    Working,
    Done,
    Blocked,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum WaitOn {
    User,
    Agent,
    External,
    Transient,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Work {
    #[serde(default, deserialize_with = "optional_word")]
    phase: Option<Phase>,
    #[serde(default, deserialize_with = "optional_word")]
    on: Option<WaitOn>,
    #[serde(default)]
    line: String,
    #[serde(default)]
    deferred: bool,
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum BackgroundKind {
    Shell,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct BackgroundTask {
    #[serde(default, deserialize_with = "optional_word")]
    kind: Option<BackgroundKind>,
    #[serde(default)]
    daemon: bool,
}

#[derive(Deserialize)]
struct Run {
    #[serde(default)]
    running: bool,
}

#[derive(Deserialize)]
struct LoopMarker {}

#[derive(Deserialize)]
struct TurnId(String);

// Ignore unrelated and future node fields, including stale output fields. Only the
// interrupted status consults the prior state. No row-level receipt replaces seen_at.
fn prior_state<'de, D: serde::Deserializer<'de>>(d: D) -> Result<AgentState, D::Error> {
    let raw = Option::<String>::deserialize(d)?;
    Ok(AgentState::from_client(raw.as_deref(), None))
}

#[derive(Deserialize)]
struct Row {
    #[serde(deserialize_with = "word")]
    status: HostStatus,
    #[serde(default, deserialize_with = "prior_state")]
    state: AgentState,
    bot: Option<Record<BotMark>>,
    #[serde(default, deserialize_with = "optional_word")]
    source_kind: Option<Source>,
    updated_at: Option<Time>,
    runtime_read_turn: Option<TurnId>,
    runtime_read_at: Option<Time>,
    said_at: Option<Time>,
    #[serde(default)]
    quiet_end: bool,
    #[serde(default)]
    runtime_marked_unread: bool,
    #[serde(default)]
    archived: bool,
    #[serde(default)]
    starting: bool,
    #[serde(default)]
    assistant: bool,
    #[serde(default)]
    pending_interactions: u64,
    #[serde(default)]
    last_text: String,
    #[serde(default)]
    asks_read: bool,
    #[serde(default)]
    asks: String,
    #[serde(default)]
    turn_error: String,
    #[serde(default)]
    turn_error_code: String,
    #[serde(default)]
    turn_error_kind: String,
    #[serde(default)]
    start_error: String,
    #[serde(default)]
    start_error_code: String,
    #[serde(default)]
    failure_reason: String,
    #[serde(rename = "loop")]
    active_loop: Option<Record<LoopMarker>>,
    work: Option<Record<Work>>,
    background: Option<Vec<Record<BackgroundTask>>>,
    background_stalled_since: Option<Time>,
    subagents: Option<Vec<Record<Run>>>,
    workflows: Option<Vec<Record<Run>>>,
}

#[derive(Serialize)]
struct Projection<'a> {
    state: AgentState,
    awaits_reply: bool,
    unseen_result: bool,
    asks: Cow<'a, str>,
    bot: Option<&'a BotMark>,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Background {
    None,
    StalledShells,
    Running,
}

fn seen(updated: Time, receipt: Option<Time>) -> bool {
    receipt.is_some_and(|t| t != ZERO && t.0 >= updated.0 - 2_000_000_000)
}

impl Row {
    fn background(&self) -> Background {
        if self
            .subagents
            .iter()
            .chain(&self.workflows)
            .flatten()
            .any(|r| r.running)
        {
            return Background::Running;
        }
        let stalled = self
            .background_stalled_since
            .is_some_and(|time| (1..=i128::from(u32::MAX)).contains(&time.0.div_euclid(1_000_000_000)));
        let mut work = Background::None;
        for task in self.background.iter().flatten().filter(|t| !t.daemon) {
            if !stalled || task.kind != Some(BackgroundKind::Shell) {
                return Background::Running;
            }
            work = Background::StalledShells;
        }
        work
    }

    fn result_seen(&self, receipt: Option<Time>) -> bool {
        if !self.quiet_end {
            return seen(self.updated_at.unwrap_or(ZERO), receipt);
        }
        let said = self.said_at.unwrap_or(ZERO);
        said == ZERO || seen(said, receipt) || seen(said, self.runtime_read_at)
    }

    fn state(&self, result_seen: bool, background: Background) -> AgentState {
        use AgentState::{Idle, NeedsYou, Offline, Unknown, Unread, Working};
        if self.pending_interactions > 0 {
            return NeedsYou;
        }
        match self.status {
            HostStatus::Done => {
                // RuntimeReadTurn is meaningful only on a finished runtime row.
                let manual = self.source_kind == Some(Source::Runtime)
                    && self.runtime_marked_unread
                    && self.runtime_read_turn.as_ref().is_some_and(|turn| !turn.0.is_empty());
                if self.archived || result_seen && (self.quiet_end || !manual) {
                    Idle
                } else {
                    Unread
                }
            }
            HostStatus::Interrupted => match self.state {
                NeedsYou => NeedsYou,
                Working => Working,
                _ if self.starting || background != Background::None => Working,
                Offline => Offline,
                _ => Unknown,
            },
            HostStatus::Idle => Idle,
            HostStatus::Working => Working,
            HostStatus::Blocked => NeedsYou,
            HostStatus::Offline => Offline,
            HostStatus::Unknown => Unknown,
        }
    }

    // PendingUnseenResult with both external quiet verdicts false, as in the fleetstate replay.
    fn pending_result(&self, background: Background) -> bool {
        if self.status != HostStatus::Done
            || self.pending_interactions == 0
            || self.archived
            || self.updated_at.unwrap_or(ZERO) == ZERO
            || self.starting
            || !self.start_error.is_empty()
            || !self.start_error_code.is_empty()
            || !self.turn_error_code.is_empty()
            || !self.turn_error.trim().is_empty()
            || !self.turn_error_kind.trim().is_empty()
            || !self.failure_reason.trim().is_empty()
            || background == Background::Running
        {
            return false;
        }
        let text = match self.work.as_deref() {
            Some(w) if w.phase == Some(Phase::Blocked) => return false,
            Some(w) if w.phase == Some(Phase::Done) && !w.line.is_empty() => &w.line,
            _ => &self.last_text,
        };
        !text.trim().is_empty() && !cut_off(text)
    }

    fn awaits(&self, state: AgentState, background: Background, asks: &str) -> bool {
        if self.assistant
            || !matches!(state, AgentState::Idle | AgentState::Unread)
            || !self.turn_error.is_empty()
            || self.active_loop.is_some()
            || background != Background::None
        {
            return false;
        }
        match self.work.as_deref() {
            Some(w) if w.phase == Some(Phase::Done) => false,
            Some(w) if w.phase == Some(Phase::Blocked) => w.on == Some(WaitOn::User) && !w.deferred,
            _ => !asks.is_empty(),
        }
    }

    fn decorate(&self, receipt: Option<Time>) -> Projection<'_> {
        let bot = self.bot.as_deref().filter(|b| !b.id.0.is_empty() || !b.name.is_empty());
        let background = self.background();
        let result_seen = bot.is_some() || self.result_seen(receipt);
        let state = self.state(result_seen, background);
        // Do not even inspect a bot's closing words. A plain row may keep a question
        // without awaiting a reply, for example when a card is already waiting.
        let asks = if bot.is_some() {
            Cow::Borrowed("")
        } else if self.asks_read || !self.asks.is_empty() || self.last_text.ends_with('…') {
            Cow::Borrowed(self.asks.as_str())
        } else {
            Cow::Owned(asks::extract(&self.last_text))
        };
        Projection {
            state,
            awaits_reply: bot.is_none() && self.awaits(state, background, &asks),
            unseen_result: !result_seen && self.pending_result(background),
            asks,
            // appendSession retains even an empty mark, but Session.Bot() does not
            // use a mark without an ID or name to suppress a plain row's result.
            bot: self.bot.as_deref(),
        }
    }
}

/// The comparison record is explicit even where the hub omits zero values on the wire.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let receipt = if input.seen_at.is_empty() {
        None
    } else {
        Some(Time(utc_timestamp(&input.seen_at).ok_or(INVALID)?))
    };
    serde_json::to_string(&input.row.decorate(receipt)).map_err(|_| "bot_sessions: invalid result")
}
