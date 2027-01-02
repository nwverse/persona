//! The transcript's taskSnapshot reads maps of raw tokens, not Go structs. Names here
//! are case sensitive and the last occurrence wins, including explicit nulls.

use super::{Change, Edit, Step, StepKey, StepState, Tool};
use crate::input_clip::{self, Encoding, go_string};
use crate::projection_input::receipt;
use serde_json::value::RawValue;
use std::collections::BTreeMap;

type Fields<'a> = BTreeMap<String, &'a RawValue>;

// An unpaired escape in an unrelated key decodes to a replacement character in Go. It
// must not make a receipt lose its success:false or error field and fall back to the input.
fn object(raw: &str) -> Option<Fields<'_>> {
    let mut fields = Fields::new();
    receipt::fields(raw, |key, value| {
        fields.insert(go_string(key)?, value);
        Some(())
    })
    .then_some(fields)
}

fn entries(raw: &str) -> Option<Vec<Fields<'_>>> {
    let rows: Vec<&RawValue> = serde_json::from_str(raw).ok()?;
    rows.into_iter().map(|row| object(row.get())).collect()
}

// Preserve number spellings (notably large IDs). A nested JSON value is never a scalar,
// including objects named after serde_json's private RawValue marker.
fn text(fields: &Fields<'_>, name: &str) -> Option<String> {
    let raw = fields.get(name)?;
    let token = raw.get();
    match token.as_bytes().first()? {
        b'"' => go_string(raw),
        b't' | b'f' => Some(token.to_owned()),
        b'0'..=b'9' | b'-' if token.parse::<f64>().is_ok_and(f64::is_finite) => Some(token.to_owned()),
        _ => None,
    }
}

pub(super) fn change(tool: Tool, input: &RawValue, result: &RawValue) -> Option<Change> {
    let result = go_string(result)?;
    let answer = result.trim();
    if tool == Tool::TaskUpdate && answer.starts_with("Task #") && answer.ends_with(" not found") {
        return None;
    }
    let output = receipt::body(&result).trim();
    let fields = object(output).unwrap_or_default();
    if fields.get("success").is_some_and(|v| v.get() == "false")
        || fields.get("error").is_some_and(|v| v.get() != "null")
    {
        return None;
    }
    if tool == Tool::List {
        return list(fields.get("tasks").map_or(output, |v| v.get()), output).map(Change::List);
    }
    // ParseLine bounds the original call's arguments before trackPlan sees them.
    let raw = input_clip::clip(input.get(), Encoding::Go).ok()?;
    let input = object(&raw).unwrap_or_default();
    match tool {
        Tool::TodoWrite => {
            let raw = fields.get("todos").or_else(|| input.get("todos"))?;
            let rows = entries(raw.get())?;
            let todos = rows
                .iter()
                .enumerate()
                .map(|(i, row)| {
                    let subject = text(row, "content").filter(|s| !s.trim().is_empty())?;
                    let active = text(row, "activeForm").unwrap_or_default();
                    let status = StepState::parse(&text(row, "status").unwrap_or_default());
                    Some(Step::todo(i, subject, active, status))
                })
                .collect::<Option<_>>()?;
            Some(Change::Todos(todos))
        }
        Tool::TaskCreate | Tool::TaskUpdate => {
            let task = fields.get("task").and_then(|v| object(v.get()));
            let task = task.as_ref().unwrap_or(&fields);
            let id = text(task, "id").or_else(|| text(task, "taskId")).or_else(|| {
                if tool == Tool::TaskUpdate {
                    text(&input, "taskId")
                } else {
                    let created = pattern!(r"Task #([A-Za-z0-9_-]+) created successfully");
                    Some(created.captures(output)?[1].to_owned())
                }
            })?;
            // A present output key overrides the input even when it carries no scalar.
            let merged = |key| text(if task.contains_key(key) { task } else { &input }, key);
            Some(Change::Edit(Edit {
                id: StepKey(format!("task:{id}")),
                subject: merged("subject"),
                active: text(&input, "activeForm"),
                status: merged("status"),
            }))
        }
        _ => None,
    }
}

fn list(raw: &str, output: &str) -> Option<Vec<Edit>> {
    if let Some(rows) = entries(raw) {
        return rows
            .iter()
            .map(|row| {
                Some(Edit {
                    id: StepKey(format!("task:{}", text(row, "id")?)),
                    subject: Some(text(row, "subject")?),
                    active: None,
                    status: text(row, "status"),
                })
            })
            .collect();
    }
    if matches!(output, "No tasks found" | "No tasks found.") {
        return Some(Vec::new());
    }
    let listed = pattern!(r"^#([A-Za-z0-9_-]+) \[(pending|in_progress|completed)\] (.+)$");
    let mut rows = Vec::new();
    for line in output.split('\n').map(str::trim).filter(|line| !line.is_empty()) {
        let captures = listed.captures(line)?;
        rows.push(Edit {
            id: StepKey(format!("task:{}", &captures[1])),
            subject: Some(captures[3].to_owned()),
            status: Some(captures[2].to_owned()),
            active: None,
        });
    }
    (!rows.is_empty()).then_some(rows)
}
