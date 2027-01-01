//! Agents only: the nested `u8/` fixtures have an independent event contract.

use std::collections::BTreeSet;
use std::fs;
use std::path::Path;

use persona_core::needs_you::{Input, project};
use persona_core::state::legacy_views;
use serde_json::{Value, json};

const CASES: [&str; 18] = [
    "cards_of_one_session_are_one_row",
    "a_session_waiting_in_its_terminal_is_a_row",
    "rows_go_oldest_first",
    "a_card_with_no_session_is_its_own_row",
    "a_card_makes_its_session_wait_whatever_its_state",
    "persona_conversations_are_not_agents",
    "muted_and_quiet_agents_are_rows_but_not_on_the_badge",
    "other_states_do_not_need_the_user",
    "a_childs_card_counts_under_its_parent",
    "a_side_counts_under_its_parent",
    "a_quiet_tasks_card_is_a_row_but_not_on_the_badge",
    "a_directory_hidden_card_counts_nowhere",
    "a_held_card_is_listed_but_counts_nowhere",
    "a_handed_card_beside_a_held_one_counts",
    "a_routed_terminal_question_is_held",
    "a_supervisor_held_card_beside_an_open_one_leaves_the_row",
    "an_elicitation_makes_its_session_wait",
    "waiting_bot_home_chat_counts_beside_ordinary_agents",
];

fn fixture(file: &str) -> Value {
    let path = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../../spec/fixtures")
        .join(file);
    let doc: Value = serde_json::from_slice(&fs::read(path).unwrap()).unwrap();
    assert_eq!(doc["version"], 1);
    doc
}

fn projected(value: &Value) -> Value {
    let input: Input = serde_json::from_value(value.clone()).unwrap();
    serde_json::to_value(project(&input).unwrap()).unwrap()
}

#[test]
fn exact_agents_manifest_and_complete_canonical_results() {
    let directory = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../../spec/fixtures/needs-you");
    let files: Vec<_> = fs::read_dir(directory)
        .unwrap()
        .map(|file| file.unwrap().file_name())
        .filter(|file| file.to_string_lossy().ends_with(".json"))
        .collect();
    assert_eq!(files, ["cases.json"]);
    let doc = fixture("needs-you/cases.json");
    let cases = doc["cases"].as_array().unwrap();
    assert_eq!(
        cases.iter().map(|c| c["name"].as_str().unwrap()).collect::<Vec<_>>(),
        CASES
    );

    // Only the manager's counts sample specifies the optional bot_homes count. Never apply a
    // known_differences replacement: those record the still-shipping iOS and Android readers.
    let counts = fixture("counts/view_samples.json");
    let sample = counts["cases"]
        .as_array()
        .unwrap()
        .iter()
        .find(|c| c["name"] == "waiting_bot_home_chat_is_counted_in_bot_homes")
        .unwrap();
    let metric = &sample["expected"]["view"]["counts"]["agents_needs_you"];
    assert_eq!(metric["bot_homes"], 1);
    assert_eq!(
        sample["input"]["needs_you"],
        "waiting_bot_home_chat_counts_beside_ordinary_agents"
    );
    for case in cases {
        let name = &case["name"];
        let mut expected = case["expected"].clone();
        if *name == sample["input"]["needs_you"] {
            assert_eq!(expected["badge"], metric["n"]);
            assert_eq!(expected["badge_rows"], metric["keys"]);
            expected["bot_homes"] = metric["bot_homes"].clone();
        }
        let actual = projected(&case["input"]);
        assert_eq!(actual, expected, "{name}: complete result");
        if let Some(marks) = case["known_differences"].as_object() {
            for (lane, mark) in marks {
                let mut wrong = expected.clone();
                wrong
                    .as_object_mut()
                    .unwrap()
                    .extend(mark["replace"].as_object().unwrap().clone());
                assert_ne!(actual, wrong, "{name}: must not match {lane}'s frozen fallback");
            }
        }
    }
}

fn snapshot(sessions: Value, interactions: Value) -> Value {
    json!({"sessions":sessions, "interactions":interactions,
        "mutes":{"sessions":[],"spaces":[],"allowed":[]}, "quiet":[]})
}

#[test]
fn stable_order_uses_oldest_card_then_cardless_dialogs_on_ties() {
    let value = snapshot(
        json!([
            {"machine_id":"m", "session_id":"dialog", "state":"needs_you", "updated_at":"2026-01-01T00:00:00.1Z"},
            {"machine_id":"m", "session_id":"second", "state":"needs_you", "state_since":"2026-01-01T00:00:00Z"},
            {"machine_id":"m", "session_id":"first", "state":"working"}
        ]),
        json!([
            {"machine_id":"m", "session_id":"second", "id":"later", "kind":"question", "created_at":"2026-01-01T00:00:00.100000001Z"},
            {"machine_id":"m", "session_id":"first", "id":"z", "kind":"plan", "created_at":"2026-01-01T00:00:00.100Z"},
            {"machine_id":"m", "session_id":"second", "id":"early", "kind":"permission", "created_at":"2026-01-01T00:00:00.1Z"},
            {"machine_id":"m", "session_id":"first", "id":"a", "kind":"question", "created_at":"2026-01-01T00:00:00.1Z"}
        ]),
    );
    let expected = json!([
        {"id":"agent:m/first", "cards":["z","a"]},
        {"id":"agent:m/second", "cards":["early","later"]},
        {"id":"agent:m/dialog", "cards":[]}
    ]);
    let actual = projected(&value);
    assert_eq!(
        actual,
        json!({"rows":expected,"badge_rows":expected,"badge":3,"header":3})
    );
    let mut wrong = expected;
    wrong[0]["cards"] = json!(["a", "z"]);
    assert_ne!(actual["rows"], wrong, "a wrong card order must fail");
}

#[test]
fn folded_rows_reuse_the_whole_listed_key_for_mutes() {
    for flags in 0..16 {
        let mut value = snapshot(
            json!([
                {"machine_id":"m", "session_id":"agent:p/x", "space_name":"demo"},
                {"machine_id":"n", "session_id":"child", "folded_under":"agent:p/x", "folded_under_machine_id":"m"}
            ]),
            json!([
                {"machine_id":"n", "session_id":"child", "id":"ask", "kind":"question"},
                {"machine_id":"", "session_id":"", "id":"free", "kind":"question"}
            ]),
        );
        let key = "m/agent:p/x";
        value["quiet"] = if flags & 1 != 0 {
            json!([key])
        } else {
            json!(["n/child"])
        };
        if flags & 2 != 0 {
            value["mutes"]["sessions"] = json!([key]);
        }
        if flags & 4 != 0 {
            value["mutes"]["spaces"] = json!(["m/demo"]);
        }
        if flags & 8 != 0 {
            value["mutes"]["allowed"] = json!([key]);
        }
        let rows = json!([{"id":"agent:m/agent:p/x", "cards":["ask"]}, {"id":"card:free", "cards":["free"]}]);
        let muted = flags & 3 != 0 || flags & 12 == 4;
        let badge = if muted { 1 } else { 2 };
        let expected = if muted { json!([rows[1]]) } else { rows.clone() };
        assert_eq!(
            projected(&value),
            json!({"rows":rows,"badge_rows":expected,"badge":badge,"header":badge})
        );
    }
}

#[test]
fn offsets_order_cards_and_dialogs_by_instant_across_leap_day() {
    // The two dialogs straddle UTC midnight by one nanosecond. The third ties the
    // oldest cards via updated_at, so the cards win and keep their input order.
    let input = snapshot(
        json!([
            {"machine_id":"m","session_id":"after","state":"needs_you","state_since":"2024-02-29T18:30:00.000000001-05:30"},
            {"machine_id":"m","session_id":"tie","state":"needs_you","updated_at":"2024-03-01T08:00:00+08:00"},
            {"machine_id":"m","session_id":"cards","state":"working"},
            {"machine_id":"m","session_id":"before","state":"needs_you","state_since":"2024-03-01T07:59:59.999999999+08:00"}
        ]),
        json!([
            {"machine_id":"m","session_id":"cards","id":"later","kind":"plan","created_at":"2024-02-29T18:30:00.000000001-05:30"},
            {"machine_id":"m","session_id":"cards","id":"z","kind":"question","created_at":"2024-03-01T00:00:00Z"},
            {"machine_id":"m","session_id":"cards","id":"a","kind":"question","created_at":"2024-03-01T08:00:00.000+08:00"}
        ]),
    );
    let rows = json!([
        {"id":"agent:m/before","cards":[]},
        {"id":"agent:m/cards","cards":["z","a","later"]},
        {"id":"agent:m/tie","cards":[]},
        {"id":"agent:m/after","cards":[]}
    ]);
    assert_eq!(
        projected(&input),
        json!({"rows":rows,"badge_rows":rows,"badge":4,"header":4})
    );
}

#[test]
fn malformed_times_still_reject_the_snapshot() {
    let input = snapshot(
        json!([{"machine_id":"m","session_id":"s","state":"needs_you"}]),
        json!([{"machine_id":"m","session_id":"s","id":"ix","kind":"plan"}]),
    );
    assert!(serde_json::from_value::<Input>(input.clone()).is_ok());
    for (list, field) in [
        ("sessions", "state_since"),
        ("sessions", "updated_at"),
        ("interactions", "created_at"),
    ] {
        for bad in [
            "2026-13-01T00:00:00Z",
            "2026-01-01T00:00:00+25:00",
            "2026-01-01T00:00:00",
            "not a date",
        ] {
            let mut value = input.clone();
            value[list][0][field] = json!(bad);
            assert!(
                serde_json::from_value::<Input>(value).is_err(),
                "accepted {field}: {bad}"
            );
        }
    }
}

#[test]
fn a_folded_dialog_but_not_a_supervised_screen_can_make_a_held_row_count() {
    let mut value = snapshot(
        json!([
            {"machine_id":"m", "session_id":"child", "state":"needs_you", "folded_under":"side"},
            {"machine_id":"m", "session_id":"side", "state":"working", "folded_under":"home", "folded_under_machine_id":"other", "folded_as":"side"},
            {"machine_id":"other", "session_id":"home", "bot":{"home":true}, "state":"working"}
        ]),
        json!([
            {"id":"held", "machine_id":"m", "session_id":"side", "kind":"question", "delegating":true},
            {"id":"terminal", "machine_id":"m", "session_id":"child", "kind":"screen", "delegating":true}
        ]),
    );
    let rows = json!([{"id":"agent:other/home", "cards":["held"]}]);
    assert_eq!(
        projected(&value),
        json!({"rows":rows,"badge_rows":[],"badge":0,"header":0})
    );
    value["interactions"].as_array_mut().unwrap().pop();
    assert_eq!(
        projected(&value),
        json!({"rows":rows,"badge_rows":rows,"badge":1,"header":1,"bot_homes":1})
    );
    value["mutes"]["sessions"] = json!(["other/home"]);
    value["mutes"]["allowed"] = json!(["other/home"]);
    assert_eq!(
        projected(&value),
        json!({"rows":rows,"badge_rows":[],"badge":0,"header":0})
    );
}

#[test]
fn only_standing_owner_cards_contribute_and_hidden_children_do_not_leak() {
    let value = snapshot(
        json!([
            {"machine_id":"m", "session_id":"parent", "state":"idle", "children":{"needs_you":1}},
            {"machine_id":"m", "session_id":"child", "folded_under":"parent", "state":"needs_you", "hidden_by_directory":true}
        ]),
        json!([
            {"machine_id":"m", "session_id":"child", "id":"hidden", "kind":"plan"},
            {"machine_id":"m", "session_id":"parent", "id":"copy", "mirror_of":"another", "kind":"question"},
            {"machine_id":"m", "session_id":"absent", "id":"missing", "kind":"question"},
            {"machine_id":"m", "session_id":"", "id":"held", "kind":"question", "delegating":true},
            {"machine_id":"m", "session_id":"", "id":"supervised", "kind":"plan", "delegating":true}
        ]),
    );
    assert_eq!(
        projected(&value),
        json!({"rows":[{"id":"card:held","cards":["held"]}], "badge_rows":[], "badge":0, "header":0})
    );
}

#[test]
fn display_only_requests_neither_ring_nor_consume_an_independent_dialog() {
    let mut value = snapshot(
        json!([{"machine_id":"m", "session_id":"s", "state":"working"}]),
        json!([
            {"machine_id":"m", "session_id":"s", "id":"queued", "kind":"question", "answer_delivery":"queued"},
            {"machine_id":"m", "session_id":"s", "id":"uncertain", "kind":"question", "answer_delivery":"unconfirmed"},
            {"machine_id":"m", "session_id":"s", "id":"no-source", "kind":"question", "question_source_unavailable":true},
            {"machine_id":"m", "session_id":"s", "id":"unknown", "kind":"question", "answer_delivery":"future_delivery"},
            {"machine_id":"m", "session_id":"", "id":"alone", "kind":"question", "answer_delivery":"queued"}
        ]),
    );
    assert_eq!(
        projected(&value),
        json!({"rows":[],"badge_rows":[],"badge":0,"header":0})
    );
    value["sessions"][0]["state"] = json!("needs_you");
    let dialog = json!([{"id":"agent:m/s","cards":[]}]);
    assert_eq!(
        projected(&value),
        json!({"rows":dialog,"badge_rows":dialog,"badge":1,"header":1})
    );
    for delivery in ["", "input_draft", "dialog_open", "codex_answer_gone"] {
        value["interactions"][0]["answer_delivery"] = json!(delivery);
        let rows = json!([{"id":"agent:m/s","cards":["queued"]}]);
        assert_eq!(
            projected(&value),
            json!({"rows":rows,"badge_rows":rows,"badge":1,"header":1}),
            "{delivery}"
        );
    }
}

// Compare every combination of two sessions' dialogs, card ownership and row policies with
// the independent five-phase view. That fallback works per machine, so generate local folds only.
#[test]
fn counted_sessions_agree_with_agent_views_across_bounded_snapshots() {
    for flags in 0_u16..1024 {
        let mut value = snapshot(
            json!([
                {"machine_id":"m", "session_id":"p", "state":if flags & 1 != 0 { "needs_you" } else { "idle" },
                 "space_name":"team", "bot":{"home":true}},
                {"machine_id":"m", "session_id":"c", "state":if flags & 2 != 0 { "needs_you" } else { "working" },
                 "folded_under":if flags & 4 != 0 { "p" } else { "" }, "hidden_by_directory":flags & 8 != 0}
            ]),
            json!([]),
        );
        if flags & 16 != 0 {
            value["mutes"]["spaces"] = json!(["m/team"]);
        }
        if flags & 32 != 0 {
            value["quiet"] = json!(["m/c"]);
        }
        for (session, mode) in [("p", (flags >> 6) & 3), ("c", flags >> 8)] {
            if mode != 0 {
                value["interactions"].as_array_mut().unwrap().push(json!({
                    "machine_id":"m", "session_id":session, "id":session,
                    "kind":if mode == 3 { "screen" } else { "question" }, "delegating":mode > 1
                }));
            }
        }
        let views = legacy_views(&serde_json::from_value(value.clone()).unwrap());
        let counted: BTreeSet<_> = views
            .iter()
            .filter(|v| v.view.counted == Some(true))
            .map(|v| format!("agent:{}", v.id))
            .collect();
        let actual = project(&serde_json::from_value(value).unwrap()).unwrap();
        let subset: Vec<_> = actual
            .rows
            .iter()
            .filter(|r| counted.contains(&r.id))
            .cloned()
            .collect();
        assert_eq!(actual.badge_rows, subset, "flags: {flags}");
        assert_eq!(actual.badge_rows.len(), counted.len(), "flags: {flags}");
        assert_eq!((actual.header, actual.badge), (counted.len(), counted.len()));
        assert_eq!(actual.bot_homes, usize::from(counted.contains("agent:m/p")));
    }
}

#[test]
fn malformed_snapshots_are_not_empty_counts() {
    let empty = snapshot(json!([]), json!([]));
    assert_eq!(
        projected(&empty),
        json!({"rows":[],"badge_rows":[],"badge":0,"header":0})
    );
    let session = json!({"machine_id":"m","session_id":"s"});
    for value in [
        json!({}),
        json!([]),
        json!({"sessions":[], "interactions":[], "quiet":[]}),
        snapshot(json!([{}]), json!([])),
        snapshot(json!([session, session]), json!([])),
        snapshot(
            json!([{"machine_id":"m","session_id":"s","view":{"phase":"idle","rank":40}}]),
            json!([]),
        ),
        snapshot(
            json!([]),
            json!([{"id":"x","kind":"plan","machine_id":"m","session_id":" "}]),
        ),
        snapshot(
            json!([{"machine_id":"m","session_id":" ","state":"needs_you"}]),
            json!([]),
        ),
        snapshot(
            json!([{"machine_id":"m","session_id":"s","state_since":"2026-02-29T00:00:00Z"}]),
            json!([]),
        ),
        snapshot(
            json!([{"machine_id":"m","session_id":"s","folded_under":"s"}]),
            json!([]),
        ),
        snapshot(
            json!([]),
            json!([{"id":"","kind":"question","machine_id":"m","session_id":""}]),
        ),
        snapshot(
            json!([]),
            json!([{"id":"x","kind":"question","machine_id":"m","session_id":"","delegating":1}]),
        ),
        snapshot(
            json!([]),
            json!([{"id":"x","kind":"question","machine_id":"m","session_id":"","answer_delivery":true}]),
        ),
        snapshot(
            json!([]),
            json!([{"id":"x","kind":"question","machine_id":"m","session_id":"","question_source_unavailable":"false"}]),
        ),
    ] {
        if let Ok(input) = serde_json::from_value::<Input>(value.clone()) {
            assert!(project(&input).is_err(), "accepted {value}");
        }
    }
    assert!(serde_json::from_str::<Input>("not JSON").is_err());
}
