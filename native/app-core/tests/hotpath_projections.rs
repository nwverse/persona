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
        _ => panic!("unknown projection"),
    }
}

pub(super) fn measure<T: AsRef<[u8]>>(prefix: &str, call: impl Fn(readers::Project, &str) -> T) {
    readers::measure_suite(prefix, "hotpath_projections.py", project, call);
}
