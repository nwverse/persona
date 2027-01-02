//! Offline conformance for the node's plan fold, not a source of live client counts.
//! Each call is paired with its own result. A missing result is not an empty plan.

mod codex;
mod tasks;

use std::collections::{BTreeMap, BTreeSet};

use crate::projection_input::{Record, replay_record, word};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

const INVALID: &str = "plan_snapshot: invalid input";
const SHOWN_ITEMS: usize = 100;
const ITEM_CHARS: usize = 400;
const CURRENT_CHARS: usize = 120;
// A long list followed by many tiny updates can amplify a bounded request. Stop between
// snapshots, below the host frame limit, rather than collecting a copy of every list.
const MAX_REPLY: usize = 8 * 1024 * 1024;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Stream<'a> {
    #[serde(borrow)]
    calls: Vec<Record<Call<'a>>>,
}

#[derive(Deserialize)]
#[serde(transparent)]
struct CallKey(String);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Call<'a> {
    tool_use_id: CallKey,
    #[serde(deserialize_with = "word")]
    tool: Tool,
    #[serde(borrow)]
    input: &'a RawValue,
    #[serde(borrow)]
    result: Option<&'a RawValue>,
    #[serde(default)]
    is_error: bool,
}

#[derive(Clone, Copy, Deserialize, PartialEq)]
enum Tool {
    TaskCreate,
    TaskUpdate,
    #[serde(rename = "TaskList")]
    List,
    TodoWrite,
    #[serde(rename = "update_plan", alias = "functions.update_plan")]
    UpdatePlan,
    #[serde(other)]
    Other,
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum StepState {
    #[default]
    Pending,
    InProgress,
    Completed,
}

impl StepState {
    fn parse(status: &str) -> Self {
        match status {
            "completed" => Self::Completed,
            "in_progress" => Self::InProgress,
            _ => Self::Pending,
        }
    }
}

#[derive(Clone, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct StepKey(String);

#[derive(Clone, PartialEq)]
struct Step {
    id: StepKey,
    subject: String,
    active: String,
    status: StepState,
}

impl Step {
    fn todo(index: usize, subject: String, active: String, status: StepState) -> Self {
        Self {
            id: StepKey(format!("todo:{index}")),
            subject,
            active,
            status,
        }
    }

    fn current(&self) -> Option<String> {
        if self.status != StepState::InProgress {
            return None;
        }
        let mut text = self.active.trim();
        if text.is_empty() {
            text = self.subject.trim();
        }
        let line = text.split(['\r', '\n']).next()?.trim();
        (!line.is_empty()).then(|| clip(line, CURRENT_CHARS))
    }
}

struct Edit {
    id: StepKey,
    subject: Option<String>,
    active: Option<String>,
    status: Option<String>,
}

enum Change {
    Edit(Edit),
    List(Vec<Edit>),
    Todos(Vec<Step>),
}

#[derive(Default)]
struct Checklist {
    // Position is insertion order, not the order of a later TaskList. Removing a row never
    // renumbers survivors; a deleted and then recreated task gets a new position.
    rows: BTreeMap<usize, Step>,
    tasks: BTreeMap<StepKey, usize>,
    next: usize,
    rollout: Option<codex::Rollout>,
}

impl Checklist {
    fn edit(&mut self, edit: Edit, from_list: bool) {
        if edit.status.as_deref() == Some("deleted") {
            if let Some(at) = self.tasks.remove(&edit.id) {
                self.rows.remove(&at);
            }
            return;
        }
        let at = *self.tasks.entry(edit.id.clone()).or_insert_with(|| {
            self.next += 1;
            self.next
        });
        let known = self.rows.contains_key(&at);
        let row = self.rows.entry(at).or_insert_with(|| Step {
            id: edit.id,
            subject: String::new(),
            active: String::new(),
            status: StepState::Pending,
        });
        // A list line may contain the owner and blockers, not just the subject.
        if let Some(subject) = edit.subject
            && !(from_list && known)
        {
            row.subject = subject;
        }
        if let Some(active) = edit.active
            && !active.is_empty()
        {
            row.active = active;
        }
        if let Some(status) = edit.status {
            row.status = StepState::parse(&status);
        }
    }

    fn apply(&mut self, call: &Call<'_>) -> Option<()> {
        let change = if call.tool == Tool::UpdatePlan {
            // ParseLine stays in rollout mode after its first response_item, including an
            // unanswered or invalid call. Later Claude records are not part of that plan.
            let rollout = self.rollout.get_or_insert_default();
            Change::Todos(rollout.revision(call)?)
        } else {
            if self.rollout.is_some() || call.tool_use_id.0.is_empty() || call.is_error || call.tool == Tool::Other {
                return None;
            }
            tasks::change(call.tool, call.input, call.result?)?
        };
        // Validate the entire change before dropping anything. A bad last entry leaves the
        // old list intact, whereas a successful empty replacement really does clear it.
        match change {
            Change::Edit(edit) => self.edit(edit, false),
            Change::List(edits) => {
                let keep: BTreeSet<_> = edits.iter().map(|e| &e.id).collect();
                self.tasks.retain(|id, at| {
                    if keep.contains(id) {
                        return true;
                    }
                    self.rows.remove(at);
                    false
                });
                for edit in edits {
                    self.edit(edit, true);
                }
            }
            Change::Todos(todos) => {
                self.rows.retain(|_, row| self.tasks.contains_key(&row.id));
                for todo in todos {
                    self.next += 1;
                    self.rows.insert(self.next, todo);
                }
            }
        }
        Some(())
    }

    fn snapshot(&self) -> Revision<'_> {
        Revision {
            items: self
                .rows
                .values()
                .take(SHOWN_ITEMS)
                .map(|row| Shown {
                    id: &row.id,
                    subject: clip(&row.subject, ITEM_CHARS),
                    active_form: clip(&row.active, ITEM_CHARS),
                    status: row.status,
                })
                .collect(),
            done: self
                .rows
                .values()
                .filter(|row| row.status == StepState::Completed)
                .count(),
            total: self.rows.len(),
            current: self.rows.values().find_map(Step::current),
        }
    }
}

fn clip(text: &str, limit: usize) -> String {
    let text = text.trim();
    let mut chars = text.char_indices().skip(limit - 1);
    match (chars.next(), chars.next()) {
        (Some((end, _)), Some(_)) => format!("{}…", &text[..end]),
        _ => text.to_owned(),
    }
}

#[derive(Serialize)]
struct Revision<'a> {
    items: Vec<Shown<'a>>,
    done: usize,
    total: usize,
    #[serde(skip_serializing_if = "Option::is_none")]
    current: Option<String>,
}

#[derive(Serialize)]
struct Shown<'a> {
    id: &'a StepKey,
    subject: String,
    status: StepState,
    #[serde(skip_serializing_if = "String::is_empty")]
    active_form: String,
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let stream: Stream<'_> = replay_record(json).ok_or(INVALID)?;
    let mut plan = Checklist::default();
    let mut out = br#"{"plan_snapshots":["#.to_vec();
    for (index, call) in stream.calls.iter().enumerate() {
        if index > 0 {
            out.push(b',');
        }
        let revision = plan.apply(call).map(|()| plan.snapshot());
        serde_json::to_writer(&mut out, &revision).map_err(|_| INVALID)?;
        if out.len() + 2 > MAX_REPLY {
            return Err("plan_snapshot: reply too large");
        }
    }
    out.extend_from_slice(b"]}");
    String::from_utf8(out).map_err(|_| INVALID)
}
