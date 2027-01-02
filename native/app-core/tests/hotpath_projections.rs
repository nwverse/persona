//! Direct JSON entry points, including binary frame decoding and encoding inside the readers.

#![forbid(unsafe_code)]

use super::{domain, readers};
use domain::screen_tiers;

fn project(name: &str) -> readers::Project {
    match name {
        "approval_policy" => domain::approval_policy::project_json,
        "screen_link" => domain::screen_link::project_json,
        "screen_video" => domain::screen_video::project_json,
        "todo_writes" => domain::todo_writes::project_json,
        "comments" => domain::comments::project_json,
        "map_tiles" => domain::map_tiles::project_json,
        "screen_tier_ladder" => screen_tiers::ladder::project_json,
        "screen_tier_signals" => screen_tiers::signals::project_json,
        "screen_tier_policy" => screen_tiers::policy::project_json,
        "meeting_echo" => domain::meeting_echo::project_json,
        "meeting_transcription_problems" => domain::meeting_transcription_problems::project_json,
        "capability_matrix" => domain::capability_matrix::project_json,
        "speakers_align" => domain::speakers_align::project_json,
        "agent_highlights" => domain::agent_highlights::project_json,
        "todo_push" => domain::todo_push::project_json,
        "people_lookup_bounds" => domain::people_lookup_bounds::project_json,
        "main_chat_background" => domain::main_chat_background::project_json,
        "onboard_presets" => domain::onboard_presets::project_json,
        "preview_handoff" => domain::preview_handoff::project_json,
        "plan_continuation" => domain::plan_continuation::project_json,
        "persona_cards" => domain::persona_cards::project_json,
        _ => panic!("unknown projection"),
    }
}

pub(super) fn measure<T: AsRef<[u8]>>(prefix: &str, call: impl Fn(readers::Project, &str) -> T) {
    readers::measure_suite(prefix, "hotpath_projections.py", 21, project, call);
}
