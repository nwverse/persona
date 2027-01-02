//! Offline proof for a handoff whose to-do is missing from the supplied list. The caller
//! observes refreshes and elapsed time; a cached list alone never proves deletion.

use crate::ids_wire::TodoID;
use crate::projection_input::{replay_record, web_whitespace};
use serde::{Deserialize, Serialize};

pub const LEGACY_GRACE_MS: i64 = 2_000;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Evidence {
    todo_id: Option<TodoID>,
    placement_wait: Option<String>,
    loaded: bool,
    entry_write_seq: Option<u64>,
    synced_write_seq: Option<u64>,
    #[serde(default)]
    refresh_pending: bool,
    #[serde(default)]
    legacy_refetch_done: bool,
    #[serde(default)]
    legacy_elapsed_ms: i64,
}

#[derive(PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Missing {
    PlacementWait,
    Starting,
    Gone,
}

impl Evidence {
    fn state(&self) -> Missing {
        if self
            .placement_wait
            .as_ref()
            .is_some_and(|s| !s.trim_matches(web_whitespace).is_empty())
        {
            return Missing::PlacementWait;
        }
        if self.todo_id.as_ref().is_none_or(|id| id.as_str().is_empty()) || !self.loaded || self.refresh_pending {
            return Missing::Starting;
        }
        // A real, lagging watermark cannot time out into the legacy branch. A mixed fleet
        // with no list watermark needs both a new full read and the grace interval.
        let confirmed = match (self.entry_write_seq, self.synced_write_seq) {
            (Some(entry @ 1..), Some(list @ 1..)) => list >= entry,
            _ => self.legacy_refetch_done && self.legacy_elapsed_ms >= LEGACY_GRACE_MS,
        };
        if confirmed { Missing::Gone } else { Missing::Starting }
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "handoff_todo_sync: invalid input";
    let evidence: Evidence = replay_record(json).ok_or(INVALID)?;
    let state = evidence.state();
    Ok(serde_json::json!({"state": state, "gone": state == Missing::Gone}).to_string())
}
