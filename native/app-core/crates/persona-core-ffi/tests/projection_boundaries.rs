//! Replays the Needs You, answer, stream-chunk, stream-repair, turn, task-index, viewed-image and recents corpora through the
//! exported C ABI, including each returned buffer. The independently compiled C11 client (`tests/c_abi_smoke.c`)
//! exercises the
//! same boundary from outside Rust; these tests pin the contract for a Rust caller, not for Swift or a device.

use std::collections::BTreeSet;
use std::fs;
use std::path::{Path, PathBuf};
use std::slice;

use persona_core::{
    PersonaCoreBytes, persona_core_bytes_free, persona_core_display_answer, persona_core_project_answer,
    persona_core_project_needs_you, persona_core_project_plain_open_fence, persona_core_project_recents,
    persona_core_project_stream_chunks, persona_core_project_stream_repair, persona_core_project_task_index,
    persona_core_project_turns, persona_core_project_viewed_images,
};
use serde_json::Value;

fn fixtures() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../../spec/fixtures")
}

fn call(projection: unsafe extern "C" fn(*const u8, usize) -> PersonaCoreBytes, input: &[u8]) -> Option<Vec<u8>> {
    let bytes = unsafe { projection(input.as_ptr(), input.len()) };
    if bytes.data.is_null() {
        assert_eq!((bytes.length, bytes.capacity), (0, 0));
        return None;
    }
    let output = unsafe { slice::from_raw_parts(bytes.data, bytes.length) }.to_vec();
    unsafe { persona_core_bytes_free(bytes) };
    Some(output)
}

fn project(projection: unsafe extern "C" fn(*const u8, usize) -> PersonaCoreBytes, input: &Value) -> Value {
    let input = serde_json::to_vec(input).unwrap();
    let output = call(projection, &input).expect("the C ABI returned no projection");
    serde_json::from_slice(&output).expect("the C ABI returned non-JSON bytes")
}

#[cfg(all(feature = "agent-bots", not(feature = "release-android")))]
#[test]
fn c_abi_empty_agent_lists_are_not_refusals() {
    use persona_core::{persona_core_project_agent_bots as bots, persona_core_project_attention as attention};
    use serde_json::json;
    assert_eq!(
        project(bots, &json!({"operation":"order","rows":[],"pins":[]})),
        json!({"order":[],"needsYou":0})
    );
    assert_eq!(
        project(
            attention,
            &json!({"sessions":[],"interactions":[],"mutes":{"sessions":[],"spaces":[]}})
        ),
        json!({"needs_you":0,"more":0,"items":[]})
    );
    assert!(call(bots, br#"{"operation":"chats","machineId":"m","node":{"bot_id":"b","chats":[]},"mayCreate":false,"mayCreate":true}"#).is_none());
    assert!(
        call(
            attention,
            br#"{"sessions":[],"interactions":[],"mutes":{"sessions":[],"spaces":[]},"cap":1,"cap":0}"#
        )
        .is_none()
    );
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_entries_distinguishes_empty_lists_from_an_invalid_snapshot() {
    use persona_core::persona_core_project_entries;
    let empty = serde_json::json!({
        "conversation": "main", "main": "main", "now": "2026-11-10T12:00:00Z",
        "todos": [], "sessions": [], "interactions": [], "plans": {}, "feed": []
    });
    let actual = project(persona_core_project_entries, &empty);
    assert_eq!(
        actual,
        serde_json::json!({
            "needs_you": [], "running": [], "shelved": [],
            "tray": {"running": {"n": 0}, "verify": {"n": 0}, "parked": {"n": 0}, "review": {"n": 0}, "finished": {"n": 0}}
        })
    );
    for invalid in [b"{}".as_slice(), b"null", b"\xff", b""] {
        assert!(call(persona_core_project_entries, invalid).is_none());
    }
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_sidebar_chats_returns_five_empty_arrays_only_on_success() {
    use persona_core::persona_core_project_sidebar_chats as sidebar;
    let input = serde_json::json!({"assistant":{"machine_id":"hub"},"conversations":[]});
    assert_eq!(
        project(sidebar, &input),
        serde_json::json!({"directions": [], "pinned": [], "groups": [], "waiting": [], "recent": []})
    );
    for bad in [b"{}".as_slice(), b"[]", b"\xff", b""] {
        assert!(call(sidebar, bad).is_none());
    }
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_fold_summaries_distinguish_empty_runs_from_refusals() {
    use persona_core::{persona_core_project_fold_changes as changes, persona_core_project_fold_sources as sources};
    let empty = serde_json::json!({"items": []});
    assert_eq!(project(changes, &empty), serde_json::json!({"changes": []}));
    assert_eq!(project(sources, &empty), serde_json::json!({"sources": []}));
    for invalid in [
        b"".as_slice(),
        b"\xff",
        b"{}",
        br#"{"items":[{}]}"#,
        br#"{"items":[],"expected":{}}"#,
    ] {
        assert!(call(changes, invalid).is_none());
        assert!(call(sources, invalid).is_none());
    }
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_triage_distinguishes_an_empty_list_from_an_invalid_snapshot() {
    use persona_core::persona_core_project_triage as triage;
    let input = serde_json::json!({
        "operation": "groups", "input": {
            "now": "2026-11-10T12:00:00Z", "todos": [], "sessions": [], "include_quiet": false
        }
    });
    assert_eq!(
        project(triage, &input),
        serde_json::json!({"sections": {}, "open": 0, "shelved": 0, "finished": 0, "cancelled": 0})
    );
    for invalid in [
        b"{}".as_slice(),
        b"null",
        b"\xff",
        b"",
        br#"{"operation":"groups","input":{}}"#,
    ] {
        assert!(call(triage, invalid).is_none());
    }
    let empty = unsafe { triage(std::ptr::null(), 0) };
    assert!(empty.data.is_null());
    assert_eq!((empty.length, empty.capacity), (0, 0));
    unsafe { persona_core_bytes_free(empty) };
}

#[cfg(all(feature = "session-search", not(feature = "release-android")))]
#[test]
fn c_abi_session_search_distinguishes_an_empty_result_from_an_invalid_snapshot() {
    use persona_core::persona_core_project_session_search as search;
    let mut input = serde_json::json!({
        "now": "2026-01-02T14:00:00+02:00", "query": "host:studio", "machines": [],
        "sessions": [], "interactions": [], "pins": {"sessions": []}
    });
    assert_eq!(project(search, &input), serde_json::json!([]));
    input["sessions"] = serde_json::json!([{"machine_id":"box", "session_id":"", "state":"idle"}]);
    assert!(call(search, &serde_json::to_vec(&input).unwrap()).is_none());
    for invalid in [b"{}".as_slice(), b"null", b"\xff", b""] {
        assert!(call(search, invalid).is_none());
    }
}

#[cfg(all(feature = "chat-search", not(feature = "release-android")))]
#[test]
fn c_abi_chat_search_distinguishes_no_fields_from_a_refusal() {
    use persona_core::persona_core_project_chat_search as search;
    let input = serde_json::json!({"id":"m", "seq":1, "kind":"image", "role":"user"});
    assert_eq!(project(search, &input), serde_json::json!({"fields":[], "index":null}));
    for invalid in [b"{}".as_slice(), b"null", b"\xff", b""] {
        assert!(call(search, invalid).is_none());
    }
    let empty = unsafe { search(std::ptr::null(), 0) };
    assert!(empty.data.is_null());
    assert_eq!((empty.length, empty.capacity), (0, 0));
    unsafe { persona_core_bytes_free(empty) };
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_inbox_distinguishes_no_items_from_a_refusal() {
    use persona_core::persona_core_project_inbox as inbox;
    let request = serde_json::json!({"operation":"hub_inbox_order", "input":{"items":[]}});
    assert_eq!(project(inbox, &request), serde_json::json!({"ids":[]}));
    for bad in [
        b"".as_slice(),
        b"\xff",
        b"{}",
        br#"{"operation":"hub_inbox_order","input":{}}"#,
    ] {
        assert!(call(inbox, bad).is_none());
    }
    let empty = unsafe { inbox(std::ptr::null(), 0) };
    assert!(empty.data.is_null());
    assert_eq!((empty.length, empty.capacity), (0, 0));
    unsafe { persona_core_bytes_free(empty) };
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_deep_links_keeps_an_unsafe_url_distinct_from_invalid_input() {
    use persona_core::persona_core_project_deep_links as links;
    let request =
        serde_json::json!({"operation":"parse", "url":"persona://open/%252e%252e/todos", "hubs":[], "desktop":true});
    assert_eq!(
        project(links, &request),
        serde_json::json!({"page":null,"reason":"unsafe"})
    );
    for bad in [b"".as_slice(), b"\xff", b"{}", br#"{"operation":"parse","hubs":[]}"#] {
        assert!(call(links, bad).is_none());
    }
    let empty = unsafe { links(std::ptr::null(), 0) };
    assert!(empty.data.is_null());
    assert_eq!((empty.length, empty.capacity), (0, 0));
    unsafe { persona_core_bytes_free(empty) };
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_side_fold_distinguishes_no_rows_from_a_refusal() {
    use persona_core::persona_core_project_side_fold as fold;
    let empty = serde_json::json!({"sessions":[], "interactions":[]});
    assert_eq!(
        project(fold, &empty),
        serde_json::json!({"fold":{}, "rows":[], "cards":[]})
    );
    for bad in [
        b"".as_slice(),
        b"\xff",
        b"{}",
        br#"{"sessions":[[]],"interactions":[]}"#,
    ] {
        assert!(call(fold, bad).is_none());
    }
    let refused = unsafe { fold(std::ptr::null(), 0) };
    assert!(refused.data.is_null());
    assert_eq!((refused.length, refused.capacity), (0, 0));
    unsafe { persona_core_bytes_free(refused) };
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_card_actions_distinguishes_absence_from_a_bad_request() {
    use persona_core::persona_core_project_card_actions as cards;
    let request = serde_json::json!({"shape":"decision","facts":{},"expired":false});
    assert_eq!(project(cards, &request), serde_json::json!({}));
    for bad in [
        b"".as_slice(),
        b"\xff",
        b"{}",
        br#"{"shape":"interaction","interaction":[]}"#,
    ] {
        assert!(call(cards, bad).is_none());
    }
    let empty = unsafe { cards(std::ptr::null(), 0) };
    assert!(empty.data.is_null());
    assert_eq!((empty.length, empty.capacity), (0, 0));
    unsafe { persona_core_bytes_free(empty) };
}

#[cfg(not(feature = "release-android"))]
fn assert_replay_refuses_malformed(f: unsafe extern "C" fn(*const u8, usize) -> PersonaCoreBytes) {
    for bad in [b"".as_slice(), b"\xff", b"[]", br#"{"expected":"public"}"#] {
        assert!(call(f, bad).is_none());
    }
    let empty = unsafe { f(std::ptr::null(), 0) };
    assert!(empty.data.is_null());
    assert_eq!((empty.length, empty.capacity), (0, 0));
    unsafe { persona_core_bytes_free(empty) };
}

#[cfg(all(feature = "link-routing", not(feature = "release-android")))]
#[test]
fn c_abi_invalid_link_is_a_successful_projection() {
    use persona_core::persona_core_project_link_routing as link;
    assert_eq!(project(link, &serde_json::json!({"url":""})), "invalid");
    assert_replay_refuses_malformed(link);
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_empty_permission_title_is_a_successful_projection() {
    use persona_core::persona_core_project_permission_title as title;
    assert_eq!(project(title, &serde_json::json!({})), serde_json::json!({"key":""}));
    assert_replay_refuses_malformed(title);
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_distinguishes_empty_views_and_zero_tokens_from_rejection() {
    use persona_core::{persona_core_project_counts_views as views, persona_core_project_token_count as tokens};
    use serde_json::json;

    let empty = json!({"given":{"kept":[]}, "when":{"hub":"h", "event":"restarted"}});
    assert_eq!(project(views, &empty), json!({"kept":[], "totals":{}}));
    assert_eq!(project(tokens, &json!({"tokens":0})), json!({"text":"0"}));
    assert_eq!(
        project(tokens, &json!({"tokens":i64::MIN})),
        json!({"text":"-9220000T"})
    );
    assert!(
        call(
            views,
            br#"{"given":{"kept":[]},"when":{"event":"signedOut","event":"restarted","hub":"h"}}"#
        )
        .is_none()
    );
    assert!(call(tokens, br#"{"tokens":1,"tokens":2}"#).is_none());
    for invalid in [b"".as_slice(), b"\xff", b"null", b"{}", b"[]"] {
        assert!(call(views, invalid).is_none());
        assert!(call(tokens, invalid).is_none());
    }
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_plain_text_and_idle_prompt_are_successful_not_empty() {
    use persona_core::{persona_core_project_injected as injected, persona_core_project_star_prompt as prompt};
    use serde_json::json;

    assert_eq!(call(injected, br#"{"text":""}"#).unwrap(), b"null");
    let state = json!({"launches":20,"threshold":20,"snoozedUntil":1,"done":false,"pillHidden":true,"welcomed":false});
    assert_eq!(
        project(prompt, &json!({"state":state,"now":1,"event":null})),
        json!({"state":state,"pill":false,"card":true,"toast":false})
    );
    assert_replay_refuses_malformed(injected);
    assert_replay_refuses_malformed(prompt);
    assert!(call(injected, br#"{"text":"\ud800"}"#).is_none());
    assert!(call(prompt, br#"{"state":[],"now":1,"event":"launch"}"#).is_none());
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_empty_labels_false_comparisons_and_plain_files_are_successful_json() {
    use persona_core::{persona_core_project_file_kinds as files, persona_core_project_model_names as models};
    use serde_json::json;

    assert_eq!(
        project(models, &json!({"operation":"display", "id":""})),
        json!({"name":"", "context":""})
    );
    assert_eq!(
        project(models, &json!({"operation":"compact", "input":"<synthetic>"})),
        json!("")
    );
    assert_eq!(
        project(models, &json!({"operation":"same", "picked":"", "answered":""})),
        json!(false)
    );
    for name in ["", ".env", "server.key"] {
        assert_eq!(
            project(files, &json!({"name":name})),
            json!({"kind":"other", "color":null})
        );
    }
    for invalid in [b"".as_slice(), b"\xff", b"null", b"{}", b"[]"] {
        assert!(call(models, invalid).is_none());
        assert!(call(files, invalid).is_none());
    }
    assert!(call(models, br#"{"operation":"compact","input":"one","input":"two"}"#).is_none());
    assert!(call(files, br#"{"name":"one","name":"two"}"#).is_none());
}

#[cfg(all(feature = "tool-names", not(feature = "release-android")))]
#[test]
fn c_abi_tool_names_returns_owned_json_even_for_an_absent_label_or_empty_subject() {
    use persona_core::persona_core_project_tool_names as names;
    use serde_json::json;

    for (request, expected) in [
        (json!({"check":"mcp_label","input":"Read"}), Value::Null),
        (json!({"check":"subject","input":null}), json!("")),
        (json!({"check":"arguments","input":{}}), json!([])),
    ] {
        assert_eq!(project(names, &request), expected);
    }
    for bad in [
        b"".as_slice(),
        b"\xff",
        b"{}",
        br#"{"check":"tool_subject","input":{}}"#,
    ] {
        assert!(call(names, bad).is_none());
    }
    let empty = unsafe { names(std::ptr::null(), 0) };
    assert!(empty.data.is_null());
    assert_eq!((empty.length, empty.capacity), (0, 0));
    unsafe { persona_core_bytes_free(empty) };
}

#[cfg(not(feature = "release-android"))]
#[test]
fn c_abi_sidebar_and_usage_readers_keep_empty_results_distinct_from_failure() {
    use persona_core::{
        persona_core_project_agent_names as names, persona_core_project_navigation as nav,
        persona_core_project_usage_windows as usage,
    };
    use serde_json::json;

    assert_eq!(
        project(nav, &json!({"catalog": [], "record": {}})),
        json!({
            "shown": [], "more": [], "visible_keys": [], "sections": [{"id":"", "pages":[]}]
        })
    );
    assert_eq!(
        project(usage, &json!({"now":"2026-12-01T12:00:00Z", "account": {}})),
        false
    );
    assert_eq!(project(names, &json!({"reader":"apple_usage", "kind":""})), Value::Null);
    assert_eq!(project(names, &json!({"kinds":[]})), json!([]));
    for project in [nav, usage, names] {
        for invalid in [b"".as_slice(), b"\xff", b"null", b"{}", b"[]", b"{", b"not JSON"] {
            assert!(call(project, invalid).is_none());
        }
        let empty = unsafe { project(std::ptr::null(), 0) };
        assert!(empty.data.is_null());
        assert_eq!((empty.length, empty.capacity), (0, 0));
        unsafe { persona_core_bytes_free(empty) };
    }
}

#[cfg(all(feature = "chat-replay", not(feature = "release-android")))]
#[test]
fn c_abi_chat_replays_distinguish_owned_empty_results_from_rejection() {
    use persona_core::{
        persona_core_project_bot_sessions as bots, persona_core_project_chat_export as export,
        persona_core_project_passed_up_cards as cards,
    };
    use serde_json::json;

    let data: Value =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/chat-export/cases.json")).unwrap();
    let document = json!({"items":[], "meta":{"title":"Notes", "agent":""}, "words":data["words"],
        "time":"utc", "work":false, "partial":false});
    let empty = json!({"sessions":[],"interactions":[],"main":"m","lead":"l","manager":"assistant"});
    for replay in [bots, cards, export] {
        for bad in [b"".as_slice(), b"\xff", b"null", b"{}", b"[]", b"{", b"{}{}"] {
            assert!(call(replay, bad).is_none());
        }
    }
    assert_eq!(
        project(bots, &json!({"row":{"status":"idle"},"seen_at":""})),
        json!({"state":"idle","bot":null,"awaits_reply":false,"unseen_result":false,"asks":""})
    );
    assert_eq!(project(cards, &empty), json!({"main":[], "lead":[]}));
    assert_eq!(project(export, &document), "# Notes\n");
}

#[cfg(all(feature = "snapshot-replay", not(feature = "release-android")))]
#[test]
fn c_abi_snapshots_distinguish_empty_success_and_preserve_legacy_decision_bytes() {
    use persona_core::{
        persona_core_project_agent_highlights as highlights, persona_core_project_speakers_align as align,
        persona_core_project_todo_push as push,
    };
    use serde_json::json;

    for replay in [align, highlights, push] {
        for bad in [
            b"".as_slice(),
            b"\xff",
            b"null",
            b"[",
            b"[]",
            b"{}{}",
            br#"{"expected":{}}"#,
        ] {
            assert!(call(replay, bad).is_none());
        }
    }
    assert_eq!(
        project(align, &json!({"operation":"number","input":{"raw_turns":[]}})),
        json!({"next":1,"turns":[],"people":[]})
    );
    let empty = json!({"now":"2026-01-01T08:00:00+08:00","records":[]});
    assert_eq!(
        project(highlights, &empty),
        json!({"mode":"rules","fallback_reason":"","groups":[],"generated_at":"2026-01-01T00:00:00Z"})
    );
    let raw = br#"{"owner":"m","todo":{"id":"t","asked_at":"2026-01-02T00:00:00Z","recommend":"a&b","options":["c"],"ask":"hidden"}}"#;
    let expected = br#"{"category":"TODO_DECIDE","mutable_content":false,"todo":{"asked_at":"2026-01-02T00:00:00Z","id":"t","manager":"m","recommend":"a\u0026b"}}"#;
    assert_eq!(call(push, raw).unwrap(), expected);
}

#[cfg(all(feature = "handoff-replay", not(feature = "release-android")))]
#[test]
fn c_abi_handoff_refusal_is_not_a_negative_decision_or_an_empty_inventory() {
    use persona_core::{
        persona_core_project_persona_cards as cards, persona_core_project_plan_continuation as plans,
        persona_core_project_preview_handoff as preview,
    };
    use serde_json::json;

    for f in [preview, plans, cards] {
        assert_replay_refuses_malformed(f);
        assert!(call(f, b"{").is_none());
        assert!(call(f, b"{}").is_none());
    }
    assert_eq!(
        project(
            preview,
            &json!({"kind":"page", "url":"file:///a", "allow_private":true})
        ),
        json!({"handoff_eligible":false,"handoff_reason":"","handoff_url":"","handoff_host":""})
    );
    assert_eq!(
        project(plans, &json!({"conversation":"c","plans":[],"todos":[]})),
        json!({})
    );
    assert_eq!(
        project(cards, &json!({"sessions":[],"interactions":[]})),
        json!({"card_ids":[]})
    );
}

#[cfg(all(feature = "halfclose-handoff-plan", not(feature = "release-android")))]
#[test]
fn c_abi_plan_receipts_preserve_the_original_json_tokens() {
    let doc: Value = serde_json::from_str(include_str!("../../../tests/plan_receipts_manifest.json")).unwrap();
    let cases = doc["cases"].as_array().unwrap();
    assert_eq!(cases.len(), 9);
    for case in cases {
        let bytes = case["raw"].as_str().unwrap().as_bytes();
        let output = call(persona_core::persona_core_project_plan_snapshot, bytes).expect("missing C response");
        assert_eq!(
            serde_json::from_slice::<Value>(&output).unwrap(),
            case["expected"],
            "{}",
            case["name"]
        );
    }
}

#[cfg(all(feature = "task-review-replay", not(feature = "release-android")))]
#[test]
fn repository_errors_and_disabled_actions_are_not_binding_failures() {
    use persona_core::{
        persona_core_project_question_review as review, persona_core_project_runtime_policy_rotation as rotation,
        persona_core_project_task_repositories as repositories,
    };
    use serde_json::json;

    for f in [repositories, review, rotation] {
        assert_replay_refuses_malformed(f);
        assert!(call(f, b"{}").is_none());
    }
    assert_eq!(
        project(repositories, &json!({"operation":"alias","input":{"alias":".."}})),
        false
    );
    assert_eq!(
        project(
            review,
            &json!({"profile":"ios_current","interaction":{"id":"q","kind":"question",
        "questions":[{"question":"Which?"}]},"operation":{"action":"submit"}})
        ),
        json!({"allowed":false,"resolution":null,"reviewing":false})
    );
    assert_eq!(
        project(
            rotation,
            &json!({"caps":{},"assistant":true,"carries_policy":true,
        "running":{"policy":"a","style":""}, "sending":{"policy":"","style":""}})
        ),
        json!({"running_text":"a","sending_text":"","rotates":false})
    );
}

#[cfg(all(feature = "frame-replay", not(feature = "release-android")))]
#[test]
fn c_abi_lock_and_frame_replays_preserve_nulls_and_unsigned_numbers() {
    use persona_core::{
        persona_core_project_approval_policy as policy, persona_core_project_screen_link as link,
        persona_core_project_screen_video as video,
    };
    use serde_json::json;

    for replay in [policy, link, video] {
        for bad in [b"".as_slice(), b"\xff", b"null", b"{}", b"[]", b"{", b"{}{}"] {
            assert!(call(replay, bad).is_none());
        }
    }
    let watch = json!({"profile":"ios_current","entry":"watch","kind":"plan","locked":true});
    let result = project(policy, &watch);
    let first = &result["actions"][0];
    assert_eq!(first.get("available_now"), Some(&Value::Null));
    assert_eq!(first.get("requires_unlock"), Some(&Value::Null));
    for (codec, hex, message) in [
        (
            link as unsafe extern "C" fn(*const u8, usize) -> PersonaCoreBytes,
            "0000000906ffffffffffffffff",
            json!({"type":"ping","value":u64::MAX}),
        ),
        (
            video,
            "0000000e0300000000ffffffffffffffff01",
            json!({"type":"frame","number":0,"capture_micros":u64::MAX,"flags":1,"sample_hex":""}),
        ),
    ] {
        let input = json!({"frame_hex":hex});
        assert_eq!(project(codec, &input), message);
        assert_eq!(project(codec, &json!({"encode":message})), input);
    }
}

#[cfg(all(feature = "screen-tiers", not(feature = "release-android")))]
#[test]
fn c_abi_tier_timelines_distinguish_no_measurements_from_an_invalid_request() {
    use persona_core::{
        persona_core_project_screen_tier_ladder as ladder, persona_core_project_screen_tier_policy as policy,
        persona_core_project_screen_tier_signals as signals,
    };
    use serde_json::json;

    let too_long = vec![b' '; persona_core_domain::REPLAY_LIMIT + 1];
    for replay in [ladder, signals, policy] {
        for bad in [too_long.as_slice(), b"\xff", b"null", b"{}", b"[]", b"{", b"{}{}"] {
            assert!(call(replay, bad).is_none());
        }
    }
    assert_eq!(project(signals, &json!({"steps":[]})), json!([]));
    let empty = project(signals, &json!({"steps":[{"take":{"now":0}}]}));
    assert_eq!(empty[0].get("queueP95Ms"), Some(&Value::Null));
    let display = json!({"points":[1,1],"pixels":[1,1],"maxSize":0});
    let mut input = json!({"bias":"auto","capKbps":200,"maxFps":1});
    input
        .as_object_mut()
        .unwrap()
        .extend(display.as_object().unwrap().clone());
    let tiers = project(ladder, &input);
    let request = json!({"init":{"display":display,"bias":"auto","capKbps":200,"maxFps":1,"link":null,"now":0},
        "steps":[{"helper":{"kbps":0}},{"setBias":{"bias":"auto","now":1}}]});
    let result = project(policy, &request);
    assert_eq!(result["changes"], json!([null]));
    assert_eq!(result["start"]["minKbps"], tiers[0]["minKbps"]);
    assert_eq!(result["start"]["width"], 2);
}

#[test]
fn c_abi_needs_you_distinguishes_zero_from_invalid_and_returns_owned_rows() {
    let doc: Value = serde_json::from_slice(&fs::read(fixtures().join("needs-you/cases.json")).unwrap()).unwrap();
    let cases = doc["cases"].as_array().unwrap();
    assert_eq!(cases.len(), 18);
    for case in cases {
        let mut expected = case["expected"].clone();
        if case["name"] == "waiting_bot_home_chat_counts_beside_ordinary_agents" {
            expected["bot_homes"] = Value::from(1);
        }
        let actual = project(persona_core_project_needs_you, &case["input"]);
        assert_eq!(actual, expected, "{}", case["name"]);
    }
    for invalid in [b"{}".as_slice(), b"not JSON", b"\xff", b""] {
        assert!(call(persona_core_project_needs_you, invalid).is_none());
    }
}

#[test]
fn c_abi_answer_replays_questions_and_recommendations_and_rejects_bad_input() {
    let mut replayed = BTreeSet::new();
    for (file, recommended, count) in [("questions.json", false, 15), ("recommended.json", true, 9)] {
        let document: Value = serde_json::from_slice(&fs::read(fixtures().join("answer").join(file)).unwrap()).unwrap();
        let cases = document["cases"].as_array().unwrap();
        assert_eq!(cases.len(), count, "{file}: exact case count");
        for case in cases {
            let name = case["name"].as_str().unwrap().to_owned();
            let input = &case["input"];
            let transition = project(persona_core_project_answer, input);
            let operation = &input["operation"];
            let mut actual = serde_json::json!({
                "allowed": transition["allowed"],
                "resolution": transition["resolution"],
            });
            if transition["page"] != operation["page"] {
                actual["next_page"] = transition["page"].clone();
            }
            let question = &input["interaction"]["questions"][operation["page"].as_u64().unwrap() as usize];
            if operation["action"] == "pick_option"
                && transition["allowed"] == Value::Bool(true)
                && question["multi_select"] == Value::Bool(true)
            {
                actual["picks"] = transition["picks"].clone();
            }
            if recommended {
                let label = question["options"][operation["option_index"].as_u64().unwrap() as usize]["label"]
                    .as_str()
                    .unwrap();
                let display = project(persona_core_display_answer, &Value::String(label.to_owned()));
                actual["display"] = display;
            }
            assert_eq!(actual, case["expected"], "C ABI answer: {name}");
            assert!(replayed.insert(name), "duplicate answer case");
        }
    }
    assert_eq!(replayed.len(), 24, "15 question + 9 recommendation cases");
    assert!(call(persona_core_project_answer, b"{\"invalid\":true}").is_none());
    assert!(call(persona_core_project_answer, b"not JSON").is_none());
    assert!(call(persona_core_project_answer, &[0xff]).is_none());
    assert!(call(persona_core_display_answer, b"{\"label\":1}").is_none());
    eprintln!("C ABI answer replay: {} complete expected objects", replayed.len());
}

#[test]
fn c_abi_stream_chunks_replays_all_cases_and_rejects_bad_input() {
    let document: Value =
        serde_json::from_slice(&fs::read(fixtures().join("stream-chunks/split.json")).unwrap()).unwrap();
    let cases = document["cases"].as_array().unwrap();
    assert_eq!(cases.len(), 21);
    let mut replayed = BTreeSet::new();
    for case in cases {
        let name = case["name"].as_str().unwrap().to_owned();
        let actual = project(persona_core_project_stream_chunks, &case["input"]);
        assert_eq!(actual, case["expected"], "C ABI stream_chunks: {name}");
        assert!(replayed.insert(name), "duplicate stream case");
    }
    assert_eq!(replayed.len(), 21);
    assert!(call(persona_core_project_stream_chunks, b"{\"invalid\":true}").is_none());
    assert!(call(persona_core_project_stream_chunks, b"not JSON").is_none());
    eprintln!(
        "C ABI stream_chunks replay: {} complete {{done, tail}} objects",
        replayed.len()
    );
}

#[test]
fn stream_end_describes_the_original_prefix_not_the_synthetic_closure() {
    for (text, repaired, end) in [
        (" \t", "", "text"),
        ("```rust\nx\n  ", "```rust\nx\n```", "code"),
        ("```\nx\n```\n\t", "```\nx\n```\n", "text"),
        ("$$\nx\n$$\n", "$$\nx\n$$\n", "text"),
        ("\\(x\\)", "\\(x\\)", "math"),
        ("before $x+y$", "before $x+y$", "text"),
        ("|a|b|\n|-|-|\n|c", "|a|b|\n|-|-|\n", "table"),
    ] {
        let input = serde_json::json!({"text":text});
        assert_eq!(
            project(persona_core_project_stream_repair, &input),
            serde_json::json!({"repaired":repaired,"end":end}),
            "{text:?}"
        );
    }
}

#[test]
fn c_abi_stream_repair_calls_the_projection_and_rejects_bad_utf8_and_expectations() {
    // Independently transcribed from StreamRepairTests.closesAnOpenCodeFenceWithItsOwnMarker and
    // tellsWhereTheTextEnds; the second field is not derived from the projected output.
    let expected = serde_json::json!({
        "repaired": "text\n```ts\nconst a\n```",
        "end": "code",
    });
    let input = serde_json::json!({"text": "text\n```ts\nconst a"});
    let actual = project(persona_core_project_stream_repair, &input);
    assert_eq!(actual, expected);
    let mut wrong_end = expected.clone();
    wrong_end["end"] = serde_json::json!("text");
    assert_ne!(actual, wrong_end);
    let mut wrong_repaired = expected.clone();
    wrong_repaired["repaired"] = serde_json::json!("wrong");
    assert_ne!(actual, wrong_repaired);
    let mut extra = expected.clone();
    extra
        .as_object_mut()
        .unwrap()
        .insert("extra".to_owned(), Value::Bool(true));
    assert_ne!(actual, extra);
    assert!(call(persona_core_project_stream_repair, b"{\"invalid\":true}").is_none());
    assert!(call(persona_core_project_stream_repair, b"not JSON").is_none());
    assert!(call(persona_core_project_stream_repair, &[0xff]).is_none());
    eprintln!("C ABI stream_repair: Rust caller, complete object, invalid UTF-8 and negatives");
}

#[test]
fn c_abi_plain_open_fence_uses_the_independent_apple_expectation_and_rejects_bad_inputs() {
    let input = serde_json::json!({
        "text": "看图：\n```mermaid\ngraph TD",
        "drawn": ["mermaid", "math"],
    });
    let expected = serde_json::json!({"text": "看图：\n```\ngraph TD"});
    let actual = project(persona_core_project_plain_open_fence, &input);
    assert_eq!(actual, expected);
    let mut wrong = expected.clone();
    wrong["text"] = serde_json::json!("看图：\n```mermaid\ngraph TD");
    assert_ne!(actual, wrong);
    let mut extra = expected.clone();
    extra
        .as_object_mut()
        .unwrap()
        .insert("extra".to_owned(), Value::Bool(true));
    assert_ne!(actual, extra);
    for malformed in [
        &br#"{"text":"```mermaid"}"#[..],
        &br#"{"drawn":[]}"#[..],
        &br#"{"text":1,"drawn":[]}"#[..],
        b"not JSON",
        &[0xff],
    ] {
        assert!(call(persona_core_project_plain_open_fence, malformed).is_none());
    }
    eprintln!("C ABI plain_open_fence: independent Apple expectation, invalid UTF-8 and negatives");
}

fn lines_documents() -> Vec<Value> {
    let mut paths: Vec<PathBuf> = fs::read_dir(fixtures().join("lines"))
        .expect("lines fixtures")
        .map(|entry| entry.expect("directory entry").path())
        .filter(|path| path.extension().is_some_and(|extension| extension == "json"))
        .collect();
    paths.sort();
    assert_eq!(paths.len(), 9, "the lines file set is the manifest boundary");
    paths
        .iter()
        .map(|path| serde_json::from_slice(&fs::read(path).unwrap()).unwrap())
        .collect()
}

/// The current-iOS overlay, applied by the caller exactly as the Kotlin and C-client replays apply it.
fn expected_turns(case: &Value, overlay: &Value) -> Value {
    let name = case["name"].as_str().unwrap();
    let wake = &overlay["turn_wake_state"];
    let drop = wake["drop"].as_str().unwrap();
    let set = wake["set"].as_str().unwrap();
    let mut expected = case["expected"].clone();
    let turns = expected["turns"].as_array_mut().unwrap();
    for turn in turns.iter_mut() {
        let turn = turn.as_object_mut().unwrap();
        assert!(turn.remove(drop).is_some(), "{name}: stale wake drop");
        let id = turn["id"].as_str().unwrap();
        let pending = wake["pending"].as_array().unwrap().iter().any(|reference| {
            reference["case"] == Value::String(name.to_owned()) && reference["turn"] == Value::String(id.to_owned())
        });
        turn.insert(set.to_owned(), Value::Bool(pending));
    }
    for entry in overlay["cases"].as_array().unwrap() {
        if entry["name"] != Value::String(name.to_owned()) {
            continue;
        }
        if let Some(replace) = entry.get("replace") {
            for (key, value) in replace.as_object().unwrap() {
                expected[key] = value.clone();
            }
        }
        if let Some(fields) = entry.get("turn_fields") {
            for (id, patch) in fields.as_object().unwrap() {
                let mut matched = 0;
                for turn in expected["turns"].as_array_mut().unwrap() {
                    if turn["id"] == Value::String(id.clone()) {
                        matched += 1;
                        for (key, value) in patch.as_object().unwrap() {
                            turn[key] = value.clone();
                        }
                    }
                }
                assert_eq!(matched, 1, "{name}/{id}: the overlay must name exactly one turn");
            }
        }
    }
    expected["turns"].clone()
}

#[test]
fn c_abi_turns_replays_the_static_corpus_with_the_overlay() {
    let overlay: Value =
        serde_json::from_slice(&fs::read(fixtures().join("lines/ios/differences.json")).unwrap()).unwrap();
    let mut replayed = BTreeSet::new();
    let mut turn_objects = 0;
    for document in lines_documents() {
        for case in document["cases"].as_array().unwrap() {
            let name = case["name"].as_str().unwrap().to_owned();
            if case["expected"].get("checkpoints").is_some() || case["input"].get("operations").is_some() {
                continue;
            }
            let actual = project(persona_core_project_turns, &case["input"]);
            let expected = expected_turns(case, &overlay);
            assert_eq!(actual, expected, "C ABI turns: {name}");
            turn_objects += expected.as_array().unwrap().len();
            assert!(replayed.insert(name), "duplicate static turn case");
        }
    }
    assert_eq!(replayed.len(), 57, "the exact static turn manifest");
    assert_eq!(turn_objects, 73, "the 54 non-empty cases hold 73 complete turn objects");
    assert!(call(persona_core_project_turns, b"{\"invalid\":true}").is_none());
    assert!(call(persona_core_project_turns, b"not JSON").is_none());
    eprintln!(
        "C ABI turns replay: {} static cases, {turn_objects} turn objects",
        replayed.len()
    );
}

#[test]
fn c_abi_task_index_replays_all_cases_and_rejects_bad_input() {
    let mut replayed = BTreeSet::new();
    let mut receipt = false;
    for document in lines_documents() {
        for case in document["cases"].as_array().unwrap() {
            let name = case["name"].as_str().unwrap().to_owned();
            if case["input"].get("operations").is_some() {
                continue;
            }
            let expected = &case["expected"]["task_index"];
            let is_receipt = name == "background_running_badge";
            if expected.is_null() && !is_receipt {
                continue;
            }
            let actual = project(persona_core_project_task_index, &case["input"]);
            if is_receipt {
                assert_eq!(actual["started"], serde_json::json!(["call_a"]));
                assert_eq!(actual["calls"], serde_json::json!({}));
                assert_eq!(actual["statuses"], serde_json::json!({}));
                assert_eq!(actual["started_at"], serde_json::json!({}));
                receipt = true;
                continue;
            }
            assert_eq!(actual, *expected, "C ABI task_index: {name}");
            assert!(replayed.insert(name), "duplicate task-index case");
        }
    }
    assert_eq!(replayed.len(), 5, "the exact five-case task-index manifest");
    assert!(receipt, "the background receipt boundary must be replayed");
    assert!(call(persona_core_project_task_index, b"{\"invalid\":true}").is_none());
    assert!(call(persona_core_project_task_index, b"not JSON").is_none());
    eprintln!(
        "C ABI task_index replay: {} complete expected objects plus the receipt",
        replayed.len()
    );
}

#[test]
fn c_abi_recents_replays_all_cases_and_rejects_bad_inputs() {
    let names = [
        (
            "recent_conversations",
            vec![
                "open_into_empty",
                "open_goes_first",
                "open_again_moves_to_front",
                "open_the_first_again",
                "keeps_ten",
                "ignores_empty",
                "shown_skips_the_current",
                "shown_skips_the_missing",
                "shown_up_to_the_limit",
                "shown_without_a_current",
                "shown_nothing_else",
            ],
        ),
        (
            "recent_setups",
            vec![
                "record_into_empty",
                "record_moves_the_same_setup_first",
                "record_keeps_twenty",
                "record_differs_by_model",
                "cards_skip_unknown_machines",
                "cards_at_most_three",
                "cards_offline_shown",
                "model_of_the_latest_same_launcher",
                "model_other_launcher_is_default",
                "model_unknown_machine",
            ],
        ),
    ];
    let mut replayed = BTreeSet::new();
    for (domain, expected_names) in names {
        let document: Value =
            serde_json::from_slice(&fs::read(fixtures().join("recents").join(format!("{domain}.json"))).unwrap())
                .unwrap();
        assert_eq!(document["schema_version"], 1);
        let cases = document["cases"].as_array().unwrap();
        let actual_names: Vec<_> = cases.iter().map(|case| case["name"].as_str().unwrap()).collect();
        assert_eq!(actual_names, expected_names, "{domain}: exact case manifest");
        for case in cases {
            let name = case["name"].as_str().unwrap().to_owned();
            assert!(replayed.insert(name.clone()), "duplicate recents case: {name}");
            let input = serde_json::json!({
                "domain": domain,
                "operation": case["operation"],
                "input": case["input"],
            });
            let actual = project(persona_core_project_recents, &input);
            assert_eq!(actual, case["expected"], "C ABI recents: {domain}/{name}");
        }
    }
    assert_eq!(replayed.len(), 21, "11 conversation + 10 setup cases");
    let first = serde_json::json!({
        "domain": "recent_conversations", "operation": "open",
        "input": {"before": [], "opened": "s:m1/a"},
    });
    let actual = project(persona_core_project_recents, &first);
    assert_eq!(actual, serde_json::json!({"after": ["s:m1/a"]}));
    assert_ne!(actual, serde_json::json!({"after": ["s:m1/wrong"]}));
    for input in [
        serde_json::json!({}),
        serde_json::json!({"domain": "recent_conversations", "operation": "open"}),
        serde_json::json!({"domain": "recent_conversations", "operation": "unknown", "input": {}}),
        serde_json::json!({"domain": "unknown", "operation": "open", "input": {}}),
        serde_json::json!({"domain": 1, "operation": "open", "input": {}}),
        serde_json::json!({"domain": "recent_conversations", "operation": 1, "input": {}}),
        serde_json::json!({"domain": "recent_conversations", "operation": "open", "input": []}),
        serde_json::json!({"domain": "recent_conversations", "operation": "open", "input": {}}),
        serde_json::json!({
            "domain": "recent_conversations", "operation": "open", "input": {"before": 1, "opened": "s:m1/a"},
        }),
    ] {
        let input = serde_json::to_vec(&input).unwrap();
        assert!(
            call(persona_core_project_recents, &input).is_none(),
            "must reject: {input:?}"
        );
    }
    assert!(call(persona_core_project_recents, b"not JSON").is_none());
    assert!(call(persona_core_project_recents, &[0xff]).is_none());
    eprintln!("C ABI recents replay: 11 conversation + 10 setup complete objects; negatives rejected");
}

#[test]
fn c_abi_viewed_images_preserves_the_complete_overlay_line_and_rejects_bad_input() {
    let overlay: Value =
        serde_json::from_slice(&fs::read(fixtures().join("lines/ios/differences.json")).unwrap()).unwrap();
    let case = lines_documents()
        .into_iter()
        .flat_map(|document| document["cases"].as_array().unwrap().clone())
        .find(|case| case["name"] == "tool_images_belong_to_call")
        .expect("the ordinary viewed-image case must exist");
    let expected = overlay["cases"]
        .as_array()
        .unwrap()
        .iter()
        .find(|entry| entry["name"] == case["name"])
        .and_then(|entry| entry["replace"]["lines"].as_array())
        .unwrap()
        .iter()
        .find(|line| line["type"] == "viewed")
        .unwrap();
    let actual = project(persona_core_project_viewed_images, &case["input"]);
    assert_eq!(actual, *expected);
    assert_ne!(
        actual,
        serde_json::json!({
            "id": "vi-wrong",
            "image_ids": expected["image_ids"],
            "is_input": false,
            "type": "viewed",
        })
    );
    assert!(call(persona_core_project_viewed_images, b"{\"invalid\":true}").is_none());
    assert!(call(persona_core_project_viewed_images, b"not JSON").is_none());
    assert!(call(persona_core_project_viewed_images, b"{\"items\":[]}").is_none());
}
