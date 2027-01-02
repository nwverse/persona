//! Rule ranking of an already collected inventory. The caller supplies the clock
//! and side-table signals. This does not attach views, open sessions or mark them seen.

mod session;
mod summary;

use std::cmp::Reverse;
use std::collections::BTreeSet;

use crate::agent_view_wire::AgentPhase;
use crate::ids_wire::{MachineID, SessionID};
use crate::projection_input::{Record, Time, encode_sized, finite_number, nullable, record};
use crate::state::AgentState;
use crate::turns::timestamp_text;
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::Value;
use session::{Row, Stamp};

const INVALID: &str = "agent_highlights: invalid snapshot";
const SECOND: i128 = 1_000_000_000;
const DAY: i128 = 86_400 * SECOND;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Inventory {
    now: Stamp,
    #[serde(deserialize_with = "nullable")]
    records: Vec<Option<Record<Signals>>>,
}

#[derive(Default, Deserialize)]
#[serde(transparent)]
struct Frequency(#[serde(deserialize_with = "finite_number")] f64);

// A missing session has no reference, so the adapter drops that candidate
// without discarding valid rows from the same inventory.
fn session_row<'de, D: Deserializer<'de>>(d: D) -> Result<Row, D::Error> {
    crate::projection_input::optional_record(d).map(Option::unwrap_or_default)
}

#[derive(Deserialize)]
struct Signals {
    #[serde(default, deserialize_with = "session_row")]
    session: Row,
    seen_at: Option<Stamp>,
    last_opened_at: Option<Stamp>,
    last_user_msg_at: Option<Stamp>,
    #[serde(default, deserialize_with = "nullable")]
    open_ema: Frequency,
    #[serde(default, deserialize_with = "nullable")]
    muted: bool,
    #[serde(default, deserialize_with = "nullable")]
    pin_session: bool,
    #[serde(default, deserialize_with = "nullable")]
    pin_space: bool,
    #[serde(default, deserialize_with = "nullable")]
    folded: bool,
    #[serde(default, deserialize_with = "nullable")]
    hidden_by_directory: bool,
    #[serde(default, deserialize_with = "nullable")]
    is_botmux: bool,
    #[serde(default, deserialize_with = "nullable")]
    show_botmux: bool,
    #[serde(default, deserialize_with = "nullable")]
    todo_open: bool,
    #[serde(default, deserialize_with = "nullable")]
    todo_urgent: bool,
    #[serde(default, deserialize_with = "nullable")]
    todo_title: String,
    #[serde(default, deserialize_with = "nullable")]
    direction_member: bool,
    #[serde(default, deserialize_with = "nullable")]
    direction_title: String,
    #[serde(default, deserialize_with = "nullable")]
    supervised: bool,
    #[serde(default, deserialize_with = "nullable")]
    external: bool,
}

#[derive(Clone, Copy, PartialEq)]
enum Activity {
    Waiting,
    Error,
    Working,
    Background,
    JustFinished,
    Unread,
    Idle,
    Offline,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "snake_case")]
enum Signal {
    NeedsYou,
    Pinned,
    Unread,
    JustFinished,
    NewProgress,
    RecentMsg,
    RecentOpen,
    Working,
    Direction,
    Todo,
}

impl Signals {
    fn eligible(&self) -> bool {
        let s = &self.session;
        !self.folded && !self.hidden_by_directory && s.visible() && (self.show_botmux || !(self.is_botmux || s.bot()))
    }

    fn classify(&self) -> (Activity, bool, i64) {
        use Activity::*;
        let s = &self.session;
        let state = AgentState::from_client(Some(&s.state), None);
        let offline = s.status == "offline" || state == AgentState::Offline;
        if let Some(v) = &s.view {
            let view = &v.parsed;
            let reason = view.reason.as_ref().map(|r| r.kind());
            let active = match view.phase {
                AgentPhase::NeedsYou => Some(Waiting),
                AgentPhase::Error => Some(Error),
                AgentPhase::Working => Some(
                    if s.background_waiting || (reason == Some("background") && v.waiting()) {
                        Background
                    } else {
                        Working
                    },
                ),
                AgentPhase::Done => Some(match reason {
                    Some("just_finished") => JustFinished,
                    Some("unseen") => Unread,
                    _ if v.unseen() || state == AgentState::Unread => Unread,
                    _ => Idle,
                }),
                AgentPhase::Idle => Some(if offline || reason == Some("not_running") {
                    Offline
                } else {
                    Idle
                }),
                AgentPhase::Unknown(_) => None,
            };
            if let Some(active) = active {
                return (
                    active,
                    view.counted == Some(true) || (!self.muted && s.awaits_reply),
                    view.rank.max(0),
                );
            }
        }
        // The adapter falls back to the row as a whole, not just the unknown phase.
        let pending = state == AgentState::NeedsYou || s.pending_interactions > 0;
        let error = !s.turn_error.is_empty();
        let rank = if self.muted {
            9
        } else if pending {
            0
        } else if error {
            1
        } else if s.awaits_reply {
            2
        } else {
            9
        };
        let active = match state {
            _ if pending => Waiting,
            _ if error => Error,
            AgentState::Working if s.background_waiting => Background,
            AgentState::Working => Working,
            AgentState::Unread => Unread,
            _ if offline => Offline,
            _ => Idle,
        };
        (active, !self.muted && (pending || s.awaits_reply), rank)
    }
}

// Windows compare instants at nanosecond precision. Only decay floors elapsed
// seconds and caps the distance at one year. A future signal has full weight.
fn within(now: Time, at: Option<Time>, days: i128) -> bool {
    at.is_some_and(|t| now.0 - t.0 <= days * DAY)
}

fn decay(now: Time, at: Time, half_life: f64) -> f64 {
    let hours = ((now.0 - at.0).clamp(0, 365 * DAY) / SECOND) as f64 / 3600.0;
    2.0_f64.powf(-hours / half_life)
}

struct Engagement {
    now: Time,
    opened: Option<Time>,
    effective: Option<Time>,
    message: Option<Time>,
    updated: Option<Time>,
}

impl Engagement {
    fn new(r: &Signals, now: Time) -> Self {
        let opened = r.last_opened_at.as_ref().and_then(Stamp::known);
        let seen = r
            .session
            .seen_at
            .as_ref()
            .max(r.seen_at.as_ref())
            .and_then(Stamp::known);
        Self {
            now,
            opened,
            effective: opened.or(seen),
            message: r.last_user_msg_at.as_ref().and_then(Stamp::known),
            updated: r.session.updated_at.as_ref().and_then(Stamp::known),
        }
    }

    fn open_score(&self) -> f64 {
        let weight = self.effective.map_or(0.0, |at| 35.0 * decay(self.now, at, 12.0));
        if self.opened.is_some() { weight } else { weight * 0.6 }
    }

    fn score(&self, r: &Signals, active: Activity) -> (f64, Signal) {
        let pin = if r.pin_session {
            40.0
        } else if r.pin_space {
            12.0
        } else {
            0.0
        };
        let open = self.open_score();
        let msg = self.message.map_or(0.0, |at| 15.0 * decay(self.now, at, 24.0));
        let frequency = r.open_ema.0.max(0.0) * self.opened.map_or(1.0, |at| decay(self.now, at, 168.0));
        let ema = (2.0 * (1.0 + frequency).log2()).min(8.0);
        let (unread, done, working) = match active {
            Activity::Unread if !r.session.woke_by_task => (24.0, 0.0, 0.0),
            Activity::JustFinished => (0.0, 18.0, 0.0),
            Activity::Working => (0.0, 0.0, 16.0),
            Activity::Background => (0.0, 0.0, 6.0),
            _ => (0.0, 0.0, 0.0),
        };
        let progress = match (self.effective, self.updated) {
            (Some(start), Some(at)) if start < at => 15.0 * decay(self.now, at, 6.0),
            _ => 0.0,
        };
        let todo = if r.todo_urgent {
            12.0
        } else if r.todo_open {
            8.0
        } else {
            0.0
        };
        let direction = if r.direction_member { 7.0 } else { 0.0 };
        let mut noise: f64 = 0.0;
        if self.opened.is_none() {
            if r.session.quiet {
                noise += 25.0;
            }
            if r.session.woke_by_task {
                noise += 15.0;
            }
        }
        if matches!(active, Activity::Offline | Activity::Error) && !within(self.now, self.opened, 1) {
            noise += 20.0;
        }
        let score = pin + open + msg + ema + unread + done + working + progress + todo + direction - noise.min(45.0);
        // Keep the first maximum. Frequency and penalties contribute no reason.
        let mut best = (0.0, Signal::RecentOpen);
        for choice in [
            (pin, Signal::Pinned),
            (unread, Signal::Unread),
            (done, Signal::JustFinished),
            (progress, Signal::NewProgress),
            (msg, Signal::RecentMsg),
            (open, Signal::RecentOpen),
            (working, Signal::Working),
            (direction, Signal::Direction),
            (todo, Signal::Todo),
        ] {
            if choice.0 > best.0 {
                best = choice;
            }
        }
        (score, best.1)
    }
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "snake_case")]
enum Tier {
    NeedsYou,
    Focused,
    RecentQuiet,
}

// Field order matches the previously sorted JSON maps. Serialize each selected summary only once.
#[derive(Serialize)]
struct Highlight<'a> {
    #[serde(skip_serializing_if = "Option::is_none")]
    last_opened_at: Option<String>,
    machine_id: &'a MachineID,
    pinned: bool,
    reason_arg: &'a str,
    reason_code: Signal,
    score: f64,
    session_id: &'a SessionID,
    summary: Value,
}

#[derive(Serialize)]
struct Group<'a> {
    default_folded: bool,
    id: Tier,
    items: Vec<Highlight<'a>>,
    kind: Tier,
    title: &'static str,
}

#[derive(Serialize)]
struct Highlights<'a> {
    fallback_reason: &'static str,
    generated_at: String,
    groups: Vec<Group<'a>>,
    mode: &'static str,
}

struct Ranked<'a> {
    row: &'a Signals,
    priority: bool,
    order: i64,
    recency: Option<Time>,
    position: usize,
    score: f64,
    reason: Signal,
}

impl<'a> Ranked<'a> {
    fn select(r: &'a Signals, now: Time, position: usize) -> Option<(Tier, Self)> {
        let s = &r.session;
        let times = Engagement::new(r, now);
        let (active, waits, rank) = r.classify();
        let own = !(r.supervised || s.quiet || r.external);
        let pinned = r.pin_session || r.pin_space;
        let make = |tier, priority, order, recency, score: f64, reason| {
            let score = (score * 10.0).round() / 10.0;
            // Focused uses the displayed score's half-point bucket, not the raw sum.
            let order = if matches!(tier, Tier::Focused) {
                -(score * 2.0).round() as i64
            } else {
                order
            };
            Some((
                tier,
                Self {
                    row: r,
                    priority,
                    order,
                    recency,
                    position,
                    score,
                    reason,
                },
            ))
        };
        let fresh_stop = active == Activity::Error
            && own
            && !r.muted
            && within(now, times.updated, 1)
            && times.opened <= times.updated;
        if waits || fresh_stop {
            let recency = times.message.max(times.opened).max(times.updated);
            let score = (if waits { 1000.0 } else { 950.0 } - rank as f64).max(0.0);
            return make(Tier::NeedsYou, !waits, rank, recency, score, Signal::NeedsYou);
        }
        let active_now = matches!(
            active,
            Activity::Working | Activity::Background | Activity::Unread | Activity::JustFinished
        );
        let engaged = within(now, times.effective, 7)
            || within(now, times.message, 7)
            || r.todo_open
            || r.todo_urgent
            || r.direction_member;
        if pinned || (!r.muted && (active_now || engaged)) {
            let (score, reason) = times.score(r, active);
            if pinned || active_now || (own && within(now, times.message, 3)) || score >= 15.0 {
                return make(
                    Tier::Focused,
                    !(own || pinned),
                    0,
                    times.effective.max(times.updated),
                    score,
                    reason,
                );
            }
        }
        if (times.opened.is_some() || !r.muted) && within(now, times.effective, 7) {
            return make(
                Tier::RecentQuiet,
                false,
                0,
                times.effective,
                times.open_score(),
                Signal::RecentOpen,
            );
        }
        None
    }

    fn tie(&self) -> impl Iterator<Item = u8> {
        let s = &self.row.session;
        s.session_id
            .as_str()
            .bytes()
            .chain([0])
            .chain(s.machine_id.as_str().bytes())
    }

    fn compare(&self, other: &Self) -> std::cmp::Ordering {
        let key = |r: &Self| (r.priority, r.order, Reverse(r.recency));
        // Distinct IDs containing NUL can compare equal as session + NUL + machine.
        // Retain arrival order in that case, including across the cap.
        key(self)
            .cmp(&key(other))
            .then_with(|| self.tie().cmp(other.tie()))
            .then_with(|| self.position.cmp(&other.position))
    }

    fn item(&self) -> Highlight<'a> {
        let r = self.row;
        let arg = match self.reason {
            Signal::Todo => r.todo_title.trim(),
            Signal::Direction => r.direction_title.trim(),
            _ => "",
        };
        Highlight {
            last_opened_at: r.last_opened_at.as_ref().and_then(Stamp::utc),
            machine_id: &r.session.machine_id,
            pinned: r.pin_session,
            reason_arg: arg,
            reason_code: self.reason,
            score: self.score,
            session_id: &r.session.session_id,
            summary: r.session.summary(),
        }
    }
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    if input.len() > crate::REPLAY_LIMIT {
        return Err(INVALID);
    }
    let Inventory { now, records } = record(input).ok_or(INVALID)?;
    let now = now.known().ok_or(INVALID)?;
    let mut seen = BTreeSet::new();
    let (mut needs, mut focused, mut recent) = (Vec::new(), Vec::new(), Vec::new());
    for (position, r) in records.iter().flatten().enumerate() {
        if !r.eligible() || !seen.insert((&r.session.machine_id, &r.session.session_id)) {
            continue;
        }
        if let Some((tier, ranked)) = Ranked::select(r, now, position) {
            match tier {
                Tier::NeedsYou => needs.push(ranked),
                Tier::Focused => focused.push(ranked),
                Tier::RecentQuiet => recent.push(ranked),
            }
        }
    }
    let mut groups = Vec::new();
    for (tier, mut list, cap) in [
        (Tier::NeedsYou, needs, usize::MAX),
        (Tier::Focused, focused, 25),
        (Tier::RecentQuiet, recent, 15),
    ] {
        if list.is_empty() {
            continue;
        }
        if list.len() > cap {
            list.select_nth_unstable_by(cap, Ranked::compare);
            list.truncate(cap);
        }
        list.sort_unstable_by(Ranked::compare);
        groups.push(Group {
            default_folded: matches!(tier, Tier::RecentQuiet) && !groups.is_empty(),
            id: tier,
            items: list.iter().map(Ranked::item).collect(),
            kind: tier,
            title: "",
        });
    }
    let count = groups.iter().map(|g| g.items.len()).sum::<usize>();
    let result = Highlights {
        fallback_reason: "",
        generated_at: timestamp_text(now.0).ok_or(INVALID)?,
        groups,
        mode: "rules",
    };
    encode_sized(&result, 96 + 400 * count).ok_or(INVALID)
}
