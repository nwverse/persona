//! Shared cases, bounded state spaces, and an opt-in comparison against the original readers.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::due_groups::boundary_wait_ms;
use persona_core::screen_input::{Momentum, PixelScroll, Refusal, ScrollKind, ScrollPhase};
use persona_core::{attention_decay, due_groups, screen_input};
use serde_json::{Value, json};

fn host(script: &str) -> Value {
    let result = Command::new("python3")
        .args(["-I", &format!("../../tests/{script}.py")])
        .stderr(Stdio::inherit())
        .output()
        .unwrap();
    assert!(result.status.success(), "{script}: {}", result.status);
    serde_json::from_slice(&result.stdout).unwrap()
}

fn project(suite: &str, input: &Value) -> Value {
    let raw = input.to_string();
    let output = match suite {
        "due_board" | "due_personal" | "due_calendar" | "due_wait" | "due_join" | "due_fallback" => {
            due_groups::project_json(&raw)
        }
        "stats" | "policy" => attention_decay::project_json(&raw),
        "decode" | "encode" | "invalid" => screen_input::project_json(&raw),
        _ => panic!("unknown suite {suite}"),
    }
    .unwrap_or_else(|e| panic!("{e}: {raw}"));
    serde_json::from_str(&output).unwrap()
}

#[test]
#[ignore = "requires the Go, Node 24 and Swift toolchains; see native/app-core/README.md"]
fn actual_readers() {
    let results = host("due_decay_scroll_differential");
    let suites = [
        ("due_board", 524),
        ("due_personal", 524),
        ("due_calendar", 524),
        ("due_join", 556),
        ("due_fallback", 562),
        ("due_wait", 22),
        ("stats", 21),
        ("policy", 523),
        ("decode", 2295),
    ];
    assert_eq!(results.as_object().unwrap().len(), suites.len());
    for (key, count) in suites {
        let rows = results[key].as_array().unwrap();
        assert_eq!(rows.len(), count, "{key}");
        for (i, pair) in rows.iter().enumerate() {
            let (request, answer) = (&pair[0], &pair[1]);
            assert_eq!(project(key, request), *answer, "{key}/{i}: {request}");
        }
        println!("{key}: {count}/{count} complete results, zero differences");
    }
}

#[test]
fn complete_ordered_fixtures_and_empty_wire_bytes() {
    let doc = host("due_decay_scroll_cases");
    let suites = [
        ("due_board", "due", 9),
        ("due_personal", "due", 9),
        ("due_calendar", "due", 9),
        ("due_join", "due", 9),
        ("due_fallback", "due", 9),
        ("due_wait", "wait", 9),
        ("stats", "stats", 4),
        ("policy", "policy", 11),
        ("decode", "valid", 9),
        ("encode", "valid", 9),
        ("invalid", "invalid", 6),
    ];
    assert_eq!(doc["manifest"].as_object().unwrap().len(), 6);
    assert_eq!(doc["cases"].as_object().unwrap().len(), suites.len());
    for (suite, key, count) in suites {
        let rows = doc["cases"][suite].as_array().unwrap();
        let mut names: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
        assert_eq!(names.len(), count);
        assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(json!(names), doc["manifest"][key]);
        names.swap(0, 1);
        assert_ne!(json!(names), doc["manifest"][key]);
        for row in rows {
            assert_eq!(
                project(suite, &row["input"]),
                row["expected"],
                "{suite}/{}",
                row["name"]
            );
        }
    }
    let source: Value =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/due-groups/cases.json")).unwrap();
    let answer = due_groups::project_json(&doc["cases"]["due_board"][8]["input"].to_string()).unwrap();
    assert_eq!(answer, source["cases"][8]["json"].as_str().unwrap());
}

#[test]
fn every_ordered_triple_preserves_stable_ties_counts_and_next_change() {
    // Table order within each expected bucket is its rank; equal ranks retain the incoming index.
    let day = "2026-12-05T00:00:00Z";
    let tomorrow = "2026-12-06T00:00:00Z";
    let future = "2026-12-05T12:00:00.000000001Z";
    let now = "2026-12-05T12:00:00Z";
    let cases = [
        (0, 0, day, now, false, None),
        (0, 1, day, day, false, None),
        (1, 0, day, tomorrow, true, Some(tomorrow)),
        (1, 1, day, future, false, Some(future)),
        (2, 0, tomorrow, "2026-12-07T00:00:00Z", true, Some(tomorrow)),
        (2, 1, tomorrow, tomorrow, false, Some(tomorrow)),
        (2, 2, "", "", false, None),
        (3, 0, day, future, false, None),
    ];
    for n in 0..cases.len().pow(3) {
        let mut items = vec![];
        let mut want = [vec![], vec![], vec![]];
        let mut boundary = None;
        for pos in 0..3 {
            let (group, rank, start, at, all, change) = cases[(n / cases.len().pow(pos)) % cases.len()];
            let id = format!("row-{}", 3 - pos);
            let mut item = json!({"id":id, "open":group != 3});
            if !at.is_empty() {
                item["due"] = json!({"due_day":start,"due_at":at,"all_day":all});
            }
            items.push(item);
            if group != 3 {
                want[group].push((rank, id));
            }
            boundary = boundary.into_iter().chain(change).min();
        }
        let input = json!({"operation":"groups","reader":"board","items":items,"now":now,"today":day,"zone":"UTC"});
        let got = project("due_board", &input);
        for (i, rows) in want.iter_mut().enumerate() {
            rows.sort_by_key(|r| r.0);
            let ids: Vec<_> = rows.iter().map(|r| &r.1).collect();
            let group = &got["groups"][i];
            assert_eq!(group["todo_ids"], json!(ids));
            assert_eq!(group["total_count"], ids.len());
            assert_eq!(group["visible_count"], ids.len());
        }
        assert_eq!(got["next_boundary"], json!(boundary));
    }
}

#[test]
fn calendar_resolves_at_millisecond_precision_while_board_keeps_nanos() {
    let mut input = json!({"operation":"groups", "reader":"board", "now":"1969-12-31T23:59:59.999Z",
        "today":"1969-12-31T00:00:00Z", "zone":"UTC", "items":[
            {"open":true,"id":"soon","due":{"due_day":"1969-12-31T00:00:00Z",
                "due_at":"1969-12-31T23:59:59.999999999Z", "all_day":false}}]});
    assert_eq!(
        project("due_board", &input)["next_boundary"],
        "1969-12-31T23:59:59.999999999Z"
    );
    input["reader"] = json!("calendar");
    let calendar = project("due_calendar", &input);
    assert_eq!(calendar["groups"][0]["todo_ids"], json!(["soon"]));
    assert!(calendar.get("next_boundary").is_none());
}

#[test]
fn future_end_without_a_start_remains_dated() {
    let mut input = json!({"operation":"fallback","now_ms":0,"tomorrow_ms":86400000,"items":[
        {"id":"y","hasDue":true,"done":false,"failedStart":false,"dueAtMs":90000000,"dueEndMs":90000000},
        {"id":"z","hasDue":false,"done":false,"failedStart":false},
        {"id":"x","hasDue":true,"done":false,"failedStart":false,"dueEndMs":1000}]});
    for (start, expected) in [(None, ["y", "x", "z"]), (Some(Value::Null), ["x", "y", "z"])] {
        if let Some(start) = start {
            input["items"][2]["dueAtMs"] = start;
        }
        let got = project("due_fallback", &input);
        assert_eq!(got["buckets"].as_array().unwrap().len(), 1);
        assert_eq!(got["buckets"][0]["key"], "later");
        assert_eq!(got["bucketedIds"], json!(expected));
        assert_eq!(got["undatedIds"], json!(["z"]));
    }
}

#[test]
fn deferral_and_clock_edges() {
    let mut input = json!({"operation":"groups", "reader":"personal", "now":"2026-11-29T00:00:00Z",
        "today":"2026-11-29T00:00:00Z", "zone":"Local", "items":[
            {"open":true,"id":"later","someday_until":"2026-11-30T00:00:00.120000+00:00"},
            {"open":true,"id":"forever","someday_until":"9999-12-31T00:00:00Z"},
            {"open":false,"id":"done","someday_until":"2026-11-29T10:00:00Z"},
            {"open":true,"id":"back","someday_until":"2026-11-29T00:00:00Z"}, {"open":true,"id":""}]});
    let got = project("due_personal", &input);
    assert_eq!(got["zone"], "");
    assert_eq!(got["next_boundary"], "2026-11-30T00:00:00.12Z");
    assert_eq!(got["groups"][2]["todo_ids"], json!(["back", ""]));
    input["reader"] = json!("calendar");
    assert!(project("due_calendar", &input).get("next_boundary").is_none());
    input["reader"] = json!("board");
    assert_eq!(
        project("due_board", &input)["groups"][2]["todo_ids"],
        json!(["later", "forever", "back"])
    );
    for tried in -1..=6 {
        for left in [-1, 0, 1, 21_599_999, 21_600_000, 21_600_001] {
            let wait = boundary_wait_ms(Some(100 + left), 100, tried);
            match left {
                21_600_001 => assert_eq!(wait, Some(21_600_000)),
                1.. => assert_eq!(wait, Some(left + 1000)),
                _ if tried <= 0 => assert_eq!(wait, Some(1000)),
                _ if tried < 3 => assert_eq!(wait, Some(60_000)),
                _ => assert_eq!(wait, None),
            }
        }
    }
    assert_eq!(boundary_wait_ms(Some(i64::MAX), i64::MIN, 0), Some(21_600_000));
    assert_eq!(boundary_wait_ms(Some(i64::MIN), i64::MAX, 3), None);
}

#[test]
fn window_is_inclusive_future_is_not_pruned_and_disabled_reads_nothing() {
    let mut events = vec![];
    for source in ["schedule", "assistant"] {
        for kind in ["routine_push", "notify_user"] {
            for outcome in ["presented", "acted", "dismissed", "timeout"] {
                for at in [
                    "2026-01-01T23:59:59.999999999Z",
                    "2026-01-02T01:00:00+01:00",
                    "2026-02-01T00:00:00Z",
                    "2026-02-01T00:00:00.000000001Z",
                ] {
                    events.push(json!({"source_key":source,"kind":kind,"outcome":outcome,"at":at}));
                }
            }
        }
    }
    let mut input =
        json!({"stats":{"config":{"assistant.attention_decay":true},"now":"2026-02-01T00:00:00Z","events":events}});
    let got = project("stats", &input);
    assert_eq!((got["writes"].as_u64(), got["pruned"].as_u64()), (Some(64), Some(16)));
    let stats = got["stats"].as_array().unwrap();
    assert_eq!(stats.len(), 4);
    for (i, stat) in stats.iter().enumerate() {
        assert_eq!(stat["source_key"], ["assistant", "schedule"][i / 2]);
        assert_eq!(stat["kind"], ["notify_user", "routine_push"][i % 2]);
        assert_eq!(stat["ignore_rate"], 2.0 / 3.0);
        for outcome in ["presented", "acted", "dismissed", "timeout"] {
            assert_eq!(stat[outcome], 2);
        }
    }
    input["stats"]["events"] = json!({"not":"a store"});
    for flag in [Value::Null, json!(false)] {
        input["stats"]["config"]["assistant"] = json!({"attention_decay":flag});
        assert_eq!(
            project("stats", &input),
            json!({"stats":[], "reads":0,"writes":0,"pruned":0})
        );
    }
}

#[test]
fn policy_matrix_and_first_matching_rate() {
    let high = json!({"source_key":"assistant","kind":"notify_user","dismissed":4,"ignore_rate":1.0});
    for mode in ["apply", "suggest"] {
        for delivery in ["held", "silent"] {
            for level in ["", "P0", "P1", "P2", "urgent", "future"] {
                for bits in 0..8 {
                    let eligible = matches!(level, "" | "P1") && bits & 3 == 0;
                    for count in [-1, 0, 3, 4, 5] {
                        for rate in [None, Some(0.7999999999999999), Some(0.8), Some(1.0), Some(1.1)] {
                            let input = json!({"policy":{
                                "config":{"assistant":{"attention_decay_apply":mode, "attention_decay_mode":"invalid", "attention_decay_delivery":""},
                                    "assistant.attention_decay_delivery":delivery, "assistant.attention_decay_apply":false},
                                "notice":{"level":level,"source_key":"assistant","kind":"notify_user","system":bits&1!=0,"urgent":bits&2!=0},
                                "restored":bits&4!=0, "stats":[{"source_key":"schedule","kind":"notify_user","dismissed":5,"ignore_rate":1.0},
                                {"source_key":"assistant","kind":"notify_user","dismissed":count,"ignore_rate":rate}, high]}});
                            let triggering =
                                eligible && (rate.is_none() || (count >= 4 && matches!(rate, Some(0.8 | 1.0))));
                            let apply = triggering && mode == "apply";
                            let audit = apply && bits & 4 == 0;
                            let action = if audit {
                                delivery
                            } else if triggering && !apply {
                                "suggest"
                            } else {
                                "none"
                            };
                            let got = project("policy", &input);
                            assert_eq!(got["reads"], u8::from(eligible));
                            assert_eq!(got["action"], action, "{input}");
                            assert_eq!(got["restore_reads"], u8::from(apply));
                            assert_eq!(got["audit_writes"], u8::from(audit));
                            assert_eq!(got["suggestion"].is_object(), action == "suggest");
                            if action == "suggest" {
                                assert_eq!(got["suggestion"]["recommended_action"], delivery);
                            }
                        }
                    }
                }
            }
        }
    }
}

fn header() -> [u8; 16] {
    [200, 1, 1, 2, 0, 1, 2, 3, 0, 0, 0, 0, 0, 0, 0, 0]
}

#[test]
fn decode_json_preserves_widened_binary32_spelling_and_rejection_class() {
    for bits in [0, 1, 0x8000_0000, 0x3dcc_cccd, 0x7f7f_ffff, 0xff7f_ffff] {
        let value = f32::from_bits(bits);
        let raw = format!("C801010200ABCDEF{bits:08X}80000000");
        let expected = json!({"kind":1,"phase":2,"momentum":0,"dy":value,"dx":-0.0,
            "hex":format!("c801010200000000{bits:08x}80000000")});
        let request = json!({"operation":"decode","hex":raw}).to_string();
        assert_eq!(screen_input::project_json(&request).unwrap(), expected.to_string());
        for i in 0..32 {
            let mut bad = raw.clone();
            bad.replace_range(i..i + 1, "+");
            assert!(screen_input::project_json(&json!({"operation":"decode","hex":bad}).to_string()).is_err());
        }
    }
    for hex in ["f", "xx", "é", "c80101020000000000000000000000é"] {
        assert!(screen_input::project_json(&json!({"operation":"decode","hex":hex}).to_string()).is_err());
    }
    assert_eq!(
        project("decode", &json!({"operation":"decode","hex":"ff"})),
        json!({"error":"length"})
    );
}

#[test]
fn history_validates_even_the_last_out_of_window_record() {
    let now = "2026-02-01T00:00:00Z";
    let event = json!({"source_key":"assistant","kind":"notify_user","outcome":"timeout","at":now});
    for at in ["2025-12-01T00:00:00Z", now, "2026-02-02T00:00:00Z"] {
        let mut events = vec![event.clone(); 128];
        events[127]["at"] = json!(at);
        let mut input = json!({"stats":{"config":{"assistant.attention_decay":true},"now":now,"events":events}});
        let output = project("stats", &input);
        assert_eq!(output["writes"], 128);
        assert_eq!(output["pruned"], usize::from(at < now));
        assert_eq!(output["stats"][0]["timeout"], 127 + usize::from(at == now));
        input["stats"]["events"][127]["source_key"] = json!("future");
        assert!(attention_decay::project_json(&input.to_string()).is_err());
        input["stats"]["config"]["assistant.attention_decay"] = json!(false);
        assert_eq!(project("stats", &input)["reads"], 0);
    }
    let day = r#"{"operation":"groups","reader":"personal","now":"2026-01-02T00:00:00Z","today":"2026-01-02T00:00:00Z","zone":"Local","items":[{"id":"x","open":true,"someday_until":"2026-01-02T00:00:00.000000001+00:00"}]}"#;
    let escaped = day.replace("+", r"\u002b");
    assert_eq!(
        due_groups::project_json(day).unwrap(),
        due_groups::project_json(&escaped).unwrap()
    );
}

#[test]
fn bounded_header_bytes_and_delta_pairs_round_trip_or_refuse() {
    for size in 0..=32 {
        if size != 16 {
            assert_eq!(PixelScroll::decode(&vec![0; size]), Err(Refusal::Length));
        }
    }
    for (i, check) in [
        Refusal::Type,
        Refusal::Version,
        Refusal::Kind,
        Refusal::Phase,
        Refusal::Momentum,
    ]
    .into_iter()
    .enumerate()
    {
        for byte in u8::MIN..=u8::MAX {
            let valid = [
                byte == 200,
                byte == 1,
                byte < 2,
                matches!(byte, 0 | 1 | 2 | 4 | 8),
                byte < 4,
            ][i];
            let mut b = header();
            b[i] = byte;
            if valid {
                let result = PixelScroll::decode(&b).unwrap().encode().unwrap();
                b[5..8].fill(0);
                assert_eq!(result, b);
            } else {
                b[i + 1..].fill(255);
                assert_eq!(PixelScroll::decode(&b), Err(check));
            }
        }
    }
    let values = [
        0.0_f32,
        -0.0,
        f32::from_bits(1),
        -f32::MIN_POSITIVE,
        f32::MIN,
        f32::MAX,
        -12.5,
        0.1,
        f32::NAN,
        f32::from_bits(0xff80_0001),
        f32::INFINITY,
        f32::NEG_INFINITY,
    ];
    for kind in 0..=1 {
        for phase in [0, 1, 2, 4, 8] {
            for momentum in 0..=3 {
                for dy in values {
                    for dx in values {
                        let mut b = header();
                        b[2..5].copy_from_slice(&[kind, phase, momentum]);
                        b[8..12].copy_from_slice(&dy.to_be_bytes());
                        b[12..].copy_from_slice(&dx.to_be_bytes());
                        if dy.is_finite() && dx.is_finite() {
                            let decoded = PixelScroll::decode(&b).unwrap();
                            assert_eq!(
                                (decoded.dy.to_bits(), decoded.dx.to_bits()),
                                (dy.to_bits(), dx.to_bits())
                            );
                            b[5..8].fill(0);
                            assert_eq!(decoded.encode().unwrap(), b);
                        } else {
                            assert_eq!(PixelScroll::decode(&b), Err(Refusal::Delta));
                            let record = PixelScroll {
                                kind: ScrollKind::Hello,
                                phase: ScrollPhase::None,
                                momentum: Momentum::None,
                                dy,
                                dx,
                            };
                            assert_eq!(record.encode(), Err(Refusal::Delta));
                        }
                    }
                }
            }
        }
    }
}

#[test]
fn malformed_requests_fail_but_skipped_data_is_not_interpreted() {
    for bad in ["", "{}", "[]", "null", "{", "{\"expected\":{}}", "{}{}"] {
        assert!(due_groups::project_json(bad).is_err());
        assert!(attention_decay::project_json(bad).is_err());
        assert!(screen_input::project_json(bad).is_err());
    }
    for bad in [
        r#"{"operation":"wait","now_ms":0,"tried":1,"tried":0}"#,
        r#"{"operation":"groups","reader":"board","now":"bad","today":"bad","items":[],"zone":"UTC"}"#,
        r#"{"operation":"fallback","items":[[]],"now_ms":5,"tomorrow_ms":6}"#,
    ] {
        assert!(due_groups::project_json(bad).is_err());
    }
    for bad in ["xy", "0", "xx", "é"] {
        assert!(screen_input::project_json(&json!({"operation":"decode","hex":bad}).to_string()).is_err());
    }
    let mut fact = json!({"source_key":"assistant","kind":"notify_user","outcome":"acted","at":"2026-01-01T00:00:00Z"});
    for (key, value) in [
        ("source_key", json!("other")),
        ("kind", json!("new")),
        ("outcome", json!({"acted":null})),
        ("at", json!("0001-01-01T00:00:00Z")),
    ] {
        let old = std::mem::replace(&mut fact[key], value);
        let req =
            json!({"stats":{"config":{"assistant.attention_decay":true},"events":[fact],"now":"2026-01-02T00:00:00Z"}});
        assert!(attention_decay::project_json(&req.to_string()).is_err());
        fact[key] = old;
    }
    for bad in [
        r#"{"stats":{"config":{"assistant.attention_decay":{"$serde_json::private::RawValue":"true"}},"events":[],"now":"2026-01-02T00:00:00Z"}}"#,
        r#"{"policy":{"config":{"assistant.attention_decay_apply":{"apply":null}},"notice":{"source_key":"assistant","kind":"notify_user"},"stats":[]}}"#,
        r#"{"policy":{"config":{"assistant.attention_decay_apply":{"$serde_json::private::RawValue":"true"}},"notice":{"source_key":"assistant","kind":"notify_user"},"stats":[]}}"#,
    ] {
        assert!(attention_decay::project_json(bad).is_err());
    }
    let mut policy = json!({"policy":{"notice":{"source_key":"assistant","kind":"notify_user"}, "stats":"unread"}});
    for cfg in [
        json!({"assistant.attention_decay_apply":1}),
        json!({"assistant.attention_decay_apply":true,"assistant.attention_decay_mode":"bad"}),
        json!({"assistant.attention_decay_apply":"apply","assistant.attention_decay_delivery":"ring"}),
    ] {
        policy["policy"]["config"] = cfg;
        policy["policy"]["stats"] = json!([]);
        assert!(attention_decay::project_json(&policy.to_string()).is_err());
    }
    policy["policy"]["config"] = json!({"assistant.attention_decay_apply":true});
    policy["policy"]["notice"]["source_key"] = json!("unknown");
    policy["policy"]["stats"] = json!("unread");
    assert_eq!(project("policy", &policy)["reads"], 0);
}
