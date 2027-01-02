//! A paired update_plan receipt confirms a checklist only with the exact acknowledgement.
//! Unlike a TodoWrite, a single unknown status invalidates the entire revision.

use super::{Call, Step, StepState};
use crate::input_clip::go_string;
use crate::projection_input::receipt;
use serde_json::value::RawValue;

// encoding/json matches Go struct fields in wire order, ignoring case. Null leaves a
// string untouched; a type error anywhere in a known field rejects the record.
fn fields(raw: &RawValue, mut visit: impl FnMut(&str, &RawValue) -> Option<()>) -> Option<()> {
    receipt::fields(raw.get(), |key, token| {
        let mut key = go_string(key)?;
        if !key.is_ascii() {
            key = key.replace('ſ', "s");
        }
        key.make_ascii_lowercase();
        visit(&key, token)
    })
    .then_some(())
}

fn string(token: &RawValue, to: &mut String) -> Option<()> {
    if token.get() != "null" {
        *to = go_string(token)?;
    }
    Some(())
}

fn accepted(result: &RawValue) -> bool {
    if let Some(text) = go_string(result) {
        return text.trim() == "Plan updated";
    }
    let mut content = String::new();
    let mut success: Option<bool> = None;
    let valid = fields(result, |key, token| {
        match key {
            "content" => string(token, &mut content)?,
            "success" => success = serde_json::from_str(token.get()).ok()?,
            _ => (),
        }
        Some(())
    });
    valid.is_some() && success != Some(false) && content.trim() == "Plan updated"
}

#[derive(Default)]
pub(super) struct Rollout {
    last: Option<Vec<Step>>,
}

impl Rollout {
    pub(super) fn revision(&mut self, call: &Call<'_>) -> Option<Vec<Step>> {
        if call.tool_use_id.0.is_empty() || call.is_error || !accepted(call.result?) {
            return None;
        }
        let steps = checklist(call.input)?;
        if self.last.as_ref() == Some(&steps) {
            return None;
        }
        self.last = Some(steps.clone());
        Some(steps)
    }
}

fn checklist(input: &RawValue) -> Option<Vec<Step>> {
    let mut rows: Vec<(String, String)> = Vec::new();
    let mut len = None;
    fields(input, |key, token| {
        if key != "plan" {
            return Some(());
        }
        // Repeated plan fields (including case aliases) decode into the same Go slice.
        // Existing slots keep omitted members. Only the final slice is validated as a plan.
        let array: Option<Vec<&RawValue>> = serde_json::from_str(token.get()).ok()?;
        len = array.as_ref().map(Vec::len);
        let array = array.unwrap_or_default();
        if array.is_empty() {
            rows.clear();
        } else if array.len() > rows.len() {
            rows.resize_with(array.len(), Default::default);
        }
        for ((subject, status), raw) in rows.iter_mut().zip(array) {
            if raw.get() != "null" {
                fields(raw, |key, token| match key {
                    "step" => string(token, subject),
                    "status" => string(token, status),
                    _ => Some(()),
                })?;
            }
        }
        Some(())
    })?;
    rows.into_iter()
        .take(len?)
        .enumerate()
        .map(|(i, (subject, status))| {
            if subject.trim().is_empty() {
                return None;
            }
            let status = match status.as_str() {
                "pending" => StepState::Pending,
                "inProgress" | "in_progress" => StepState::InProgress,
                "completed" => StepState::Completed,
                _ => return None,
            };
            Some(Step::todo(i, subject, String::new(), status))
        })
        .collect()
}
