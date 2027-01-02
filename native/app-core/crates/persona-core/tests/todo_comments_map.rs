//! Replay every independent fixture and vary the decisions not exhausted by the examples.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::{REPLAY_LIMIT, comments, map_tiles, todo_writes};
use serde_json::{Value, json};

type Reader = fn(&str) -> Result<String, &'static str>;
const ID: &str = "ABCDEF00-0000-4000-8000-000000000000";
const SOURCE: &str = "https://tiles.example.com/{z}/{x}/{y}.png";

fn reader(op: &str) -> Reader {
    match op {
        "outcome" | "settle" => todo_writes::project_json,
        "read" | "write" => comments::project_json,
        "descriptor" | "read_base" | "gcj02" | "from_gcj02" | "is_shifted" => map_tiles::project_json,
        _ => panic!("unknown suite"),
    }
}

fn run(op: &str, input: Value) -> Value {
    let text = json!({"operation": op, "input": input}).to_string();
    serde_json::from_str(&reader(op)(&text).unwrap()).unwrap()
}

fn close(actual: &Value, expected: &Value, epsilon: f64) {
    assert_eq!(actual.as_object().unwrap().len(), 2);
    for key in ["lat", "lon"] {
        let error = (actual[key].as_f64().unwrap() - expected[key].as_f64().unwrap()).abs();
        assert!(error < epsilon, "{key}: {error}");
    }
}

#[test]
fn replay_27_writes_14_comments_and_20_map_cases() {
    let output = Command::new("python3")
        .args(["-I", "../../tests/todo_comments_map_cases.py"])
        .stderr(Stdio::inherit())
        .output()
        .unwrap();
    assert!(output.status.success());
    let doc: Value = serde_json::from_slice(&output.stdout).unwrap();
    let names: Value = serde_json::from_str(include_str!("../../../tests/todo_comments_map_manifest.json")).unwrap();
    assert_eq!(doc["names"], names);
    assert_eq!(doc["cases"].as_object().unwrap().len(), 6);
    for (op, count) in [
        ("outcome", 24),
        ("settle", 3),
        ("write", 8),
        ("read", 6),
        ("descriptor", 9),
        ("gcj02", 11),
    ] {
        let rows = doc["cases"][op].as_array().unwrap();
        let labels: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
        assert_eq!(labels.len(), count);
        assert_eq!(labels.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(json!(labels), names[op]);
        for (i, row) in rows.iter().enumerate() {
            let request = &row["input"];
            assert_eq!(request["operation"], op);
            let mut bytes = request.to_string();
            let result = reader(op)(&bytes).unwrap();
            let actual: Value = serde_json::from_str(&result).unwrap();
            let expected = row.get("expected").unwrap();
            if op == "gcj02" {
                close(&actual, expected, 1e-8);
                let original = &request["input"];
                assert_eq!(run("is_shifted", original.clone()), actual != *original);
                close(&run("from_gcj02", actual), original, 1e-7);
            } else {
                assert_eq!(&actual, expected, "{}", labels[i]);
            }
            if i == 0 {
                bytes.push_str(&" ".repeat(REPLAY_LIMIT - bytes.len()));
                assert_eq!(reader(op)(&bytes).unwrap(), result);
                bytes.push(' ');
                assert!(reader(op)(&bytes).is_err());
            }
        }
        println!("{op}: {count}/{count}");
    }
}

#[test]
fn only_a_confirmed_refusal_is_failed_and_receipt_retention_is_separate() {
    for route in ["message", "answer"] {
        for status in [
            0, 199, 200, 202, 299, 300, 400, 401, 402, 403, 404, 405, 409, 423, 500, 502, 503, 599,
        ] {
            for code in [
                "",
                "assistant_offline",
                "tasks_contracts_unavailable",
                "conflict",
                "send_in_doubt",
                "accept_not_taken",
                "future",
            ] {
                for delivered in ["", "none", "unknown", "pending", "yes", "future"] {
                    let mut write =
                        json!({"op_id":ID, "route":route, "status":status, "code":code, "delivered":delivered});
                    let plain = run("outcome", write.clone());
                    write["recorded"] = json!(true);
                    assert_eq!(plain, run("outcome", write));
                    let pair = match status {
                        200..=299 if delivered == "pending" => ("unknown", "unknown"),
                        0 | 200..=299 => ("delivered", "done"),
                        _ if matches!(code, "assistant_offline" | "tasks_contracts_unavailable")
                            || delivered == "none" =>
                        {
                            ("failed", "failed")
                        }
                        400 | 401 | 403 | 404 if delivered.is_empty() => ("failed", "failed"),
                        _ => ("unknown", "unknown"),
                    };
                    assert_eq!(plain["state"], pair.0);
                    assert_eq!(plain["receipt"], pair.1);
                    let forget =
                        code == "assistant_offline" || route == "answer" && code == "tasks_contracts_unavailable";
                    assert_eq!(plain["retention"], if forget { "forget" } else { "keep" });
                }
            }
        }
    }
    assert_eq!(
        run("outcome", json!({"op_id":"","route":"message","status":200})),
        Value::Null
    );
}

fn delivery(delivered: &str, handed: bool) -> Value {
    json!({"role":"manager", "manager":"m", "ref":"r", "delivered":delivered, "handed":handed})
}

#[test]
fn only_the_first_matching_terminal_notification_settles_a_pending_write() {
    for route in ["message", "answer"] {
        for status in [200, 202, 299] {
            let mut input = json!({"write":{"op_id":ID,"route":route,"status":status,"delivered":"pending"},
                "manager":"m", "todo_id":"t", "delivery_ref":"r", "events":[]});
            let waiting = run("outcome", input["write"].clone());
            for key in ["role", "manager", "ref"] {
                let mut other = delivery("yes", false);
                other[key] = json!("other");
                input["events"].as_array_mut().unwrap().push(other);
            }
            for kind in ["", "pending", "unknown", "future"] {
                input["events"].as_array_mut().unwrap().push(delivery(kind, true));
            }
            assert_eq!(run("settle", input.clone()), waiting);
            let offset = input["events"].as_array().unwrap().len();
            for kind in ["yes", "none"] {
                for handed in [false, true] {
                    let mut sequence = input.clone();
                    let first = delivery(kind, handed);
                    sequence["events"].as_array_mut().unwrap().push(first.clone());
                    let result = run("settle", sequence.clone());
                    let refused = kind == "none" && !handed;
                    assert_eq!(result["settled_at"], offset);
                    assert_eq!(result["receipt"], if refused { "failed" } else { "done" });
                    assert_eq!(result["state"], if refused { "failed" } else { "delivered" });
                    for later in [first, delivery("none", false), delivery("yes", true)] {
                        sequence["events"].as_array_mut().unwrap().push(later);
                        assert_eq!(run("settle", sequence.clone()), result);
                    }
                    for key in ["delivery_ref", "manager", "todo_id"] {
                        let mut invalid = sequence.clone();
                        invalid[key] = json!("");
                        assert_eq!(run("settle", invalid), waiting);
                    }
                    for (status, delivered) in [
                        (0, "pending"),
                        (200, "none"),
                        (404, "none"),
                        (502, "pending"),
                        (409, "yes"),
                    ] {
                        sequence["write"]["status"] = json!(status);
                        sequence["write"]["delivered"] = json!(delivered);
                        assert_eq!(
                            run("settle", sequence.clone()),
                            run("outcome", sequence["write"].clone())
                        );
                    }
                }
            }
        }
    }
}

#[test]
fn escaped_settlements_validate_even_the_suffix_after_a_terminal_event() {
    for length in [1, 4, 257] {
        let mut events = vec![delivery("pending", false); length];
        events.push(delivery("none", true));
        events.push(delivery("none", false));
        let mut request = json!({"operation":"settle","input":{
            "write":{"op_id":ID,"route":"answer","status":202,"delivered":"pending"},
            "manager":"m","todo_id":"t","delivery_ref":"r","events":events
        }});
        let raw = request
            .to_string()
            .replace("ABCDEF", r"\u0041BCDEF")
            .replace(r#""m""#, r#""\u006d""#)
            .replacen(r#""r""#, r#""\u0072""#, 1);
        let result: Value = serde_json::from_str(&todo_writes::project_json(&raw).unwrap()).unwrap();
        assert_eq!(result["settled_at"], length);
        assert_eq!(result["op_id"], ID.to_ascii_lowercase());
        assert_eq!(result["state"], "delivered");
        request["input"]["events"][length + 1]["handed"] = json!(0);
        assert!(todo_writes::project_json(&request.to_string()).is_err());
    }
}

#[test]
fn comment_scratch_preserves_blank_lines_metadata_and_unconsumed_quotes() {
    for n in 0..=8 {
        let quoted = format!("{}é\n{}\n", "\n".repeat(n), "`".repeat(n));
        let comments = json!([
            {"code":{"file":"s.rs","from":9,"to":9},"quoted":quoted,"note":"note"},
            {"quoted":"short","note":""},
            {"element":{"url":"/","selector":".item","text":" a\r\n b "},"quoted":"","note":"X"}
        ]);
        let result = run(
            "write",
            json!({"comments":comments,"text":"> leave this quote\n\ntail"}),
        );
        let split = run("read", result);
        assert_eq!(split["comments"][0]["quoted"], quoted);
        assert_eq!(split["comments"][1], comments[1]);
        assert_eq!(split["comments"][2]["quoted"], "");
        assert_eq!(split["comments"][2]["element"]["text"], " a b ");
        assert_eq!(split["rest"], "> leave this quote\n\ntail");
    }
    let message = "> Code comment 1\n> File: s:1\n> ```rs\n> a\n> ````\n> b";
    assert_eq!(
        run("read", json!({"message":message}))["comments"][0]["quoted"],
        "a\n````\nb"
    );
    let draft = json!({"comments":[{"quoted":"a","note":"","code":{"file":"x\ny","from":1,"to":1}}],"text":""});
    assert!(
        run("write", draft)["message"]
            .as_str()
            .unwrap()
            .contains("\n> File: x\n> y:1\n")
    );
}

#[test]
fn nested_quotes_fences_ranges_and_note_limits() {
    for length in 0..=16 {
        let run_of_ticks = "`".repeat(length);
        let fence = "`".repeat(3.max(length + 1));
        for label in [
            "staged",
            "unstaged",
            "uncommitted",
            "branch since a4",
            "since 1234",
            "commit 0123abcd",
            "turn ..live",
            "session a..b",
        ] {
            let quoted = format!("  indented\n{run_of_ticks}\n\n> literal\n");
            let comments = json!([
                {"quoted":"one\n\ntwo", "note":"> note\n\nnext"},
                {"quoted":quoted, "note":"why", "code":{"file":"a:b", "from":1, "to":3, "lang":"rs", "diff":label, "old":true, "omitted":2}},
                {"quoted":quoted, "note":"", "element":{"url":"page", "selector":"a", "source":"card:3", "component":"Card"}}
            ]);
            let sent = run("write", json!({"comments":comments, "text":"  body  "}));
            let message = sent["message"].as_str().unwrap();
            assert!(message.contains(&format!("\n> {fence}rs\n")));
            assert!(message.contains("\n> > \n"));
            assert!(message.contains("\n> \n> > note\n> \n> next\n\n> Code comment 2"));
            assert!(message.ends_with("\n\n  body  "));
            assert_eq!(
                run("read", sent),
                json!({"quote":null, "comments":comments, "rest":"body"})
            );
        }
    }
    for prefix in 3997..=4002 {
        let note = format!("{}😀z", "a".repeat(prefix));
        let sent = run("write", json!({"comments":[{"quoted":"x", "note":note}], "text":""}));
        let decoded = run("read", sent);
        let kept = decoded["comments"][0]["note"].as_str().unwrap();
        assert!(note.starts_with(kept));
        assert_eq!(kept.encode_utf16().count(), if prefix == 3999 { 3999 } else { 4000 });
    }
    for spaces in 0..=5 {
        let message = format!("\n\n{}> first\n\n> second\n\ntail", " ".repeat(spaces));
        let split = run("read", json!({"message":message}));
        if spaces > 3 {
            assert!(split.is_null());
        } else {
            assert_eq!(
                split,
                json!({"quote":"first", "comments":[], "rest":"> second\n\ntail"})
            );
        }
    }
}

fn descriptor(config: Value) -> Value {
    run(
        "descriptor",
        json!({"lang":"ja", "config":config, "defaults":{"url":SOURCE, "zh-Hans":"a", "ja":"b", "en":"c"}}),
    )
}

#[test]
fn distinguish_off_refused_and_renderable_and_check_zoom_boundaries() {
    assert_eq!(descriptor(json!({"url":" \t "})), json!({"map_tiles":{}}));
    for invalid in [
        "https:///{z}/{x}/{y}",
        "https://a@b/{z}/{x}/{y}",
        "https://[bad]/{x}/{y}/{z}",
        "https://a/{x}/{y}/%ZZ/{z}",
    ] {
        assert_eq!(
            descriptor(json!({"url":invalid})),
            json!({"map_tiles":{},"refused":true})
        );
    }
    for min in -1..=23 {
        for max in [-1, 0, 1, 9, 18, 21, 22, 23] {
            let own = descriptor(json!({"url":SOURCE,"min_zoom":min,"max_zoom":max}));
            let read = run("read_base", json!({"map_tiles":own["map_tiles"]}));
            let upper = if max == 0 { 18 } else { max };
            if min < 0 || min > upper || upper > 22 {
                assert_eq!(own, json!({"map_tiles":{},"refused":true}));
                assert!(read.is_null());
            } else {
                assert_eq!(read["minZoom"], min);
                assert_eq!(read["maxZoom"], upper);
                assert_eq!(read["attribution"], "b");
                assert_eq!(read["coords"], "wgs84");
                assert_eq!(own["map_tiles"].get("min_zoom").is_none(), min == 0);
            }
        }
    }
    let a = descriptor(json!({"url":SOURCE}));
    let b = descriptor(json!({"url":format!(" {SOURCE} "), "attribution":" new "}));
    assert_eq!(a["map_tiles"]["tiles"], b["map_tiles"]["tiles"]);
    assert_eq!(b["map_tiles"]["attribution"], "new");
    assert_eq!(a["map_tiles"]["tiles"], "/api/v1/map-tiles/{z}/{x}/{y}?v=571889df2fce");
}

#[test]
fn descriptor_config_follows_go_but_zoom_hints_follow_web() {
    assert_eq!(descriptor(json!({"URL":""})), json!({"map_tiles":{}}));
    assert_eq!(descriptor(json!({"URL":SOURCE,"COORDS":"other"}))["refused"], true);
    assert_eq!(descriptor(json!(null)), descriptor(json!({})));
    assert_eq!(descriptor(json!({"url":null,"coords":"future"})), descriptor(json!({})));
    let base = r#"{"operation":"read_base","input":{"map_tiles":{"tiles":"/api/{x}/{z}/{y}","min_zoom":0.9999999999999999,"max_zoom":1.9999999999999998}}}"#;
    let result: Value = serde_json::from_str(&map_tiles::project_json(base).unwrap()).unwrap();
    assert_eq!(result["minZoom"], 0);
    assert_eq!(result["maxZoom"], 18);
    let raw = json!({"tiles":"/api/{x}/{z}/{y}","max_zoom":0});
    assert_eq!(run("read_base", json!({"map_tiles":raw}))["maxZoom"], 0);
}

#[test]
fn base_reads_only_last_fields_and_keeps_sorted_wire_spelling() {
    for stale in ["null", "[]", "1e400", r#""wrong""#, "{}"] {
        let raw = format!(
            r#"{{"operation":"read_base","input":{{"map_tiles":{{"tiles":{stale},"min_zoom":{stale},"coords":{stale},"attribution":{stale},"\u0074iles":"/api/{{x}}/{{y}}/{{z}}","coords":"gcj02","min_zoom":2,"attribution":" \u00e9 "}}}}}}"#
        );
        assert_eq!(
            map_tiles::project_json(&raw).unwrap(),
            r#"{"attribution":"é","coords":"gcj02","maxZoom":18,"minZoom":2,"tiles":"/api/{x}/{y}/{z}"}"#
        );
        let invalid = raw.replacen(r#""coords":"gcj02""#, r#""coords":"gcj02","tiles":null"#, 1);
        assert_eq!(map_tiles::project_json(&invalid).unwrap(), "null");
    }
    for piece in ["{x}", "{z}", "{y}", "{", "é", "%2{x}", "#a%zz"] {
        let template = format!("https://tiles.example.com/{{z}}/{piece}/{{x}}/{{y}}/{{x}}");
        let value = descriptor(json!({"url":template}));
        if piece.contains("%zz") {
            assert_eq!(value["refused"], true);
        } else {
            assert_eq!(value["source"], template);
        }
    }
}

#[test]
fn inclusive_shift_and_exclusion_edges_and_bounded_round_trips() {
    for (lat, lon, inside) in [
        (29.5297, 73.1246, true),
        (29.5297, 73.12459999, false),
        (22.284305, 105.0, false),
        (22.28430501, 105.0, true),
        (50.325122, 119.127197, false),
        (50.325122, 119.12719701, true),
    ] {
        assert_eq!(run("is_shifted", json!({"lat":lat,"lon":lon})), inside);
    }
    for lat in (0..=60).step_by(2) {
        for lon in (60..=150).step_by(2) {
            let point = json!({"lat":lat,"lon":lon});
            let shifted = run("gcj02", point.clone());
            close(&run("from_gcj02", shifted), &point, 1e-7);
        }
    }
}

#[test]
fn reject_invalid_shapes_including_non_string_tags_and_non_finite_coordinates() {
    for op in ["read", "write", "outcome", "settle", "descriptor", "gcj02"] {
        for raw in [
            "null",
            "[",
            "[]",
            "{}",
            "{\"input\":{}}",
            "{\"operation\":\"other\",\"input\":{}}",
        ] {
            assert!(reader(op)(raw).is_err());
        }
        for input in [json!(null), json!([]), json!({}), json!(1)] {
            assert!(reader(op)(&json!({"operation":op,"input":input}).to_string()).is_err());
        }
    }
    for raw in [
        r#"{"operation":{"read":null},"input":{"message":"x"}}"#,
        r#"{"operation":"read","input":{"message":"a","message":"b"}}"#,
        r#"{"operation":"write","input":{"comments":[{"quoted":"x","note":"","code":[]}],"text":""}}"#,
        r#"{"operation":"write","input":{"comments":[{"quoted":"","note":"","code":{"file":"x","from":0,"to":1},"element":{"url":"y","selector":"z"}}],"text":""}}"#,
    ] {
        assert!(comments::project_json(raw).is_err());
    }
    for input in [
        json!({"route":"answer","op_id":ID,"status":600}),
        json!({"route":"answer","op_id":"bad","status":200}),
        json!({"route":"message","op_id":ID,"status":404,"delivered":{"none":null}}),
        json!({"route":"answer","op_id":ID,"status":409,"code":["assistant_offline"]}),
    ] {
        assert!(todo_writes::project_json(&json!({"operation":"outcome","input":input}).to_string()).is_err());
    }
    for invalid in ["1e400", "true", "null", "\"1\"", "[]", "{}"] {
        assert!(
            map_tiles::project_json(&format!(
                r#"{{"operation":"gcj02","input":{{"lat":{invalid},"lon":0}}}}"#
            ))
            .is_err()
        );
    }
}
