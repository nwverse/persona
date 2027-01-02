//! Pure replay of an already authorized roster, bot ordering or chat list. The hub still
//! handles discovery, folder restrictions, permissions and all chat operations.

#![forbid(unsafe_code)]

mod line;

use std::borrow::Cow;
use std::cmp::Reverse;
use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use crate::ids_wire::{MachineID, SessionID};
use crate::projection_input::{Record, word};
use line::bot_line;

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Request>);

#[derive(Debug, Deserialize)]
#[serde(tag = "operation", rename_all = "lowercase", deny_unknown_fields)]
enum Request {
    Row {
        computer: Record<Computer>,
        roster: Box<Record<Roster>>,
    },
    Order {
        rows: Vec<Record<Ranked>>,
        pins: BTreeSet<RowId>,
    },
    Chats {
        #[serde(rename = "machineId")]
        machine: MachineID,
        node: Record<Node>,
        #[serde(rename = "mayCreate")]
        may_create: bool,
    },
}

#[derive(Debug, Deserialize, Serialize)]
#[serde(transparent)]
struct BotId(String);

#[derive(Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct RowId(String);

#[derive(Debug, Default, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct ChatId(String);

#[derive(Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct WaitingId(String);

#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "lowercase")]
enum State {
    Blocked,
    Working,
    Idle,
    #[default]
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Status {
    Unavailable,
    NeedsYou,
    Working,
    Paused,
    Idle,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize)]
struct Computer {
    id: MachineID,
    #[serde(default)]
    name: String,
    reachable: bool,
    #[serde(default)]
    chats: bool,
}

#[derive(Debug, Deserialize)]
struct Roster {
    bot_id: BotId,
    name: String,
    #[serde(default)]
    agent: String,
    #[serde(default)]
    agent_label: String,
    #[serde(default)]
    paused: bool,
    #[serde(default)]
    blocked: bool,
    #[serde(default)]
    specialty: String,
    #[serde(default)]
    home_session_id: ChatId,
    #[serde(default)]
    session_id: SessionID,
    #[serde(default)]
    last_active_ms: i64,
    #[serde(default)]
    folder: String,
    #[serde(default)]
    needs_you: usize,
    #[serde(default)]
    open: usize,
    #[serde(default, deserialize_with = "word")]
    state: State,
    #[serde(default)]
    last_said: String,
    #[serde(default)]
    ask: String,
    #[serde(default)]
    waiting: Vec<Record<Waiting>>,
}

impl Roster {
    fn status(&self, reachable: bool) -> Status {
        if !reachable || self.home_session_id.0.is_empty() {
            return Status::Unavailable;
        }
        if self.needs_you > 0 {
            return Status::NeedsYou;
        }
        match self.state {
            State::Blocked => Status::NeedsYou,
            State::Working => Status::Working,
            State::Idle | State::Unknown if self.paused => Status::Paused,
            State::Idle | State::Unknown => Status::Idle,
        }
    }
}

// Only these two filtered bot responses expose record slices. Keep the shared
// input wrapper decode-only and stream each authorized element directly.
fn records<S: serde::Serializer, T: Serialize>(rows: &[Record<T>], s: S) -> Result<S::Ok, S::Error> {
    s.collect_seq(rows.iter().map(|row| &**row))
}

fn empty_session(id: &SessionID) -> bool {
    id.as_str().is_empty()
}

fn zero(t: &i64) -> bool {
    *t == 0
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
struct Row<'a> {
    title: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    preview_text: Cow<'a, str>,
    can_send: bool,
    rank_time_ms: i64,
    bot: Bot<'a>,
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
struct Bot<'a> {
    bot_id: &'a BotId,
    machine_id: &'a MachineID,
    #[serde(skip_serializing_if = "str::is_empty")]
    machine_name: &'a str,
    #[serde(skip_serializing_if = "empty_session")]
    session_id: &'a SessionID,
    agent: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    agent_label: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    purpose: Cow<'a, str>,
    status: Status,
    needs_you: usize,
    open_items: usize,
    #[serde(skip_serializing_if = "str::is_empty")]
    ask: Cow<'a, str>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    chats_available: bool,
    #[serde(serialize_with = "records", skip_serializing_if = "<[Record<Waiting>]>::is_empty")]
    waiting: &'a [Record<Waiting>],
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    blocked: bool,
}

// Waiting items and chats keep node order. Read only the fields the row exposes;
// in particular, never pass through folders, raw questions or a node's `empty` flag.
#[derive(Debug, Deserialize, Serialize)]
#[serde(rename_all(serialize = "camelCase"))]
struct Waiting {
    id: WaitingId,
    #[serde(default, skip_serializing_if = "empty_session")]
    session_id: SessionID,
    #[serde(default, deserialize_with = "line::read", skip_serializing_if = "String::is_empty")]
    chat_title: String,
    #[serde(default, deserialize_with = "line::read", skip_serializing_if = "String::is_empty")]
    ask: String,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    closed: bool,
    #[serde(
        default,
        rename(deserialize = "only_in_orca"),
        skip_serializing_if = "std::ops::Not::not"
    )]
    terminal_only: bool,
}

#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
struct Ranked {
    id: RowId,
    #[serde(deserialize_with = "word")]
    status: Status,
    rank_time_ms: i64,
}

impl Ranked {
    fn waiting(&self) -> bool {
        // Like the native clients, display an unrecognized status as idle, never as waiting.
        let status = match self.status {
            Status::Unknown => Status::Idle,
            known => known,
        };
        status == Status::NeedsYou
    }
}

#[derive(Debug, Deserialize)]
struct Node {
    bot_id: BotId,
    #[serde(default)]
    can_create: bool,
    chats: Vec<Record<Chat>>,
}

#[derive(Debug, Deserialize, Serialize)]
#[serde(rename_all(serialize = "camelCase"))]
struct Chat {
    chat_id: ChatId,
    #[serde(default, skip_serializing_if = "empty_session")]
    session_id: SessionID,
    #[serde(default, deserialize_with = "line::read", skip_serializing_if = "String::is_empty")]
    title: String,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    home: bool,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    automatic: bool,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    closed: bool,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    can_open: bool,
    #[serde(default, skip_serializing_if = "zero")]
    last_active_ms: i64,
}

#[derive(Serialize)]
#[serde(untagged, rename_all_fields = "camelCase")]
enum Output<'a> {
    Row(Row<'a>),
    Order {
        order: Vec<&'a RowId>,
        needs_you: usize,
    },
    Chats {
        machine_id: &'a MachineID,
        bot_id: &'a BotId,
        can_create: bool,
        #[serde(serialize_with = "records")]
        chats: &'a [Record<Chat>],
    },
}

fn target(machine: &MachineID, bot: &BotId) -> Result<(), &'static str> {
    if machine.as_str().trim().is_empty() || bot.0.trim().is_empty() || bot.0.len() > 200 {
        return Err("agent_bots: invalid target");
    }
    Ok(())
}

// Validate even entries beyond the output cap. Compare a few IDs directly, then
// sort a compact reference index without disturbing the caller's display order.
fn valid_ids<T>(rows: &[T], id: impl Fn(&T) -> &str) -> bool {
    if rows.len() <= 16 {
        return rows.iter().enumerate().all(|(i, r)| {
            let key = id(r);
            !key.trim().is_empty() && !rows[..i].iter().any(|r| id(r) == key)
        });
    }
    let mut keys = Vec::with_capacity(rows.len());
    for r in rows {
        let key = id(r);
        if key.trim().is_empty() {
            return false;
        }
        keys.push(key);
    }
    keys.sort_unstable();
    !keys.windows(2).any(|w| w[0] == w[1])
}

fn row<'a>(computer: &'a Computer, b: &'a Roster) -> Result<Row<'a>, &'static str> {
    target(&computer.id, &b.bot_id)?;
    if !valid_ids(&b.waiting, |w| &w.id.0) {
        return Err("agent_bots: invalid waiting item");
    }
    // DiscoveredBot caps the registration title in bytes; botLine clips the bot's words in runes.
    let name = b.name.trim();
    let title = if name.is_empty() { &b.bot_id.0 } else { name };
    Ok(Row {
        title: &title[..title.floor_char_boundary(200)],
        preview_text: bot_line(&b.last_said),
        can_send: computer.reachable && !b.folder.is_empty() && !b.blocked,
        rank_time_ms: b.last_active_ms,
        bot: Bot {
            bot_id: &b.bot_id,
            machine_id: &computer.id,
            machine_name: &computer.name,
            session_id: &b.session_id,
            agent: &b.agent,
            agent_label: &b.agent_label,
            purpose: bot_line(&b.specialty),
            status: b.status(computer.reachable),
            needs_you: b.needs_you,
            open_items: b.open,
            ask: if b.needs_you > 0 {
                bot_line(&b.ask)
            } else {
                Cow::Borrowed("")
            },
            // HeldBots can retain the node's capability while the bot is away or blocked.
            chats_available: computer.chats && computer.reachable && !b.blocked,
            waiting: &b.waiting,
            blocked: b.blocked,
        },
    })
}

/// Order only the bot rows; the host keeps the other sources in their own slots.
/// A bot's row ID, not its roster ID, is the key in the user's pins.
pub fn project(input: &Input) -> Result<impl Serialize + '_, &'static str> {
    Ok(match &*input.0 {
        Request::Row { computer, roster } => Output::Row(row(computer, roster)?),
        Request::Order { rows, pins } => {
            if !valid_ids(rows, |r| &r.id.0) {
                return Err("agent_bots: invalid row identity");
            }
            let mut ranked = Vec::with_capacity(rows.len());
            let mut needs_you = 0;
            for r in rows {
                let waits = r.waiting();
                needs_you += usize::from(waits);
                ranked.push((!waits, !pins.contains(&r.id), Reverse(r.rank_time_ms), &r.id));
            }
            ranked.sort_unstable();
            Output::Order {
                order: ranked.into_iter().map(|(_, _, _, id)| id).collect(),
                needs_you,
            }
        }
        Request::Chats {
            machine,
            node,
            may_create,
        } => {
            target(machine, &node.bot_id)?;
            if !valid_ids(&node.chats, |c| &c.chat_id.0) {
                return Err("agent_bots: invalid chat identity");
            }
            // SessionBotChatsMax applies after the caller has excluded restricted sessions.
            Output::Chats {
                machine_id: machine,
                bot_id: &node.bot_id,
                can_create: *may_create && node.can_create,
                chats: &node.chats[..node.chats.len().min(200)],
            }
        }
    })
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| "agent_bots: invalid input")?;
    serde_json::to_string(&project(&input)?).map_err(|_| "agent_bots: invalid result")
}
