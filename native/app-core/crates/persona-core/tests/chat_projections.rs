//! Host contracts. Read the unchanged fixtures; never pass a case name or answer into the reducer.

use persona_core::{bot_sessions, chat_export, needs_you, passed_up_cards};
use serde_json::{Value, json};
use std::collections::BTreeSet;

type Reader = fn(&str) -> Result<String, &'static str>;
const EXPORT: &str = include_str!("../../../../../spec/fixtures/chat-export/cases.json");
const BOT: &str = include_str!("../../../../../spec/fixtures/bot-sessions/cases.json");
const CARDS: &str = include_str!("../../../../../spec/fixtures/passed-up-cards/cases.json");

fn project(reader: Reader, input: &Value) -> Value {
    serde_json::from_str(&reader(&input.to_string()).unwrap()).unwrap()
}

fn export_input(doc: &Value, row: &Value) -> Value {
    json!({"meta": doc["meta"], "words": doc["words"], "time":"utc", "items":row["items"],
        "work":row["work"], "partial":row["partial"]})
}

#[test]
fn all_48_complete_projections_in_manifest_order() {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/chat_projections_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    for (kind, data, count, reader) in [
        ("bot_sessions", BOT, 30, bot_sessions::project_json as Reader),
        ("passed_up_cards", CARDS, 13, passed_up_cards::project_json),
        ("chat_export", EXPORT, 5, chat_export::project_json),
    ] {
        let doc: Value = serde_json::from_str(data).unwrap();
        let cases = doc["cases"].as_array().unwrap();
        let names: Vec<_> = cases.iter().map(|c| c["name"].as_str().unwrap()).collect();
        assert_eq!(names.len(), count);
        assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(json!(names), manifest[kind]);
        assert_ne!(json!(names.iter().rev().collect::<Vec<_>>()), manifest[kind]);
        if kind != "chat_export" {
            assert_eq!(doc["version"], 1);
        }
        for case in cases {
            let (input, want) = if kind == "chat_export" {
                (export_input(&doc, case), &case["markdown"])
            } else {
                (case["input"].clone(), &case["expected"])
            };
            let got = project(reader, &input);
            assert_eq!(&got, want, "{}", case["name"]);
            assert!(reader(&case.to_string()).is_err());
        }
    }
}

#[test]
fn finished_rows_separate_receipt_card_reminder_and_question() {
    let updated = "2026-01-02T03:04:05Z";
    for bot in [
        Value::Null,
        json!({"id":"b", "name":"", "home":true}),
        json!({"id":"b", "name":"B", "home":false}),
    ] {
        for (receipt, read) in [
            ("", false),
            ("2026-01-02T03:04:02.999999999Z", false),
            ("2026-01-02T11:04:03+08:00", true),
        ] {
            for mask in 0..128 {
                let flag = |bit| mask & (1 << bit) != 0;
                let (pending, manual, archived, runtime, turn, preset, read_asks) =
                    (flag(0), flag(1), flag(2), flag(3), flag(4), flag(5), flag(6));
                let row = json!({"status":"done", "state":"working", "bot":bot, "updated_at":updated, "last_text":"Proceed?",
                    "source_kind":if runtime {"runtime"} else {"other"}, "runtime_read_turn":if turn {"turn"} else {""},
                    "pending_interactions":u8::from(pending), "runtime_marked_unread": manual, "archived":archived,
                    "asks_read":read_asks, "asks":if preset {"Which?"} else {""}, "awaits_reply":true, "unseen_result":true});
                let input = json!({"row":row, "seen_at":receipt});
                let plain = bot.is_null();
                let unseen = !archived && plain && !read;
                let unread = unseen || !archived && runtime && manual && turn;
                let asks = if !plain {
                    ""
                } else if preset {
                    "Which?"
                } else if read_asks {
                    ""
                } else {
                    "Proceed?"
                };
                assert_eq!(
                    project(bot_sessions::project_json, &input),
                    json!({
                        "state":if pending {"needs_you"} else if unread {"unread"} else {"idle"},
                        "awaits_reply":!pending && !asks.is_empty(), "asks":asks, "unseen_result":pending && unseen, "bot":bot
                    }),
                    "{input}"
                );
            }
        }
    }
}

#[test]
fn closing_prose_work_and_quiet_receipts() {
    let one = |row: Value| project(bot_sessions::project_json, &json!({"row":row,"seen_at":""}));
    for (text, ask) in [
        (
            "Done. **Should I merge `topic` now?** Anything else?",
            "Should I merge topic now?",
        ),
        ("## Ready?\n> Continue?\n`retry?`\n~~~\nContinue?\n~~~", ""),
        (
            "Please confirm the date. Reply with a number.",
            "Please confirm the date.",
        ),
        ("Select one? One. Two. Three.", ""),
        ("Choose? …", ""),
        ("要不要返工，由负责人决定。", ""),
        ("要不要由负责人决定", "要不要由负责人决定"),
        ("確認してください。", "確認してください。"),
        ("他に何かありますか？", ""),
        ("Ship? <closeout status=\"done\"></closeout>", ""),
        ("Ship? `<closeout status=\"done\"></closeout>`", "Ship?"),
        ("Ship? <closeout status=\"done\">waiting: user</closeout>", "Ship?"),
    ] {
        let result = one(json!({"status":"idle", "last_text":text}));
        assert_eq!(result["asks"], ask, "{text}");
        assert_eq!(result["awaits_reply"], !ask.is_empty());
    }
    let empty_mark = one(json!({"status":"done", "bot":{}, "last_text":"Proceed?"}));
    assert_eq!(
        empty_mark,
        json!({"state":"unread", "awaits_reply":true, "asks":"Proceed?",
        "unseen_result":false, "bot":{"id":"", "name":"", "home":false}})
    );
    let mut row = json!({"status":"done", "quiet_end":true, "said_at":"2026-04-10T00:00:02Z",
        "work":{"phase":"blocked","on":"user"}});
    assert_eq!(one(row.clone())["state"], "unread");
    row["runtime_read_at"] = json!("2026-04-10T00:00:00Z");
    assert_eq!(one(row.clone())["state"], "idle");
    assert_eq!(one(row.clone())["awaits_reply"], true);
    row["work"]["deferred"] = json!(true);
    assert_eq!(one(row)["awaits_reply"], false);
}

#[test]
fn plain_and_marked_questions_preserve_clipping_and_closeout() {
    for prefix in ["", "  - ", " 1) ", "\t## Heading\n", "```\nSkip?\n```\n", "> Ignore?\n"] {
        for length in [1, 118, 119, 120, 121] {
            let word = "é".repeat(length);
            let line = format!("{prefix}**{word}**? Anything else?");
            let input = json!({"row":{"status":"idle", "last_text":line},"seen_at":""});
            let expected = if length >= 120 {
                format!("{}…", "é".repeat(120))
            } else {
                format!("{word}?")
            };
            assert_eq!(project(bot_sessions::project_json, &input)["asks"], expected);
        }
    }
    for (line, expected) in [
        ("Ready?", "Ready?"),
        ("Ship? <closeout status=\"done\"></closeout>", ""),
        ("Ship? `no?`", "Ship?"),
        ("What\t\tabout `a.b?` now?", "What about a.b? now?"),
        ("Which? https://example.invalid/a?b", "Which?"),
        ("Let me know if you need help.", ""),
    ] {
        let input = json!({"row":{"status":"idle", "last_text":line},"seen_at":""});
        assert_eq!(project(bot_sessions::project_json, &input)["asks"], expected);
    }
}

#[test]
fn reuse_never_carries_a_mute_path_or_tool_block_to_the_next_row() {
    let mut sessions = vec![];
    let mut cards = vec![];
    for (i, id) in ["long/slash", "s", "é/🦀", "four"].iter().enumerate() {
        sessions.push(json!({"machine_id":"m", "session_id":id,"assistant":true,"space_name":"team"}));
        cards.push(json!({"machine_id":"m", "session_id":id, "id":format!("c{i}"),"kind":"question", "delegate":{"what":"Go?"}}));
    }
    let mut tray = json!({"main":"main","lead":"lead","manager":"owner","sessions":sessions,"interactions":cards,
        "mutes":{"sessions":["m/long/slash"],"spaces":["m/team"],"allowed":["m/long/slash","m/s","m/four"]}});
    assert_eq!(
        project(passed_up_cards::project_json, &tray)["main"],
        json!(["c1", "c3"])
    );
    tray["interactions"].as_array_mut().unwrap().reverse();
    assert_eq!(
        project(passed_up_cards::project_json, &tray)["main"],
        json!(["c3", "c1"])
    );

    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    let mut input = export_input(&doc, &doc["cases"][1]);
    input["items"] = json!([
        {"id":"t", "kind":"tool_use", "role":"assistant", "tool_name":" Inspect\t<&> ", "tool_use_id":"k"},
        {"id":"r", "kind":"tool_result", "role":"user", "tool_use_id":"k", "text":"`".repeat(4001)},
        {"id":"w", "kind":"thinking", "role":"assistant", "text":""},
        {"id":"x", "kind":"tool_result", "role":"user", "text":"ok\n\n"}]);
    let output = project(chat_export::project_json, &input);
    let md = output.as_str().unwrap();
    assert_eq!(md.matches("<details>").count(), 2);
    assert!(md.contains("Inspect &lt;&amp;&gt;"));
    assert_eq!(md.matches(&"`".repeat(4001)).count(), 2);
    assert_eq!(md.matches("_1 more characters not included_").count(), 1);
    assert!(md.contains("```\nok\n```"));
}

#[test]
fn whole_card_matrix_preserves_ownership_and_checks_the_asker_not_the_parent() {
    let doc: Value = serde_json::from_str(CARDS).unwrap();
    for field in ["reason", "recommend", "what", "why_now", "cost", "deadline"] {
        for mask in 0..512 {
            let bit = |i| mask & (1 << i) != 0;
            let (child, held, question, words, hidden, muted, space, allowed, other) =
                (bit(0), bit(1), bit(2), bit(3), bit(4), bit(5), bit(6), bit(7), bit(8));
            let mut input = doc["cases"][if child { 5 } else { 0 }]["input"].clone();
            let card = &mut input["interactions"][0];
            let id = card["id"].clone();
            let path = format!("hub/{}", card["session_id"].as_str().unwrap());
            card["kind"] = json!(if question { "question" } else { "permission" });
            card["delegate"] = json!({field:if words {"A"} else {" \n"}});
            card["delegating"] = json!(held);
            if other {
                card["manager"] = json!("second");
            }
            input["sessions"][1]["session_hidden"] = json!(child);
            let asker = &mut input["sessions"][if child { 2 } else { 1 }];
            asker["space_name"] = json!("room");
            asker["hidden_by_directory"] = json!(hidden);
            input["mutes"] = json!({"sessions":if muted {vec![&path]} else {vec![]},
                "allowed":if allowed {vec![&path]} else {vec![]}, "spaces":if space {vec!["hub/room"]} else {vec![]}});
            let main = !held && words && !hidden && !muted && (!space || allowed) && !other;
            let lead = !child && (!held || question);
            assert_eq!(
                project(passed_up_cards::project_json, &input),
                json!({
                    "main":if main {vec![&id]} else {vec![]}, "lead":if lead {vec![&id]} else {vec![]}
                }),
                "{input}"
            );
        }
    }
    // Exercise the existing Agents reader independently; do not invent an always-empty third list.
    let input = &doc["cases"][0]["input"];
    let agents: needs_you::Input = serde_json::from_value(json!({"sessions":input["sessions"],
        "interactions":input["interactions"], "mutes":{"sessions":[],"spaces":[],"allowed":[]},"quiet":[]}))
    .unwrap();
    assert!(needs_you::project(&agents).unwrap().rows.is_empty());
}

#[test]
fn grouping_partial_history_and_localized_words_are_caller_controlled() {
    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    let mut input = export_input(&doc, &doc["cases"][0]);
    input["meta"] = json!({"title":"\u{feff}One\n  two\t", "agent":"Bot", "folder":" "});
    input["partial"] = json!(true);
    input["words"]["partial"] = json!("Starts {from}");
    input["words"]["partialUnknown"] = json!("Incomplete");
    input["words"]["you"] = json!("Writer");
    input["items"] = json!([
        {"role":"assistant","kind":"fold","id":"f","ts":"bad"},
        {"role":"user","kind":"text","id":"m","text":"<persona-context kind=\"compaction-recovery\">omitted</persona-context> Hi","ts":"2026-12-01T00:02:00+03:00"},
        {"role":"assistant","kind":"text","id":"a","text":"A"},
        {"role":"user","kind":"text","id":"i","text":"not shown","injected":{"line":" "}},
        {"role":"assistant","kind":"text","id":"b","text":"B"}]);
    let expected = "# One two\n\n- Agent: Bot\n\n> Starts 2026-11-30 21:02\n\n## Writer · 2026-11-30 21:02\n\nHi\n\n## Bot\n\nA\n\nB\n";
    assert_eq!(project(chat_export::project_json, &input), expected);
    input["time"] = json!("formatted");
    input["items"][0].as_object_mut().unwrap().remove("ts");
    input["items"][1]["ts"] = json!("noon");
    assert_eq!(
        project(chat_export::project_json, &input),
        expected.replace("2026-11-30 21:02", "noon")
    );
    input["items"] = json!([]);
    assert_eq!(
        project(chat_export::project_json, &input),
        "# One two\n\n- Agent: Bot\n\n> Incomplete\n"
    );
}

#[test]
fn no_withdrawn_timestamp_text_or_tool_output_survives_a_retained_export() {
    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    let mut input = export_input(&doc, &doc["cases"][1]);
    input["partial"] = json!(true);
    input["words"]["partialUnknown"] = json!("No time");
    input["items"] = json!([
        {"id":"x", "role":"user", "kind":"text", "text":"draft", "withdrawn":true, "ts":"2026-01-01T00:00:00Z"},
        {"id":"x", "role":"user", "kind":"image", "tool_use_id":"t", "withdrawn":true},
        {"id":"r", "role":"user", "kind":"tool_result", "tool_use_id":"t", "text":"removed result", "withdrawn":true},
        {"id":"x", "role":"assistant", "kind":"tool_use", "tool_use_id":"t", "ts":"2026-11-14T11:12:00Z"}]);
    let kept = input["items"][3].clone();
    let doc_with_tombstones = project(chat_export::project_json, &input);
    input["items"] = json!([kept]);
    assert_eq!(doc_with_tombstones, project(chat_export::project_json, &input));
    assert!(
        doc_with_tombstones
            .as_str()
            .unwrap()
            .contains("Earliest retained message: 2026-11-14 11:12.")
    );
    input["items"][0]["withdrawn"] = json!(true);
    assert!(
        project(chat_export::project_json, &input)
            .as_str()
            .unwrap()
            .ends_with("> No time\n")
    );
}

#[test]
fn malformed_and_empty_tool_arguments_do_not_drop_the_document() {
    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    let mut input = export_input(&doc, &doc["cases"][1]);
    input["items"] = json!([{"id":"call", "role":"assistant", "kind":"tool_use"}]);
    for value in [
        json!(null),
        json!({}),
        json!([]),
        json!(""),
        json!(12345),
        json!(false),
        json!(true),
        json!("raw"),
        json!(["a", "b"]),
        json!({"command":"run"}),
    ] {
        input["items"][0]["tool_input"] = value.clone();
        let got = project(chat_export::project_json, &input);
        let text = got.as_str().unwrap();
        let has_keys = value.as_object().is_some_and(|v| !v.is_empty())
            || value.as_array().is_some_and(|v| !v.is_empty())
            || value.as_str().is_some_and(|v| !v.is_empty());
        assert_eq!(text.contains("**Input**"), has_keys, "{value}");
        assert!(text.ends_with("</details>\n"));
        if has_keys {
            assert!(text.contains(&serde_json::to_string_pretty(&value).unwrap()));
        }
    }
}

#[test]
fn recovery_spans_preserve_outer_quotes_and_skip_only_complete_frames() {
    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    let mut input = export_input(&doc, &doc["cases"][0]);
    let recovery = "<persona-context\u{a0}kind=\"compaction-recovery\">";
    let close = "</persona-context\u{a0}>";
    let quote = "<persona-context checkpoint=\"p\" url=\"\">";
    for (source, kept) in [
        (format!("{recovery}state{close}keep"), "keep".to_owned()),
        (format!("{recovery}old{quote}nested{close}keep"), "keep".to_owned()),
        (
            format!("{recovery}old{quote}nested{close}keep{recovery}second{close}"),
            "keep".to_owned(),
        ),
        (
            format!("{quote}one{recovery}two{close}{close}"),
            format!("{quote}one{recovery}two{close}{close}"),
        ),
        (format!("{recovery}unclosed"), format!("{recovery}unclosed")),
    ] {
        input["items"] = json!([{"id":"x", "role":"user", "kind":"text", "text":source}]);
        let doc = project(chat_export::project_json, &input);
        assert!(doc.as_str().unwrap().ends_with(&format!("## You\n\n{kept}\n")), "{doc}");
    }
}

#[test]
fn work_pairs_images_and_results_clips_code_points_and_never_guesses_missing_bytes() {
    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    let mut input = export_input(&doc, &doc["cases"][1]);
    for size in [0, 1, 3999, 4000, 4001, 4100] {
        for server_cut in [false, true] {
            for work in [false, true] {
                input["work"] = json!(work);
                input["items"] = json!([
                    {"id":"t","kind":"tool_use","role":"assistant","tool_name":"<&>","tool_input":{"command":"````"},"tool_use_id":"k"},
                    {"id":"r","kind":"tool_result","role":"user","tool_use_id":"k","text":"😀".repeat(size),"full_size":if server_cut {99999} else {0}},
                    {"id":"i","kind":"image","role":"user","tool_use_id":"k"}]);
                let got = project(chat_export::project_json, &input);
                let text = got.as_str().unwrap();
                assert_eq!(text.matches("<details>").count(), usize::from(work));
                assert_eq!(text.contains("&lt;&amp;&gt;: ````"), work);
                assert_eq!(text.contains("`````json\n"), work);
                assert_eq!(text.matches("_[Image]_").count(), usize::from(work));
                assert_eq!(text.matches('😀').count(), if work { size.min(4000) } else { 0 });
                assert_eq!(text.contains("Some text was not included."), server_cut && work);
                assert_eq!(text.contains("more characters"), work && !server_cut && size > 4000);
                if work && !server_cut && size > 4000 {
                    assert!(text.contains(&format!("_{} more characters", size - 4000)));
                }
            }
        }
    }
    let raw = format!(
        r#"{{"time":"utc","words":{},"meta":{},"work":true,"partial":false,"items":[{{"role":"assistant","kind":"tool_use","id":"c","tool_input":{{"z":"{{}},:","2":true,"1":[],"a":[0,-0.0,1e-7],"z":"x"}}}}]}}"#,
        doc["words"], doc["meta"]
    );
    let md: String = serde_json::from_str(&chat_export::project_json(&raw).unwrap()).unwrap();
    assert!(
        md.contains("{\n  \"1\": [],\n  \"2\": true,\n  \"z\": \"x\",\n  \"a\": [\n    0,\n    0,\n    1e-7\n  ]\n}"),
        "{md}"
    );
}

#[test]
fn former_and_unknown_deliveries_cannot_resurface_and_sessionless_cards_need_an_owner() {
    let doc: Value = serde_json::from_str(CARDS).unwrap();
    let mut input = doc["cases"][0]["input"].clone();
    for delivery in ["unconfirmed", "queued", "future"] {
        input["interactions"][0]["answer_delivery"] = json!(delivery);
        assert_eq!(
            project(passed_up_cards::project_json, &input),
            json!({"main":[], "lead":[]})
        );
    }
    input["interactions"] = json!([
        {"id":"owner", "machine_id":"m", "session_id":"", "kind":"permission"},
        {"id":"held", "machine_id":"m", "session_id":"", "kind":"question", "delegating":true},
        {"id":"other", "machine_id":"m", "session_id":"", "kind":"question", "manager":"other"},
        {"id":"foreign", "machine_id":"hub~g0123abcd", "session_id":"garden", "kind":"question", "delegate":{"reason":"up"}},
        {"id":"worker", "machine_id":"m", "session_id":"garden", "kind":"question", "delegate":{"reason":"up"}}
    ]);
    assert_eq!(
        project(passed_up_cards::project_json, &input),
        json!({"main":["owner", "worker"], "lead":[]})
    );
}

#[test]
fn budgets_reject_padding_beyond_the_limit_not_a_valid_document_at_the_limit() {
    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    for (reader, input, limit) in [
        (
            bot_sessions::project_json as Reader,
            json!({"row":{"status":"idle"},"seen_at":""}),
            persona_core::REPLAY_LIMIT,
        ),
        (
            passed_up_cards::project_json,
            json!({"main":"m","lead":"l","manager":"assistant","sessions":[],"interactions":[]}),
            persona_core::REPLAY_LIMIT,
        ),
        (
            chat_export::project_json,
            export_input(&doc, &doc["cases"][0]),
            chat_export::MAX_BYTES,
        ),
    ] {
        let mut request = input.to_string();
        let expected = reader(&request).unwrap();
        request.extend(std::iter::repeat_n(' ', limit - request.len()));
        assert_eq!(request.len(), limit);
        assert_eq!(reader(&request).unwrap(), expected);
        request.push(' ');
        assert!(reader(&request).is_err());
    }
}

#[test]
fn reject_malformed_inputs_and_never_accept_an_answer_as_input() {
    for reader in [
        bot_sessions::project_json as Reader,
        passed_up_cards::project_json,
        chat_export::project_json,
    ] {
        for s in ["", "{}", "[]", "null", "{", "{}{}", "[{},\"\"]", r#"{"expected":{}}"#] {
            assert!(reader(s).is_err(), "{s}");
        }
    }
    for row in [
        json!([]),
        json!({"status":[]}),
        json!({"status":{"done":null}}),
        json!({"status":"done","bot":[]}),
        json!({"status":"done","pending_interactions":-1}),
        json!({"status":"done","updated_at":"bad"}),
    ] {
        assert!(bot_sessions::project_json(&json!({"row":row,"seen_at":""}).to_string()).is_err());
    }
    assert!(bot_sessions::project_json(r#"{"row":{"status":"idle"},"seen_at":"no"}"#).is_err());
    assert!(bot_sessions::project_json(r#"{"row":{"status":"idle","status":"done"},"seen_at":""}"#).is_err());
    let doc: Value = serde_json::from_str(CARDS).unwrap();
    let input = &doc["cases"][0]["input"];
    for (path, bad) in [
        ("/interactions/0/kind", json!({"question":null})),
        ("/interactions/0/kind", json!(" ")),
        ("/sessions/0", json!([])),
        ("/interactions/0/delegate", json!([])),
        ("/interactions/0/id", json!("")),
        ("/mutes", json!([])),
        ("/sessions/1", input["sessions"][0].clone()),
    ] {
        let mut request = input.clone();
        if path == "/mutes" {
            request["mutes"] = bad;
        } else {
            *request.pointer_mut(path).unwrap() = bad;
        }
        assert!(passed_up_cards::project_json(&request.to_string()).is_err(), "{path}");
    }
    let doc: Value = serde_json::from_str(EXPORT).unwrap();
    for (path, bad) in [
        ("/time", json!("local")),
        ("/items/0/role", json!({"user":null})),
        ("/words", json!([])),
        ("/items/0", json!([])),
        ("/items/1/id", doc["cases"][0]["items"][0]["id"].clone()),
        ("/meta/title", json!(null)),
    ] {
        let mut request = export_input(&doc, &doc["cases"][0]);
        *request.pointer_mut(path).unwrap() = bad;
        assert!(chat_export::project_json(&request.to_string()).is_err(), "{path}");
    }
}
