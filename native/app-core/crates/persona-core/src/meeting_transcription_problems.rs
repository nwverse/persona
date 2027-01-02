//! Two open sets: a failed job always has a reason, but a newer hub's problem may have no display kind.

use serde::{Deserialize, Serialize};

use crate::projection_input::replay_record;

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Source {
    ExtensionCode(String),
    Problem(String),
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Refused,
    Busy,
    Unreachable,
    Failed,
}

#[derive(Serialize)]
struct Notice<'a> {
    problem: &'a str,
    kind: Option<Kind>,
}

const FORBIDDEN: &str = "upstream_forbidden";
const BUSY: &str = "upstream_busy";
const UNAVAILABLE: &str = "upstream_unavailable";
const FAILED: &str = "upstream_failed";

impl Source {
    fn problem(&self) -> &str {
        match self {
            Self::Problem(code) => code,
            Self::ExtensionCode(code) => match code.as_str() {
                FORBIDDEN => FORBIDDEN,
                BUSY => BUSY,
                UNAVAILABLE | "no_upstream" => UNAVAILABLE,
                _ => FAILED,
            },
        }
    }
}

/// Accept exactly one of `extension_code` and `problem`. Never copy an unfamiliar job error into a result.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "meeting_transcription_problems: invalid input";
    let source: Source = replay_record(json).ok_or(INVALID)?;
    let problem = source.problem();
    let kind = match problem {
        FORBIDDEN => Some(Kind::Refused),
        BUSY => Some(Kind::Busy),
        UNAVAILABLE => Some(Kind::Unreachable),
        FAILED => Some(Kind::Failed),
        _ => None,
    };
    serde_json::to_string(&Notice { problem, kind }).map_err(|_| INVALID)
}
