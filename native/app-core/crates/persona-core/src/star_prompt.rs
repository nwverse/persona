//! One device-local prompt step. The caller supplies the clock and persisted state;
//! the core never opens a link, stores preferences or decides where a prompt goes.

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};

use crate::projection_input::{Record, optional_word};

const WAIT_MS: i64 = 3 * 86_400_000;
const MAX_REQUEST_BYTES: usize = 4096;
const INVALID: &str = "star_prompt: invalid input";

#[derive(Clone, Copy, Debug, Eq, PartialEq, Deserialize, Serialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct StarPromptState {
    pub launches: i32,
    pub threshold: i32,
    // Required even when null: losing the field must not silently end a cooldown.
    #[serde(deserialize_with = "Option::deserialize")]
    pub snoozed_until: Option<i64>,
    pub done: bool,
    pub pill_hidden: bool,
    pub welcomed: bool,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum StarPromptEvent {
    Launch,
    Later,
    Star,
    #[serde(rename = "hidePill")]
    HidePill,
    Onboarded,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input {
    now: i64,
    state: Record<StarPromptState>,
    // Explicit null is a query; a missing or malformed event is not.
    #[serde(deserialize_with = "optional_word")]
    event: Option<StarPromptEvent>,
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Step {
    pub state: StarPromptState,
    pub pill: bool,
    pub card: bool,
    pub toast: bool,
}

impl StarPromptState {
    pub fn step(mut self, event: Option<StarPromptEvent>, now: i64) -> Result<Step, &'static str> {
        if self.launches < 0 || self.threshold < 0 || now < 0 || self.snoozed_until.is_some_and(|ms| ms < 0) {
            return Err(INVALID);
        }
        let mut toast = false;
        match event {
            None => (),
            Some(StarPromptEvent::Launch) => self.launches = self.launches.checked_add(1).ok_or(INVALID)?,
            Some(StarPromptEvent::Later) => {
                // Double at least once, even below threshold. Stop at Kotlin's Int.MAX_VALUE
                // when a strictly larger threshold is no longer representable.
                self.threshold = self.threshold.max(1).saturating_mul(2);
                while self.threshold <= self.launches && self.threshold < i32::MAX {
                    self.threshold = self.threshold.saturating_mul(2);
                }
                self.snoozed_until = Some(now.checked_add(WAIT_MS).ok_or(INVALID)?);
            }
            Some(StarPromptEvent::Star) => self.done = true,
            Some(StarPromptEvent::HidePill) => self.pill_hidden = true,
            Some(StarPromptEvent::Onboarded) => {
                toast = !self.done && !self.welcomed;
                self.welcomed = true;
            }
        }
        Ok(Step {
            state: self,
            pill: !self.done && !self.pill_hidden,
            card: !self.done && self.launches >= self.threshold && self.snoozed_until.is_none_or(|until| now >= until),
            toast,
        })
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > MAX_REQUEST_BYTES {
        return Err(INVALID);
    }
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let step = input.state.step(input.event, input.now)?;
    // Even a fresh step is larger than serde_json's initial 128-byte buffer.
    // Leave room for two i32s, an i64 and all six flags without a reallocation.
    let mut bytes = Vec::with_capacity(180);
    serde_json::to_writer(&mut bytes, &step).map_err(|_| "star_prompt: invalid result")?;
    String::from_utf8(bytes).map_err(|_| "star_prompt: invalid result")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hide_pill_accepts_only_the_camel_case_event() {
        let decode = |raw| serde_json::from_str::<StarPromptEvent>(raw);
        assert_eq!(decode(r#""hidePill""#).unwrap(), StarPromptEvent::HidePill);
        assert!(decode(r#""hide_pill""#).is_err());
    }
}
