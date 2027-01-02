//! Persona's client logic without IO, clocks or FFI (docs/plans/plan-rust-core.md). Everything comes in as an event and
//! goes out as state and requests, so the shared fixtures (`spec/fixtures/`) replay against it directly.

#![forbid(unsafe_code)]

mod apple_text;
mod compat;
mod fold_input;
#[cfg(feature = "frame-replay")]
mod frame_replay;
mod go_unicode;
mod hub_url;
mod markdown_syntax;
#[cfg_attr(
    any(
        feature = "chat-search",
        feature = "chat-replay",
        feature = "lookup-background-presets",
        feature = "halfclose-handoff-plan"
    ),
    macro_use
)]
mod projection_input;
#[cfg(any(feature = "agent-bots", feature = "chat-search", feature = "session-search"))]
mod search_card;
mod todo;
#[cfg(any(feature = "agent-bots", feature = "session-search"))]
mod visible_text;

#[cfg(feature = "agent-bots")]
pub mod agent_bots;
#[cfg(feature = "snapshot-replay")]
pub mod agent_highlights;
pub mod agent_names;
// Generated from schema/wire/agent-view.schema.json by scripts/gen/extension_schema.py; kept byte for byte.
#[rustfmt::skip]
pub mod agent_view_wire;
pub mod answer;
pub mod approval_policy;
pub mod attention;
pub mod attention_decay;
pub mod background_fold;
#[cfg(feature = "chat-replay")]
pub mod bot_sessions;
pub mod cache_format;
pub mod cache_window;
#[cfg(feature = "status-replay")]
pub mod capability_matrix;
pub mod card_actions;
#[rustfmt::skip]
pub mod card_actions_wire;
#[cfg(feature = "chat-replay")]
pub mod chat_export;
#[cfg(feature = "chat-search")]
pub mod chat_search;
pub mod comments;
pub mod continuity;
pub mod counts_views;
pub mod deep_links;
pub mod due_groups;
pub mod entries;
pub mod file_kinds;
pub mod file_types;
pub mod fold_changes;
pub mod fold_sources;
pub mod forward;
pub mod graph_layout;
#[cfg(feature = "halfclose-handoff-plan")]
pub mod handoff_todo_sync;
#[rustfmt::skip]
pub mod ids_wire;
pub mod inbox;
pub mod inbox_sources;
pub mod injected;
pub mod input_clip;
pub mod item;
#[cfg(feature = "link-routing")]
pub mod link_routing;
pub mod look_colors;
#[cfg(feature = "lookup-background-presets")]
pub mod main_chat_background;
pub mod map_tiles;
#[cfg(feature = "markdown")]
pub mod markdown;
#[cfg(feature = "meeting-echo")]
pub mod meeting_echo;
#[cfg(feature = "status-replay")]
pub mod meeting_transcription_problems;
#[cfg(feature = "meeting-replay")]
mod minutes;
#[cfg(feature = "meeting-replay")]
pub mod minutes_debates;
#[cfg(feature = "meeting-replay")]
pub mod minutes_overview;
pub mod minutes_wait;
pub mod model_names;
pub mod navigation;
pub mod needs_you;
#[cfg(feature = "lookup-background-presets")]
pub mod onboard_presets;
#[cfg(feature = "chat-replay")]
pub mod passed_up_cards;
#[cfg(feature = "lookup-background-presets")]
pub mod people_lookup_bounds;
pub mod permission_title;
#[cfg(feature = "handoff-replay")]
pub mod persona_cards;
#[cfg(feature = "handoff-replay")]
pub mod plan_continuation;
#[cfg(feature = "halfclose-handoff-plan")]
pub mod plan_snapshot;
#[cfg(feature = "halfclose-handoff-plan")]
pub mod port_halfclose;
pub mod pref_scope;
#[cfg(feature = "handoff-replay")]
pub mod preview_handoff;
pub mod prompt_cache;
pub mod provider_import_link;
pub mod recents;
pub mod reply_language;
pub mod rewind_edit;
pub mod screen_input;
#[cfg(feature = "frame-replay")]
pub mod screen_link;
#[cfg(feature = "screen-tiers")]
pub mod screen_tiers;
#[cfg(feature = "frame-replay")]
pub mod screen_video;
pub mod session_info;
#[cfg(feature = "session-search")]
pub mod session_search;
pub mod side_fold;
pub mod sidebar_chats;
pub mod sort;
#[cfg(feature = "snapshot-replay")]
pub mod speakers_align;
#[cfg(feature = "meeting-replay")]
pub mod speakers_names;
pub mod star_prompt;
pub mod state;
pub mod stream_chunks;
pub mod stream_repair;
pub mod sync;
pub mod task_index;
pub mod time_rule;
pub mod todo_counts;
#[cfg(feature = "snapshot-replay")]
pub mod todo_push;
pub mod todo_writes;
pub mod token_count;
#[cfg(feature = "tool-names")]
pub mod tool_names;
pub mod transport;
pub mod triage;
pub mod turns;
pub mod usage_windows;
pub mod viewed_images;
pub mod wire_envelope;

pub use item::Item;
pub use projection_input::REPLAY_LIMIT;
