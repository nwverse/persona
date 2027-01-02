//! HarmonyOS's NAPI binding: the same bincode actions, effects and patches as the C/JNI bindings.
//! The portable registry owns each runtime. Only the `ohos` feature links NAPI, supplied by the device runtime.
//! Dispatch/drain borrow a runtime for the whole call, so close cannot free it mid-call.

pub mod registry;

#[cfg(feature = "ohos")]
mod binding {
    use napi_derive_ohos::napi;
    use napi_ohos::bindgen_prelude::{FnArgs, Result, Status, Uint8Array, Uint8ArraySlice};
    use napi_ohos::threadsafe_function::ThreadsafeFunction;
    use serde::Serialize;
    use serde::de::DeserializeOwned;

    use crate::registry::{self, CoreHost};

    #[napi(catch_unwind)]
    pub fn core_create(
        config: Uint8ArraySlice<'_>,
        changed: ThreadsafeFunction<i64, (), i64, Status, false>,
        effects: ThreadsafeFunction<Uint8Array, (), Uint8Array, Status, false>,
    ) -> Result<i64> {
        registry::create(config.as_ref(), CoreHost::new(changed, effects))
    }

    #[napi(catch_unwind)]
    #[allow(clippy::type_complexity)] // Type aliases are not expanded by napi-derive's TypeScript generator.
    pub fn core_create_with_chat(
        config: Uint8ArraySlice<'_>,
        changed: ThreadsafeFunction<i64, (), i64, Status, false>,
        changed_chat: ThreadsafeFunction<FnArgs<(String, i64)>, (), FnArgs<(String, i64)>, Status, false>,
        effects: ThreadsafeFunction<Uint8Array, (), Uint8Array, Status, false>,
    ) -> Result<i64> {
        registry::create(
            config.as_ref(),
            CoreHost::with_changed_chat(changed, changed_chat, effects),
        )
    }

    #[napi(catch_unwind)]
    pub fn core_dispatch(handle: i64, action: Uint8ArraySlice<'_>) -> Result<bool> {
        registry::dispatch(handle, action.as_ref())
    }

    // Synchronous request/reply: call from a serial background executor, not the UI thread.
    #[napi(catch_unwind)]
    pub fn core_sync(handle: i64, command: Uint8ArraySlice<'_>) -> Result<Uint8Array> {
        registry::sync(handle, command.as_ref()).map(Into::into)
    }

    #[napi(catch_unwind)]
    pub fn core_drain(handle: i64, chat: String) -> Result<Uint8Array> {
        registry::drain(handle, &chat).map(Into::into)
    }

    #[napi(catch_unwind)]
    pub fn core_drain_launch(handle: i64, scope: String) -> Result<Uint8Array> {
        registry::drain_launch(handle, &scope).map(Into::into)
    }

    #[napi(catch_unwind)]
    pub fn core_flush(handle: i64, timeout_millis: u32) -> Result<bool> {
        registry::flush(handle, timeout_millis)
    }

    #[napi(catch_unwind)]
    pub fn core_close(handle: i64) -> Result<()> {
        registry::close(handle)
    }

    #[napi(catch_unwind)]
    pub fn core_config() -> Uint8Array {
        registry::config().into()
    }

    fn from_json<T: DeserializeOwned>(input: &str) -> Result<T> {
        serde_json::from_str(input).map_err(|e| napi_ohos::Error::from_reason(e.to_string()))
    }

    fn to_json<T: Serialize>(value: &T) -> Result<String> {
        serde_json::to_string(value).map_err(|e| napi_ohos::Error::from_reason(e.to_string()))
    }

    #[napi(catch_unwind)]
    pub fn core_project_sort(input: String) -> Result<String> {
        to_json(&persona_core::sort::project(&from_json(&input)?))
    }

    // The old-hub AgentView fallback for one manager's snapshot (`persona_core::state::legacy_views`): the input is
    // `spec/fixtures/agent-view`'s `{sessions, interactions, mutes, quiet}`, the result `{views: [{id, view}]}`.
    #[napi(catch_unwind)]
    pub fn core_project_agent_views(input: String) -> Result<String> {
        let fleet: persona_core::state::LegacyFleet = from_json(&input)?;
        to_json(&serde_json::json!({"views": persona_core::state::legacy_views(&fleet)}))
    }

    #[napi(catch_unwind)]
    pub fn core_project_needs_you(input: String) -> Result<String> {
        let projection =
            persona_core::needs_you::project(&from_json(&input)?).map_err(napi_ohos::Error::from_reason)?;
        to_json(&projection)
    }

    #[napi(catch_unwind)]
    pub fn core_project_entries(input: String) -> Result<String> {
        let projection = persona_core::entries::project(&from_json(&input)?).map_err(napi_ohos::Error::from_reason)?;
        to_json(&projection)
    }

    #[napi(catch_unwind)]
    pub fn core_project_triage(input: String) -> Result<String> {
        let snapshot =
            serde_json::from_str(&input).map_err(|_| napi_ohos::Error::from_reason("triage: invalid input"))?;
        let projection = persona_core::triage::project(&snapshot).map_err(napi_ohos::Error::from_reason)?;
        to_json(&projection)
    }

    #[napi(catch_unwind)]
    pub fn core_project_sidebar_chats(input: String) -> Result<String> {
        let snapshot = serde_json::from_str(&input)
            .map_err(|_| napi_ohos::Error::from_reason("sidebar_chats: invalid snapshot"))?;
        let sections = persona_core::sidebar_chats::project(&snapshot).map_err(napi_ohos::Error::from_reason)?;
        to_json(&sections)
    }

    #[napi(catch_unwind)]
    pub fn core_project_fold_changes(input: String) -> Result<String> {
        let run =
            serde_json::from_str(&input).map_err(|_| napi_ohos::Error::from_reason("fold_changes: invalid run"))?;
        to_json(&persona_core::fold_changes::project(&run))
    }

    #[napi(catch_unwind)]
    pub fn core_project_fold_sources(input: String) -> Result<String> {
        let run =
            serde_json::from_str(&input).map_err(|_| napi_ohos::Error::from_reason("fold_sources: invalid run"))?;
        to_json(&persona_core::fold_sources::project(&run))
    }

    #[napi(catch_unwind)]
    pub fn core_project_background_fold(input: String) -> Result<String> {
        persona_core::background_fold::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_session_search(input: String) -> Result<String> {
        let snapshot = serde_json::from_str(&input)
            .map_err(|_| napi_ohos::Error::from_reason("session_search: invalid snapshot"))?;
        let hits = persona_core::session_search::project(&snapshot).map_err(napi_ohos::Error::from_reason)?;
        to_json(&hits)
    }

    #[napi(catch_unwind)]
    pub fn core_project_chat_search(input: String) -> Result<String> {
        let item =
            serde_json::from_str(&input).map_err(|_| napi_ohos::Error::from_reason("chat_search: invalid item"))?;
        let projection = persona_core::chat_search::project(&item).map_err(napi_ohos::Error::from_reason)?;
        to_json(&projection)
    }

    #[napi(catch_unwind)]
    pub fn core_project_inbox(input: String) -> Result<String> {
        persona_core::inbox::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_deep_links(input: String) -> Result<String> {
        persona_core::deep_links::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_side_fold(input: String) -> Result<String> {
        persona_core::side_fold::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_card_actions(input: String) -> Result<String> {
        persona_core::card_actions::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_link_routing(input: String) -> Result<String> {
        persona_core::link_routing::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_permission_title(input: String) -> Result<String> {
        persona_core::permission_title::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_injected(input: String) -> Result<String> {
        persona_core::injected::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_star_prompt(input: String) -> Result<String> {
        persona_core::star_prompt::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_model_names(input: String) -> Result<String> {
        persona_core::model_names::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_file_kinds(input: String) -> Result<String> {
        persona_core::file_kinds::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_counts_views(input: String) -> Result<String> {
        persona_core::counts_views::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_token_count(input: String) -> Result<String> {
        persona_core::token_count::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_tool_names(input: String) -> Result<String> {
        persona_core::tool_names::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_reply_language(input: String) -> Result<String> {
        persona_core::reply_language::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_look_colors(rgba: Uint8ArraySlice<'_>) -> Result<String> {
        persona_core::look_colors::project_json(rgba.as_ref()).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_navigation(input: String) -> Result<String> {
        persona_core::navigation::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_usage_windows(input: String) -> Result<String> {
        persona_core::usage_windows::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_agent_names(input: String) -> Result<String> {
        persona_core::agent_names::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_forward(input: String) -> Result<String> {
        persona_core::forward::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_time_rule(input: String) -> Result<String> {
        persona_core::time_rule::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_input_clip(input: String) -> Result<String> {
        persona_core::input_clip::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_rewind_edit(input: String) -> Result<String> {
        persona_core::rewind_edit::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_graph_layout(input: String) -> Result<String> {
        persona_core::graph_layout::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_minutes_wait(input: String) -> Result<String> {
        persona_core::minutes_wait::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_prompt_cache(input: String) -> Result<String> {
        persona_core::prompt_cache::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_session_info(input: String) -> Result<String> {
        persona_core::session_info::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_provider_import_link(input: String) -> Result<String> {
        persona_core::provider_import_link::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_inbox_sources(input: String) -> Result<String> {
        persona_core::inbox_sources::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_bot_sessions(input: String) -> Result<String> {
        persona_core::bot_sessions::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_passed_up_cards(input: String) -> Result<String> {
        persona_core::passed_up_cards::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_chat_export(input: String) -> Result<String> {
        persona_core::chat_export::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_due_groups(input: String) -> Result<String> {
        persona_core::due_groups::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_attention_decay(input: String) -> Result<String> {
        persona_core::attention_decay::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_screen_input(input: String) -> Result<String> {
        persona_core::screen_input::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_approval_policy(input: String) -> Result<String> {
        persona_core::approval_policy::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_screen_link(input: String) -> Result<String> {
        persona_core::screen_link::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_screen_video(input: String) -> Result<String> {
        persona_core::screen_video::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_screen_tier_ladder(input: String) -> Result<String> {
        persona_core::screen_tiers::ladder::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_screen_tier_signals(input: String) -> Result<String> {
        persona_core::screen_tiers::signals::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_screen_tier_policy(input: String) -> Result<String> {
        persona_core::screen_tiers::policy::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_todo_writes(input: String) -> Result<String> {
        persona_core::todo_writes::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_comments(input: String) -> Result<String> {
        persona_core::comments::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_map_tiles(input: String) -> Result<String> {
        persona_core::map_tiles::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_meeting_echo(input: String) -> Result<String> {
        persona_core::meeting_echo::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_meeting_transcription_problems(input: String) -> Result<String> {
        persona_core::meeting_transcription_problems::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_capability_matrix(input: String) -> Result<String> {
        persona_core::capability_matrix::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_speakers_align(input: String) -> Result<String> {
        persona_core::speakers_align::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_agent_highlights(input: String) -> Result<String> {
        persona_core::agent_highlights::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_todo_push(input: String) -> Result<String> {
        persona_core::todo_push::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_people_lookup_bounds(input: String) -> Result<String> {
        persona_core::people_lookup_bounds::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_main_chat_background(input: String) -> Result<String> {
        persona_core::main_chat_background::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_onboard_presets(input: String) -> Result<String> {
        persona_core::onboard_presets::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_preview_handoff(input: String) -> Result<String> {
        persona_core::preview_handoff::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_plan_continuation(input: String) -> Result<String> {
        persona_core::plan_continuation::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_persona_cards(input: String) -> Result<String> {
        persona_core::persona_cards::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_port_halfclose(input: String) -> Result<String> {
        persona_core::port_halfclose::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_handoff_todo_sync(input: String) -> Result<String> {
        persona_core::handoff_todo_sync::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_plan_snapshot(input: String) -> Result<String> {
        persona_core::plan_snapshot::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_task_repositories(input: String) -> Result<String> {
        persona_core::task_repositories::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_question_review(input: String) -> Result<String> {
        persona_core::question_review::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_runtime_policy_rotation(input: String) -> Result<String> {
        persona_core::runtime_policy_rotation::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_todo_counts(input: String) -> Result<String> {
        persona_core::todo_counts::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_pref_scope(input: String) -> Result<String> {
        persona_core::pref_scope::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_file_types_ext(input: String) -> Result<String> {
        persona_core::file_types::project_ext_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_file_types(head: Uint8ArraySlice<'_>) -> Result<String> {
        persona_core::file_types::project_json(head.as_ref()).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_answer(input: String) -> Result<String> {
        let input: persona_core::answer::Input = from_json(&input)?;
        let transition = persona_core::answer::project(&input)
            .ok_or_else(|| napi_ohos::Error::from_reason("answer: operation has no transition"))?;
        to_json(&transition)
    }

    #[napi(catch_unwind)]
    pub fn core_display_answer(label: String) -> Result<String> {
        // Unlike the object projections, this NAPI function takes the bare option label.
        to_json(&persona_core::answer::display(&label))
    }

    #[napi(catch_unwind)]
    pub fn core_project_stream_chunks(input: String) -> Result<String> {
        to_json(&persona_core::stream_chunks::split(&from_json(&input)?))
    }

    #[napi(catch_unwind)]
    pub fn core_project_stream_repair(input: String) -> Result<String> {
        to_json(&persona_core::stream_repair::project(&from_json(&input)?))
    }

    #[napi(catch_unwind)]
    pub fn core_project_plain_open_fence(input: String) -> Result<String> {
        to_json(&persona_core::stream_repair::plain_open_fence(&from_json(&input)?))
    }

    #[napi(catch_unwind)]
    pub fn core_project_viewed_images(input: String) -> Result<String> {
        to_json(&persona_core::viewed_images::project(&from_json(&input)?))
    }

    #[napi(catch_unwind)]
    pub fn core_project_recents(input: String) -> Result<String> {
        to_json(&persona_core::recents::input_fixture(&from_json(&input)?))
    }

    #[napi(catch_unwind)]
    pub fn core_project_task_index(input: String) -> Result<String> {
        to_json(&persona_core::task_index::project(&from_json(&input)?))
    }

    #[napi(catch_unwind)]
    pub fn core_project_turns(input: String) -> Result<String> {
        to_json(&persona_core::turns::project(&from_json(&input)?))
    }

    #[napi(catch_unwind)]
    pub fn core_project_markdown(input: String) -> Result<String> {
        to_json(&persona_core::markdown::project(&from_json(&input)?))
    }
    #[napi(catch_unwind)]
    pub fn core_project_agent_bots(input: String) -> Result<String> {
        persona_core::agent_bots::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }

    #[napi(catch_unwind)]
    pub fn core_project_attention(input: String) -> Result<String> {
        persona_core::attention::project_json(&input).map_err(napi_ohos::Error::from_reason)
    }
}
