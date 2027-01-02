//! Input decisions and the small, explicit subset of a session returned on a ranked row.
//! In particular, a full input row can contain queued messages and private ancestry.

use crate::agent_view_wire::AgentView;
use crate::ids_wire::{MachineID, SessionID};
use crate::projection_input::{Time, go_timestamp};
use crate::turns::timestamp_text;
use serde::{Deserialize, Deserializer};
use serde_json::{Map, Value, json};

use super::{INVALID, SECOND};

pub(super) type Fields = Map<String, Value>;
pub(super) const ZERO: Time = Time(-62_135_596_800 * SECOND);

// The manager emits UTC at the top level and for last_opened_at, but preserves
// offsets on the session itself. Rank by the instant, never the text or offset.
#[derive(Eq, Ord, PartialEq, PartialOrd)]
pub(super) struct Stamp(Time, String);

impl<'de> Deserialize<'de> for Stamp {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let raw = String::deserialize(d)?;
        let (at, text) = normalized_time(&raw).ok_or_else(|| serde::de::Error::custom(INVALID))?;
        if at != ZERO && i64::try_from(at.0).is_err() {
            return Err(serde::de::Error::custom(INVALID));
        }
        Ok(Self(at, text))
    }
}

pub(super) fn normalized_time(raw: &str) -> Option<(Time, String)> {
    let at = go_timestamp(raw)?;
    let zone = if raw.ends_with('Z') { "Z" } else { &raw[raw.len() - 6..] };
    let zone = if matches!(zone, "+00:00" | "-00:00") { "Z" } else { zone };
    let mut text = raw[..19].to_owned();
    if matches!(raw.as_bytes()[19], b'.' | b',') {
        let digits = raw[20..].split(['Z', '+', '-']).next()?;
        let fraction = digits[..digits.len().min(9)].trim_end_matches('0');
        if !fraction.is_empty() {
            text.push('.');
            text.push_str(fraction);
        }
    }
    text.push_str(zone);
    Some((at, text))
}

impl Stamp {
    pub fn known(&self) -> Option<Time> {
        (self.0 != ZERO && self.0.0 != 0).then_some(self.0)
    }

    pub fn utc(&self) -> Option<String> {
        (self.0 != ZERO).then(|| timestamp_text(self.0.0)).flatten()
    }
}

// The generated view supplies the closed phase and reason kinds. Keep the
// manager's independent `unseen` bit even for kinds whose client codec omits it.
#[derive(Deserialize)]
#[serde(try_from = "Fields")]
pub(super) struct Attached {
    pub parsed: AgentView,
    fields: Value,
}

impl TryFrom<Fields> for Attached {
    type Error = &'static str;

    fn try_from(mut view: Fields) -> Result<Self, Self::Error> {
        let mut fields = json!({
            "phase":view.remove("phase").unwrap_or_else(|| "".into()),
            "rank":view.remove("rank").unwrap_or_else(|| 0.into()),
        });
        if let Some(counted) = view.get("counted")
            && counted.as_bool().ok_or(INVALID)?
        {
            fields["counted"] = true.into();
        }
        if let Some(raw) = view.get("reason").filter(|r| !r.is_null()) {
            fields["reason"] = super::summary::reason(raw.as_object().ok_or(INVALID)?)?;
        }
        let parsed = serde_json::from_value(fields.clone()).map_err(|_| INVALID)?;
        Ok(Self { parsed, fields })
    }
}

impl Attached {
    pub fn waiting(&self) -> bool {
        self.fields["reason"]["waiting"] == true
    }
    pub fn unseen(&self) -> bool {
        self.fields["reason"]["unseen"] == true
    }
}

#[derive(Default, Deserialize)]
#[serde(default)]
pub(super) struct Row {
    pub machine_id: MachineID,
    pub session_id: SessionID,
    pub view: Option<Attached>,
    pub status: String,
    pub state: String,
    pub pending_interactions: i64,
    pub turn_error: String,
    pub awaits_reply: bool,
    pub background_waiting: bool,
    pub quiet: bool,
    pub woke_by_task: bool,
    pub seen_at: Option<Stamp>,
    pub updated_at: Option<Stamp>,
    state_since: Option<Stamp>,
    assistant: bool,
    archived: bool,
    deleted: bool,
    is_subagent: bool,
    folded_under: SessionID,
    hidden_by_directory: bool,
    source_kind: String,
    agent: String,
    parent_thread_id: String,
    parent_session_id: SessionID,
    root_session_id: SessionID,
    host: String,
    pane_id: String,
    title: String,
    cwd: String,
    started_by_persona: bool,
    last_text: String,
    activity: String,
    #[serde(flatten)]
    extra: super::summary::Extra,
}

// A derived field of the Go session encoder. Use the already clipped last text.
fn current(activity: &str, last: &str) -> String {
    let text = if activity.trim().is_empty() { last } else { activity };
    let words = text.split_whitespace();
    let mut line: String = words
        .enumerate()
        .flat_map(|(i, word)| (i != 0).then_some(' ').into_iter().chain(word.chars()))
        .take(81)
        .collect();
    if line.chars().count() > 80 {
        line.pop();
        line.pop();
        line.push('…');
    }
    line
}

impl Row {
    pub fn bot(&self) -> bool {
        self.host == "botmux"
            || self.pane_id.starts_with("botmux:")
            || self.session_id.as_str().starts_with("pane:botmux:")
    }

    pub fn visible(&self) -> bool {
        let child = (self.agent == "codex" || self.source_kind.starts_with("codex_"))
            && (!self.parent_session_id.as_str().is_empty()
                || !self.parent_thread_id.is_empty()
                || (!self.root_session_id.as_str().is_empty() && self.root_session_id != self.session_id));
        !self.machine_id.as_str().trim().is_empty()
            && !self.session_id.as_str().trim().is_empty()
            && self.folded_under.as_str().is_empty()
            && !self.assistant
            && !self.archived
            && !self.deleted
            && !self.is_subagent
            && !child
            && !self.hidden_by_directory
    }

    pub fn summary(&self) -> Value {
        let mut row = json!({
            "machine_id": self.machine_id, "session_id": self.session_id,
            "started_by_persona": self.started_by_persona, "assistant": false,
            "title": self.title, "cwd": self.cwd, "state": self.state, "status": self.status,
            "pending_interactions": self.pending_interactions,
            "updated_at": self.updated_at.as_ref().map_or("0001-01-01T00:00:00Z", |v| &v.1),
        });
        for (key, stamp) in [("seen_at", &self.seen_at), ("state_since", &self.state_since)] {
            if let Some(value) = stamp
                && value.0 != ZERO
            {
                row[key] = json!(value.1);
            }
        }
        for (key, flag) in [
            ("awaits_reply", self.awaits_reply),
            ("background_waiting", self.background_waiting),
            ("quiet", self.quiet),
            ("woke_by_task", self.woke_by_task),
        ] {
            if flag {
                row[key] = true.into();
            }
        }
        let last: String = self.last_text.chars().take(200).collect();
        let progress = if self.state == "working" {
            current(&self.activity, &last)
        } else {
            String::new()
        };
        for (key, value) in [
            ("source_kind", &self.source_kind),
            ("host", &self.host),
            ("pane_id", &self.pane_id),
            ("agent", &self.agent),
            ("turn_error", &self.turn_error),
            ("activity", &self.activity),
            ("last_text", &last),
            ("current_summary", &progress),
        ] {
            if !value.is_empty() {
                row[key] = json!(value);
            }
        }
        if let Some(view) = &self.view {
            row["view"] = view.fields.clone();
        }
        if let Some(fields) = row.as_object_mut() {
            self.extra.append(fields);
        }
        row
    }
}
