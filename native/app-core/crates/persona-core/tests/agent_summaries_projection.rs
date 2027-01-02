//! The shared snapshots and bounded invariants. The optional trace feeds requests only
//! (never case names, expected results or native answers) to the existing Go and Web readers.

use std::collections::BTreeSet;

#[cfg(feature = "agent-bots")]
use persona_core::agent_bots;
use persona_core::attention;
use serde_json::{Value, json};

const MANIFEST: &str = include_str!("../../../tests/agent_summaries_manifest.json");

fn manifest(suite: &str, cases: &[Value], count: usize) {
    let names: Vec<_> = cases.iter().map(|c| c["name"].as_str().unwrap()).collect();
    let expected: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(expected.as_object().unwrap().len(), 4);
    assert_eq!(names.len(), count);
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
    assert_eq!(json!(names), expected[suite]);
}

fn checked(domain: &str, input: &Value, output: String) -> Value {
    if std::env::var_os("PERSONA_AGENT_SUMMARIES_TRACE").is_some() {
        println!("{domain}-input: {input}");
    }
    serde_json::from_str(&output).unwrap()
}

#[cfg(feature = "agent-bots")]
fn bots(input: &Value) -> Value {
    let result = checked(
        "agent_bots",
        input,
        agent_bots::project_json(&input.to_string()).unwrap(),
    );
    let request = serde_json::from_value(input.clone()).unwrap();
    assert_eq!(
        result,
        serde_json::to_value(agent_bots::project(&request).unwrap()).unwrap()
    );
    result
}

fn summary(input: &Value) -> Value {
    let result = checked("attention", input, attention::project_json(&input.to_string()).unwrap());
    let request = serde_json::from_value(input.clone()).unwrap();
    assert_eq!(
        result,
        serde_json::to_value(attention::project(&request).unwrap()).unwrap()
    );
    let items = result["items"].as_array().unwrap();
    assert_eq!(
        result["needs_you"],
        items.len() + result["more"].as_u64().unwrap() as usize
    );
    assert!(items.len() <= input["cap"].as_u64().unwrap_or(20) as usize);
    let mut ids = BTreeSet::new();
    for item in items {
        assert!(ids.insert((
            item["machine_id"].as_str().unwrap(),
            item["session_id"].as_str().unwrap()
        )));
        assert!(item["muted"] == false || item["notify"] == false);
    }
    result
}

#[test]
#[cfg(feature = "agent-bots")]
fn shared_bot_rows_order_and_chats() {
    let rows = include_str!("../../../../../spec/fixtures/agent-bots/rows.json");
    let order = include_str!("../../../../../spec/fixtures/agent-bots/order.json");
    let chats = include_str!("../../../../../spec/fixtures/agent-bots/chats.json");
    for (op, raw, count) in [("row", rows, 8), ("order", order, 2), ("chats", chats, 3)] {
        let cases: Vec<Value> = serde_json::from_str(raw).unwrap();
        manifest(op, &cases, count);
        for c in cases {
            let (mut input, expected) = match op {
                "row" => (json!({"computer":c["computer"],"roster":c["roster"]}), c["row"].clone()),
                "order" => (
                    json!({"rows":c["rows"],"pins":c["pins"]}),
                    json!({"order":c["order"],"needsYou":c["needsYou"]}),
                ),
                // chatService registers its bots on this machine; the node reply does not identify it.
                _ => (
                    json!({"machineId":"studio","node":c["node"],"mayCreate":c["mayCreate"]}),
                    c["response"].clone(),
                ),
            };
            input["operation"] = json!(op);
            assert_eq!(bots(&input), expected, "{}", c["name"]);
            input["expected"] = expected;
            assert!(agent_bots::project_json(&input.to_string()).is_err());
        }
    }
}

#[test]
fn shared_attention() {
    let doc: Value = serde_json::from_str(include_str!("../../../../../spec/fixtures/attention/cases.json")).unwrap();
    let cases = doc["cases"].as_array().unwrap();
    assert_eq!(doc["version"], 1);
    manifest("attention", cases, 6);
    for c in cases {
        assert_eq!(summary(&c["input"]), c["expected"], "{}", c["name"]);
        assert!(attention::project_json(&c.to_string()).is_err());
    }
}

#[cfg(feature = "agent-bots")]
#[test]
fn held_chat_capability_is_not_current_availability() {
    // HeldBots keeps the last advertised capability when the machine goes away. A chat
    // awaiting approval (state=blocked) is not a folder block (blocked=true).
    for (reachable, blocked, available) in [
        (true, false, true),
        (false, false, false),
        (true, true, false),
        (false, true, false),
    ] {
        for chats in [false, true] {
            let row = bots(&json!({"operation":"row",
                "computer":{"id":"studio","reachable":reachable,"chats":chats},
                "roster":{"bot_id":"bot-1","name":"Helper","state":"blocked","blocked":blocked,
                    "home_session_id":"home"}}));
            assert_eq!(
                row["bot"].get("chatsAvailable"),
                (chats && available).then_some(&Value::Bool(true)),
                "reachable={reachable}, blocked={blocked}, chats={chats}"
            );
            assert_eq!(
                row["bot"]["status"],
                if reachable { "needs_you" } else { "unavailable" }
            );
            assert_eq!(row["canSend"], false, "sending still requires a folder");
        }
    }
}

#[cfg(feature = "agent-bots")]
#[test]
fn status_precedence_send_and_optional_fields_are_independent() {
    for state in ["idle", "working", "blocked", "future"] {
        for flags in 0..64 {
            let [reachable, home, paused, asked, folder, blocked] = [1, 2, 4, 8, 16, 32].map(|bit| flags & bit != 0);
            let n = if asked { 2 } else { 0 };
            let row = bots(
                &json!({"operation":"row", "computer":{"id":"studio","reachable":reachable},
                "roster":{"bot_id":"bot-1","name":"  ","state":state,"paused":paused,"blocked":blocked,
                "home_session_id":if home {"home"} else {""},"folder":if folder {"workspace"} else {""},
                "needs_you":n,"ask":"Which **one**?","last_said":" NO_REPLY\n"}}),
            );
            let b = &row["bot"];
            assert_eq!(
                b["status"],
                match (reachable && home, asked, state, paused) {
                    (false, ..) => "unavailable",
                    (_, true, ..) | (_, _, "blocked", _) => "needs_you",
                    (_, _, "working", _) => "working",
                    (_, _, _, true) => "paused",
                    _ => "idle",
                }
            );
            assert_eq!(b["needsYou"], n);
            assert_eq!(b.get("ask").and_then(Value::as_str), asked.then_some("Which one?"));
            assert_eq!(b.get("blocked").is_some(), blocked);
            assert!(row.get("previewText").is_none());
            assert_eq!(row["title"], "bot-1");
            assert_eq!(row["canSend"], reachable && folder && !blocked);
        }
    }
    let long = "🦀".repeat(201);
    for (words, expected) in [
        ("Merged **#12** and `main` is\ngreen.", "Merged #12 and main is green."),
        ("**Done: the first half of a cut", "Done: the first half of a cut"),
        ("| Task | Mode | --- | --- | run | `a|b` |", "Task · Mode · run · a|b"),
        (
            "<details>Open <script>hidden</script> &amp; ready</details>",
            "Open & ready",
        ),
        (long.as_str(), &format!("{}…", "🦀".repeat(200))),
    ] {
        let row = bots(&json!({"operation":"row", "computer":{"id":"studio","reachable":true},
            "roster":{"bot_id":"bot-1","name":long,"last_said":words,"specialty":words}}));
        assert_eq!(row["title"], "🦀".repeat(50));
        assert_eq!(row["previewText"], expected);
        assert_eq!(row["bot"]["purpose"], expected);
    }
}

#[cfg(feature = "agent-bots")]
#[test]
fn order_is_independent_of_input_order_and_chat_creation_requires_both_grants() {
    for flags in 0..16 {
        let [a, b, pin_a, pin_b] = [1, 2, 4, 8].map(|bit| flags & bit != 0);
        let pins: Vec<_> = [pin_a.then_some("a"), pin_b.then_some("b"), Some("missing")]
            .into_iter()
            .flatten()
            .collect();
        for rank in [1, 2, 3] {
            let mut rows = [
                json!({"id":"a","status":if a {"needs_you"} else {"future"},"rankTimeMs":rank}),
                json!({"id":"b","status":if b {"needs_you"} else {"working"},"rankTimeMs":2}),
            ];
            let first = if a != b {
                a
            } else if pin_a != pin_b {
                pin_a
            } else {
                rank >= 2
            };
            let ids = if first { ["a", "b"] } else { ["b", "a"] };
            for _ in 0..2 {
                let result = bots(&json!({"operation":"order","rows":rows,"pins":pins}));
                assert_eq!(result, json!({"order":ids,"needsYou":u8::from(a)+u8::from(b)}));
                rows.reverse();
            }
        }
    }
    for flags in 0..4 {
        let chats: Vec<_> = (0..201)
            .map(|n| json!({"chat_id":format!("c{n}"),"empty":true}))
            .collect();
        let result = bots(
            &json!({"operation":"chats","machineId":"studio","mayCreate":flags & 1 != 0,
            "node":{"bot_id":"bot-1","can_create":flags & 2 != 0, "chats":chats}}),
        );
        assert_eq!(result["canCreate"], flags == 3);
        assert_eq!(result["chats"].as_array().unwrap().len(), 200);
        assert_eq!(result["chats"][199], json!({"chatId":"c199"}));
    }
}

fn snapshot() -> Value {
    json!({"sessions":[{"machine_id":"m","session_id":"s","space_name":"p","state":"needs_you",
        "updated_at":"2026-01-02T01:00:00Z"}], "interactions":[], "mutes":{"sessions":[],"spaces":[]}})
}

const GO_ZERO_TIMES: [&str; 3] = [
    "0001-01-01T00:00:00Z",
    "0001-01-01T00:00:00+00:00",
    "0001-01-01T08:00:00+08:00",
];

#[test]
fn unknown_link_times_use_session_fallback_or_an_undated_card() {
    // The endpoints of Go's UnixNano range and one nanosecond on either side.
    for (raw, rendered) in GO_ZERO_TIMES.into_iter().map(|t| (t, None)).chain([
        ("1677-09-21T00:12:43.145224191Z", None),
        ("1677-09-21T00:12:43.145224192Z", Some("1677-09-21T00:12:43Z")),
        ("1970-01-01T00:00:00Z", None),
        ("2262-04-11T23:47:16.854775807Z", Some("2262-04-11T23:47:16Z")),
        ("2262-04-11T23:47:16.854775808Z", None),
    ]) {
        let mut input = snapshot();
        input["sessions"][0]["state_since"] = json!(raw);
        let result = summary(&input);
        assert_eq!(
            result["items"][0]["since"],
            rendered.unwrap_or("2026-01-02T01:00:00Z"),
            "{raw}"
        );

        input["interactions"] = json!([{"machine_id":"m","session_id":"s","id":"ix","kind":"plan","created_at":raw}]);
        input["sessions"].as_array_mut().unwrap().extend([
            json!({"machine_id":"m","session_id":"a","state":"needs_you"}),
            json!({"machine_id":"m","session_id":"z","state":"needs_you","updated_at":"1969-12-31T23:59:59Z"}),
        ]);
        let result = summary(&input);
        // Unknown ties the undated screen, ahead of a real negative timestamp. A card
        // must not borrow updated_at, or it would precede the undated screen too.
        let at = match rendered {
            None => 1,
            Some("1677-09-21T00:12:43Z") => 2,
            Some(_) => 0,
        };
        let item = &result["items"][at];
        assert_eq!(item["interaction_id"], "ix", "{raw}");
        assert_eq!(item.get("since").and_then(Value::as_str), rendered, "{raw}");
    }
}

#[test]
fn missing_and_explicit_go_zero_cards_tie_by_id_before_link_rendering() {
    // fillLink sorts time.Time before wireTime. An omitted created_at decodes as Go zero,
    // so it cannot outrank the same instant written explicitly with a smaller card ID.
    for zero in GO_ZERO_TIMES {
        let mut input = snapshot();
        input["interactions"] = json!([
            {"machine_id":"m","session_id":"s","id":"z","kind":"question"},
            {"machine_id":"m","session_id":"s","id":"a","kind":"permission","created_at":zero},
        ]);
        for _ in 0..2 {
            let result = summary(&input);
            let item = &result["items"][0];
            assert_eq!(item["interaction_id"], "a", "{zero}");
            assert_eq!(item["kind"], "permission");
            assert!(item.get("since").is_none());
            input["interactions"].as_array_mut().unwrap().reverse();
        }
    }
}

#[test]
fn needs_you_is_a_row_fact_and_a_handed_form_can_notify_without_standing() {
    for mode in [
        "listed",
        "assistant",
        "quiet",
        "hidden_by_directory",
        "session_hidden",
        "hidden_in_agents",
        "working",
        "future",
    ] {
        for flags in 0..8 {
            let [session, allowed, space] = [1, 2, 4].map(|bit| flags & bit != 0);
            let muted = session || space && !allowed;
            for (kind, delegated, row, handed, show) in [
                ("", false, true, false, false),
                ("question", true, true, false, true),
                ("permission", true, false, false, false),
                ("permission", false, true, true, true),
                ("screen", false, true, true, true),
                ("elicitation", false, true, true, false),
            ] {
                let mut input = snapshot();
                match mode {
                    "listed" => (),
                    "working" | "future" => input["sessions"][0]["state"] = json!(mode),
                    _ => input["sessions"][0][mode] = json!(true),
                }
                for (on, field, value) in [
                    (session, "sessions", "m/s"),
                    (allowed, "allowed", "m/s"),
                    (space, "spaces", "m/p"),
                ] {
                    if on {
                        input["mutes"][field] = json!([value]);
                    }
                }
                if !kind.is_empty() {
                    input["interactions"] = json!([{"machine_id":"m","session_id":"s","id":"a","kind":kind,
                        "delegating":delegated,"created_at":"2026-01-03T01:00:00Z"}]);
                }
                let result = summary(&input);
                if mode != "listed" || !row {
                    assert_eq!(result, json!({"needs_you":0,"more":0,"items":[]}));
                    continue;
                }
                let item = &result["items"][0];
                assert_eq!(result["needs_you"], 1);
                assert_eq!(item["muted"], muted);
                assert_eq!(item["notify"], !muted && handed);
                assert_eq!(item["kind"], if show { kind } else { "screen" });
                assert_eq!(item.get("interaction_id").is_some(), show);
                assert_eq!(
                    item["since"],
                    if show {
                        "2026-01-03T01:00:00Z"
                    } else {
                        "2026-01-02T01:00:00Z"
                    }
                );
            }
        }
    }
}

#[test]
fn representative_and_cap_keep_the_full_precision_order() {
    let mut input = snapshot();
    let mut cards = [
        json!({"id":"a","kind":"plan","created_at":"2026-01-01T00:00:00.999999999Z"}),
        json!({"id":"z","kind":"permission","created_at":"2026-01-01T08:00:00.999999999+08:00"}),
        json!({"id":"b","kind":"question","created_at":"2025-12-31T23:59:59Z","delegating":true}),
    ];
    for c in &mut cards {
        c["machine_id"] = json!("m");
        c["session_id"] = json!("s");
    }
    input["sessions"] = json!([
        input["sessions"][0],
        {"machine_id":"a","session_id":"s/1 #é","state":"needs_you","state_since":"2026-01-01T00:00:00.999999998Z"},
        {"machine_id":"z","session_id":"s","state":"needs_you","state_since":"2026-01-01T00:00:00.999999998Z"}
    ]);
    for _ in 0..3 {
        for _ in 0..2 {
            input["interactions"] = json!(cards);
            let result = summary(&input);
            assert_eq!(result["items"][0]["interaction_id"], "a");
            assert_eq!(result["items"][0]["since"], "2026-01-01T00:00:00Z");
            assert_eq!(result["items"][1]["route"], "/s/a/s%2F1%20%23%C3%A9");
            assert_eq!(result["items"][2]["machine_id"], "z");
            cards.reverse();
        }
        cards.rotate_left(1);
    }
    let mut input = snapshot();
    input["sessions"] = json!(
        (0..23)
            .rev()
            .map(|n| json!({"machine_id":"m","session_id":format!("s{n:02}"),"state":"needs_you"}))
            .collect::<Vec<_>>()
    );
    let result = summary(&input);
    assert_eq!(result["needs_you"], 23);
    assert_eq!(result["more"], 3);
    assert_eq!(result["items"][19]["session_id"], "s19");
    assert!(result["items"][0].get("since").is_none());
    for cap in [0, 1, 19, 20, 23, 24] {
        input["cap"] = json!(cap);
        let page = summary(&input);
        assert_eq!(page["needs_you"], 23);
        assert_eq!(page["more"], 23usize.saturating_sub(cap));
        for (index, item) in page["items"].as_array().unwrap().iter().enumerate() {
            assert_eq!(item["session_id"], format!("s{index:02}"));
        }
    }
}

#[test]
fn display_copies_are_never_handed_cards() {
    for flag in [
        json!({"mirror_of":"orig"}),
        json!({"answer_delivery":"queued"}),
        json!({"answer_delivery":"future"}),
        json!({"question_source_unavailable":true}),
    ] {
        let mut input = snapshot();
        let mut card = json!({"machine_id":"m","session_id":"s","kind":"question","id":"copy"});
        card.as_object_mut().unwrap().extend(flag.as_object().unwrap().clone());
        input["interactions"] = json!([card]);
        let item = &summary(&input)["items"][0];
        assert_eq!(item["kind"], "screen");
        assert_eq!(item["notify"], false);
        assert!(item.get("interaction_id").is_none());
    }
}

#[test]
fn future_card_kinds_round_trip_without_inventing_a_known_action() {
    for flag in ["visible", "mirror", "delegating", "working"] {
        let mut input = snapshot();
        let mut card =
            json!({"id":"ix","machine_id":"m","session_id":"s","kind":"future","created_at":"2026-01-01T00:00:00Z"});
        match flag {
            "mirror" => card["mirror_of"] = json!("original"),
            "delegating" => card["delegating"] = json!(true),
            "working" => input["sessions"][0]["state"] = json!("working"),
            _ => (),
        }
        input["interactions"] = json!([card]);
        let result = summary(&input);
        match flag {
            "visible" => {
                assert_eq!(result["items"][0]["kind"], "future");
                assert_eq!(result["items"][0]["interaction_id"], "ix");
                assert_eq!(result["items"][0]["notify"], true);
            }
            "mirror" => {
                assert_eq!(result["items"][0]["kind"], "screen");
                assert_eq!(result["items"][0]["notify"], false);
            }
            _ => assert_eq!(result["needs_you"], 0),
        }
    }
}

#[test]
fn attention_keeps_full_rank_and_mute_precedence_across_the_index_threshold() {
    for count in [1, 16, 17, 41] {
        let sessions: Vec<_> = (0..count)
            .rev()
            .map(|i| {
                json!({
                    "machine_id":"m","session_id":format!("s/{i:02}"),"space_name":"room","state":"needs_you"
                })
            })
            .collect();
        let cards: Vec<_> = (0..count)
            .map(|i| {
                json!({
                    "machine_id":"m","session_id":format!("s/{i:02}"),"id":format!("c{i}"),"kind":"question",
                    "created_at":"2026-01-01T00:00:00.001Z"
                })
            })
            .collect();
        let mut input = json!({"sessions":sessions, "interactions":cards,
            "mutes":{"spaces":["m/room"],"sessions":["m/s/00"],"allowed":["m/s/00","m/s/01"]}});
        for cap in [0, 1, 3, count] {
            input["cap"] = json!(cap);
            let result = summary(&input);
            assert_eq!(result["needs_you"], count);
            assert_eq!(result["more"], count - cap.min(count));
            for (i, item) in result["items"].as_array().unwrap().iter().enumerate() {
                assert_eq!(item["route"], format!("/s/m/s%2F{i:02}"));
                assert_eq!(item["interaction_id"], format!("c{i}"));
                assert_eq!(item["muted"], i != 1);
                assert_eq!(item["notify"], i == 1);
            }
        }
        input["cap"] = json!(0);
        input["interactions"][count - 1]["id"] = json!(if count == 1 { " " } else { "c0" });
        assert_eq!(
            attention::project_json(&input.to_string()).unwrap_err(),
            "attention: invalid interaction"
        );
    }
}

#[cfg(feature = "agent-bots")]
#[test]
fn chat_preview_cuts_by_scalar_but_validates_beyond_the_visible_slice() {
    let mut chats: Vec<_> = (0..201)
        .map(|i| json!({"chat_id":format!("c{i}"),"title":"Plain title 2"}))
        .collect();
    chats[1]["title"] = json!(format!("{} é", "🦀".repeat(200)));
    chats[2]["title"] = json!(" **Review**   the\n  next step ");
    chats[3]["title"] = json!("NO_REPLY");
    let mut input =
        json!({"operation":"chats", "machineId":"m", "mayCreate":true, "node":{"bot_id":"b","chats":chats}});
    let result = bots(&input);
    let visible = result["chats"].as_array().unwrap();
    assert_eq!(visible.len(), 200);
    assert_eq!(visible[0]["title"], "Plain title 2");
    assert_eq!(visible[1]["title"], format!("{}…", "🦀".repeat(200)));
    assert_eq!(visible[2]["title"], "Review the next step");
    assert!(visible[3].get("title").is_none());
    input["node"]["chats"][200]["chat_id"] = json!("c0");
    assert_eq!(
        agent_bots::project_json(&input.to_string()).unwrap_err(),
        "agent_bots: invalid chat identity"
    );
}

#[test]
fn malformed_records_do_not_become_empty_summaries() {
    let mut input = snapshot();
    let session = input["sessions"][0].clone();
    let card = json!({"machine_id":"m","session_id":"s","kind":"question","id":"x"});
    for (field, value) in [
        ("sessions", json!([session, session])),
        ("sessions", json!([[]])),
        ("sessions", json!([{}])),
        ("interactions", json!([card, card])),
        ("interactions", json!([["x"]])),
        ("mutes", json!([])),
        ("cap", json!(-1)),
        ("expected", json!({})),
    ] {
        let mut bad = input.clone();
        bad[field] = value;
        assert!(attention::project_json(&bad.to_string()).is_err(), "{bad}");
    }
    input["interactions"] = json!([card]);
    for (field, value) in [
        ("kind", json!(" ")),
        ("kind", json!("")),
        ("kind", json!({"question":null})),
        ("created_at", json!("yesterday")),
        ("id", json!("")),
    ] {
        let mut bad = input.clone();
        bad["interactions"][0][field] = value;
        assert!(attention::project_json(&bad.to_string()).is_err());
    }
    #[cfg(feature = "agent-bots")]
    for bad in [
        json!({"operation":"row","computer":[],"roster":{}}),
        json!({"operation":"row","computer":{"id":"m","reachable":true},"roster":{"bot_id":"x","name":"bot","needs_you":-1}}),
        json!({"operation":"order","rows":[{"id":"x","status":{"needs_you":null},"rankTimeMs":0}],"pins":[]}),
        json!({"operation":"order","rows":[{"id":"x","status":"idle","rankTimeMs":1},{"id":"x","status":"idle","rankTimeMs":2}],"pins":[]}),
        json!({"operation":"chats","machineId":"m","node":{"bot_id":"x","chats":[]}}),
        json!({"operation":"chats","machineId":"m","mayCreate":true,"node":{"bot_id":"x","chats":[{"chat_id":""}]}}),
    ] {
        assert!(agent_bots::project_json(&bad.to_string()).is_err(), "{bad}");
    }
}
