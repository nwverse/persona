//! The manager copies a subset of the row, not its unrecognized metadata.
//! Project those optional fields before ranking: a malformed field is a bad
//! snapshot even if the row would later be filtered or fall below the cap.

use super::session::{Fields, ZERO};
use super::{INVALID, SECOND};
use crate::projection_input::go_timestamp;
use crate::turns::timestamp_text;
use serde::Deserialize;
use serde_json::{Value, json};

#[derive(Default, Deserialize)]
#[serde(try_from = "Fields")]
pub(super) struct Extra(Fields);

impl Extra {
    pub fn append(&self, row: &mut Fields) {
        row.extend(self.0.clone());
    }
}

// A sparse input can omit a required scalar (the Go zero), while a pointer
// flag such as capabilities.close must retain even an explicit false.
struct Selection<'a> {
    source: &'a Fields,
    out: Fields,
}

type Check<T> = Result<T, &'static str>;

impl<'a> Selection<'a> {
    fn new(source: &'a Fields) -> Self {
        Self {
            source,
            out: Fields::new(),
        }
    }

    fn get(&self, name: &str) -> Option<&'a Value> {
        self.source.get(name).filter(|v| !v.is_null())
    }

    fn arguments(&mut self, name: &str) -> Check<()> {
        if let Some(value) = self.get(name) {
            let mut fields = value.as_object().ok_or(INVALID)?.clone();
            for item in fields.values_mut() {
                if item.is_null() {
                    *item = "".into();
                } else if !item.is_string() {
                    return Err(INVALID);
                }
            }
            if !fields.is_empty() {
                self.out.insert(name.into(), Value::Object(fields));
            }
        }
        Ok(())
    }

    fn strings(&mut self, names: &[&str]) -> Check<()> {
        for &name in names {
            if let Some(value) = self.get(name)
                && !value.as_str().ok_or(INVALID)?.is_empty()
            {
                self.out.insert(name.into(), value.clone());
            }
        }
        Ok(())
    }

    fn flags(&mut self, names: &[&str], keep_false: bool) -> Check<()> {
        for &name in names {
            if let Some(value) = self.get(name)
                && (value.as_bool().ok_or(INVALID)? || keep_false)
            {
                self.out.insert(name.into(), value.clone());
            }
        }
        Ok(())
    }

    fn counts(&mut self, names: &[&str]) -> Check<()> {
        for &name in names {
            if let Some(value) = self.get(name)
                && value.as_i64().ok_or(INVALID)? != 0
            {
                self.out.insert(name.into(), value.clone());
            }
        }
        Ok(())
    }

    fn times(&mut self, names: &[&str], keep_zero: bool) -> Check<()> {
        for &name in names {
            if let Some(value) = self.get(name) {
                let (at, text) = go_timestamp(value.as_str().ok_or(INVALID)?).ok_or(INVALID)?;
                if keep_zero || at != ZERO {
                    self.out.insert(name.into(), text.into());
                }
            }
        }
        Ok(())
    }

    fn defaults(&mut self, names: &[&str], value: Value) {
        for &name in names {
            self.out.entry(name).or_insert_with(|| value.clone());
        }
    }

    fn object(&mut self, name: &str, select: impl FnOnce(&mut Selection) -> Check<()>) -> Check<()> {
        if let Some(raw) = self.get(name) {
            let mut child = Self::new(raw.as_object().ok_or(INVALID)?);
            select(&mut child)?;
            self.out.insert(name.into(), Value::Object(child.out));
        }
        Ok(())
    }

    fn list(&mut self, name: &str, keep_empty: bool, select: impl Fn(&mut Selection) -> Check<()>) -> Check<()> {
        if let Some(raw) = self.get(name) {
            let mut list = Vec::new();
            let empty = Fields::new();
            for item in raw.as_array().ok_or(INVALID)? {
                let fields = if item.is_null() {
                    &empty
                } else {
                    item.as_object().ok_or(INVALID)?
                };
                let mut child = Selection::new(fields);
                select(&mut child)?;
                list.push(Value::Object(child.out));
            }
            if keep_empty || !list.is_empty() {
                self.out.insert(name.into(), Value::Array(list));
            }
        }
        Ok(())
    }
}

pub(super) fn reason(raw: &Fields) -> Check<Value> {
    let mut r = Selection::new(raw);
    r.strings(&["kind", "question", "code"])?;
    r.defaults(&["kind"], "".into());
    r.flags(&["held", "waiting", "unseen", "resumes", "resumable"], false)?;
    r.counts(&["n"])?;
    r.times(&["resets_at"], false)?;
    r.arguments("args")?;
    Ok(Value::Object(r.out))
}

fn capabilities(c: &mut Selection) -> Check<()> {
    let required = ["read", "send", "interrupt", "approve", "terminal", "attach"];
    c.flags(&required, true)?;
    c.defaults(&required, false.into());
    c.flags(
        &[
            "close",
            "rename",
            "modes",
            "model",
            "queue_edit",
            "queue_send_now",
            "rewind",
            "rewind_code",
        ],
        true,
    )?;
    c.flags(
        &[
            "plugin_input",
            "a2a_wake_on_send",
            "supervision_policy",
            "fork",
            "answer_questions",
            "edit_in_place",
            "rewind_any_point",
            "independent_turn",
            "idle_compact_if_full",
            "model_queue",
            "reversible_close",
            "queue_expected",
            "queue_unverified",
        ],
        false,
    )?;
    c.strings(&["stop_cause", "restart_input_hash", "queue_revision"])?;
    if let Some(values) = c
        .get("permission_modes")
        .and_then(Value::as_array)
        .filter(|v| v.iter().all(|v| v.is_string() || v.is_null()))
    {
        let modes = ["default", "acceptEdits", "plan", "auto", "bypassPermissions"];
        let selected: Vec<_> = modes
            .into_iter()
            .filter(|mode| values.iter().any(|v| v == mode))
            .collect();
        if !selected.is_empty() {
            c.out.insert("permission_modes".into(), json!(selected));
        }
    }
    c.list("queue_withdraw", true, |q| {
        q.strings(&["client_msg_id", "text"])?;
        q.defaults(&["client_msg_id", "text"], "".into());
        Ok(())
    })?;
    for key in ["takeover", "claude_takeover"] {
        c.object(key, |t| {
            t.flags(&["running", "can_resume"], true)?;
            t.defaults(&["running", "can_resume"], false.into());
            t.strings(&["reason"])?;
            if key == "takeover" {
                t.flags(&["app_owned"], false)?;
            }
            Ok(())
        })?;
    }
    Ok(())
}

fn work(w: &mut Selection) -> Check<()> {
    w.strings(&[
        "phase",
        "on",
        "line",
        "wait",
        "then",
        "closeout_ask",
        "interaction_id",
        "by",
    ])?;
    w.defaults(&["phase"], "".into());
    w.flags(&["deferred", "just_finished"], false)?;
    w.counts(&[
        "running",
        "needs_you",
        "failed",
        "done_recent",
        "every_minutes",
        "attempts",
        "max",
    ])?;
    w.times(
        &["wake_at", "resets_at", "retired_at", "retired_turn_at", "turn_at", "at"],
        false,
    )?;
    w.object("agent", |a| {
        a.strings(&["machine_id", "session_id", "label"])?;
        a.defaults(&["machine_id", "session_id"], "".into());
        Ok(())
    })?;
    w.object("link", |l| {
        l.strings(&["url"])?;
        l.defaults(&["url"], "".into());
        l.times(&["expires_at"], false)
    })?;
    w.list("artifacts", false, |a| {
        a.strings(&["kind", "ref"])?;
        a.defaults(&["kind", "ref"], "".into());
        Ok(())
    })?;
    w.object("ci", |c| {
        c.strings(&["repo", "observed", "todo_proof", "message"])?;
        c.counts(&["number", "polls", "source_errors"])?;
        c.defaults(&["number"], 0.into());
        c.times(&["fallback_at", "observed_at"], false)?;
        c.defaults(&["fallback_at"], "0001-01-01T00:00:00Z".into());
        Ok(())
    })?;
    w.object("closeout", |c| {
        c.strings(&[
            "delivery", "unblock", "status", "waiting", "merged", "deployed", "verified", "next", "missing",
        ])?;
        c.defaults(&["status"], "".into());
        if let Some(value) = c.get("did") {
            let list: Vec<Option<String>> = serde_json::from_value(value.clone()).map_err(|_| INVALID)?;
            if !list.is_empty() {
                c.out.insert(
                    "did".into(),
                    json!(list.into_iter().map(Option::unwrap_or_default).collect::<Vec<_>>()),
                );
            }
        }
        c.object("checked", |v| {
            v.strings(&["merged", "deployed"])?;
            v.flags(&["local_deployment"], false)
        })
    })?;
    w.list("questions", false, |q| {
        q.strings(&["question", "header", "body", "body_format", "recommend"])?;
        q.defaults(&["question"], "".into());
        q.flags(&["multi_select"], true)?;
        q.defaults(&["multi_select"], false.into());
        q.list("options", true, |o| {
            o.strings(&["label", "description", "action", "preview"])?;
            o.defaults(&["label"], "".into());
            o.flags(&["grants_execute"], false)
        })?;
        q.defaults(&["options"], Value::Null);
        Ok(())
    })
}

impl TryFrom<Fields> for Extra {
    type Error = &'static str;

    fn try_from(raw: Fields) -> Check<Self> {
        if raw.is_empty() {
            return Ok(Self(raw));
        }
        let mut row = Selection::new(&raw);
        row.strings(&[
            "manager",
            "source_instance_id",
            "read_only_reason",
            "workspace_cwd",
            "repo_root",
            "worktree",
            "branch",
            "tab_id",
            "workspace_id",
            "agent_name",
            "agent_label",
            "agent_surface",
            "launcher",
            "model",
            "space",
            "space_kind",
            "space_id",
            "space_name",
            "parent_space_id",
            "slot_id",
            "slot_name",
            "asks",
            "turn_error_kind",
            "turn_error_code",
            "start_error",
            "start_error_code",
            "attention_reason",
            "failure_reason",
            "external_url",
        ])?;
        row.flags(
            &[
                "attached",
                "can_fork",
                "title_manual",
                "background_working",
                "starting",
                "awaiting_first_message",
                "asks_read",
                "turn_error_resumes",
            ],
            false,
        )?;
        row.counts(&["space_index", "slot_index", "rev"])?;
        for name in ["space_index", "slot_index"] {
            if let Some(value) = row.get(name) {
                i32::try_from(value.as_i64().ok_or(INVALID)?).map_err(|_| INVALID)?;
            }
        }
        if let Some(value) = row.get("space_role")
            && value.as_str().ok_or(INVALID)? == "home"
        {
            row.out.insert("space_role".into(), value.clone());
        }
        row.arguments("start_error_args")?;
        row.times(&["turn_error_resets_at", "activity_at"], true)?;
        for name in ["background_stalled_since", "foreground_stalled_since"] {
            if let Some(v) = row.get(name) {
                let (at, _) = go_timestamp(v.as_str().ok_or(INVALID)?).ok_or(INVALID)?;
                let secs = at.0 / SECOND;
                if (1..=i128::from(u32::MAX)).contains(&secs) {
                    row.out.insert(name.into(), json!(timestamp_text(secs * SECOND)));
                }
            }
        }
        row.object("children", |c| {
            c.counts(&[
                "total",
                "working",
                "needs_you",
                "workers",
                "sides",
                "sides_working",
                "sides_needs_you",
                "sides_unread",
            ])
        })?;
        if row
            .out
            .get("children")
            .is_some_and(|c| c["total"].as_i64().unwrap_or(0) <= 0)
        {
            row.out.remove("children");
        }
        row.object("capabilities", capabilities)?;
        row.object("work", work)?;
        row.object("todo", |t| {
            t.strings(&["id", "title"])?;
            t.defaults(&["id", "title"], "".into());
            t.flags(&["cancelled", "supervised"], false)
        })?;
        row.object("tool_loop", |t| {
            t.strings(&["tool"])?;
            t.defaults(&["tool"], "".into());
            t.counts(&["count"])?;
            t.defaults(&["count"], 0.into());
            t.times(&["since"], false)?;
            t.defaults(&["since"], "0001-01-01T00:00:00Z".into());
            Ok(())
        })?;
        row.object("goal", |g| {
            g.strings(&["objective", "status", "reason"])?;
            g.defaults(&["objective", "status"], "".into());
            g.counts(&["tokens_used", "token_budget", "seconds"])?;
            g.times(&["updated_at"], false)
        })?;
        row.object("plan", |p| {
            p.counts(&["done", "total"])?;
            p.defaults(&["done", "total"], 0.into());
            p.strings(&["current"])?;
            p.times(&["at"], false)?;
            p.defaults(&["at"], "0001-01-01T00:00:00Z".into());
            p.list("items", false, |i| {
                i.strings(&["text", "status"])?;
                i.defaults(&["text", "status"], "".into());
                Ok(())
            })
        })?;
        row.object("loop", |l| {
            l.strings(&["kind", "prompt", "reason", "cron"])?;
            l.defaults(&["kind"], "".into());
            l.counts(&["interval_seconds", "ticks"])?;
            l.times(&["next_at"], false)
        })?;
        row.list("ports", false, |p| {
            p.counts(&["port", "pid"])?;
            p.defaults(&["port"], 0.into());
            p.strings(&["addr", "process", "title"])
        })?;
        Ok(Self(row.out))
    }
}
