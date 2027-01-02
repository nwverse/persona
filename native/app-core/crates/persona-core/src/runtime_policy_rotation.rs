//! Read the node's two-part supervision layer. Rotation means a new native
//! session and a resend of the full context, not an instruction to do either.

use crate::projection_input::{Record, replay_record};
use serde::{Deserialize, Serialize};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Layer {
    policy: String,
    style: String,
}

impl Layer {
    // JoinInstructionRemainderAndPolicy pads the separator, never trims either side.
    fn text(&self) -> String {
        let separator = if self.policy.is_empty() || self.style.is_empty() || self.policy.ends_with("\n\n") {
            ""
        } else if self.policy.ends_with('\n') {
            "\n"
        } else {
            "\n\n"
        };
        [self.policy.as_str(), separator, &self.style].concat()
    }
}

#[derive(Deserialize)]
struct Capabilities {
    #[serde(default)]
    supervision_policy_rotates: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PolicyChange {
    running: Record<Layer>,
    sending: Record<Layer>,
    caps: Record<Capabilities>,
    assistant: bool,
    // An explicit empty layer clears a policy; omission on this input does not.
    carries_policy: bool,
}

#[derive(Serialize)]
struct Rotation {
    running_text: String,
    sending_text: String,
    rotates: bool,
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    const INVALID: &str = "runtime_policy_rotation: invalid input";
    let change: PolicyChange = replay_record(input).ok_or(INVALID)?;
    let running_text = change.running.text();
    let sending_text = change.sending.text();
    let rotates = change.assistant
        && change.caps.supervision_policy_rotates
        && change.carries_policy
        && sending_text != running_text;
    serde_json::to_string(&Rotation {
        running_text,
        sending_text,
        rotates,
    })
    .map_err(|_| INVALID)
}
