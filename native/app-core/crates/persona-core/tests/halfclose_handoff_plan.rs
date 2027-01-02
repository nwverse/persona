//! Replay the published results without sending the fixture identity or answer to the core.
#![cfg(feature = "halfclose-handoff-plan")]

use persona_core::{REPLAY_LIMIT, handoff_todo_sync, plan_snapshot, port_halfclose};
use serde_json::{Value, json};
use std::collections::BTreeSet;

type Reader = fn(&str) -> Result<String, &'static str>;
const EOF: &str = r#"{"t":"eof"}"#;

fn read(reader: Reader, input: Value) -> Value {
    serde_json::from_str(&reader(&input.to_string()).unwrap()).unwrap()
}

#[test]
fn all_original_cases_in_order() {
    let parse = |text: &str| serde_json::from_str::<Value>(text).unwrap();
    let manifest = parse(include_str!("../../../tests/halfclose_handoff_plan_manifest.json"));
    let port = parse(include_str!(
        "../../../../../spec/fixtures/port-halfclose/control_frames.json"
    ));
    let handoff = parse(include_str!(
        "../../../../../spec/fixtures/handoff-todo-sync/cases.json"
    ));
    let plan = parse(include_str!("../../../../../spec/fixtures/plan-snapshot/cases.json"));
    assert_eq!(port["version"], 1);
    assert_eq!(port["subprotocol"], "persona-port-halfclose.1");
    assert_eq!(port["eof_message"], EOF);
    assert_eq!(port["max_bytes"], port_halfclose::CONTROL_MAX_BYTES);
    assert_eq!(handoff["grace_ms"], handoff_todo_sync::LEGACY_GRACE_MS);
    assert_eq!(plan["version"], 1);
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    let names = &manifest["port_halfclose"];
    assert_eq!(names.as_object().unwrap().len(), 2);
    for (reader, cases, expected_names, operation, count) in [
        (
            port_halfclose::project_json as Reader,
            &port["control_cases"],
            &names["control"],
            "control",
            20,
        ),
        (
            port_halfclose::project_json,
            &port["sequence_cases"],
            &names["sequence"],
            "sequence",
            5,
        ),
        (
            handoff_todo_sync::project_json,
            &handoff["cases"],
            &manifest["handoff_todo_sync"],
            "",
            11,
        ),
        (
            plan_snapshot::project_json,
            &plan["cases"],
            &manifest["plan_snapshot"],
            "",
            7,
        ),
    ] {
        let rows = cases.as_array().unwrap();
        let ids: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
        assert_eq!(ids.len(), count);
        assert_eq!(ids.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(&json!(ids), expected_names);
        for row in rows {
            let input = match operation {
                "control" => json!({"operation":operation,"input":row["input"]}),
                "sequence" => json!({"operation":operation,"input":row["frames"]}),
                _ => row["input"].clone(),
            };
            assert_eq!(read(reader, input), row["expected"], "{}", row["name"]);
            assert!(reader(&row.to_string()).is_err());
        }
    }
}

#[test]
fn exactly_one_decoded_member_and_a_byte_bound_on_the_original_message() {
    use port_halfclose::is_write_eof;
    for key in ["t", r"\u0074"] {
        for value in ["eof", r"\u0065o\u0066", r"e\u006Ff"] {
            let object = format!(r#"{{"{key}":"{value}"}}"#);
            for ws in [" ", "\n", "\r", "\t", "\u{b}", "\u{a0}", "\u{feff}", "💡"] {
                for n in 0..=257 {
                    let frame = format!("{}{object}", ws.repeat(n));
                    let valid = (n == 0 || matches!(ws, " " | "\n" | "\r" | "\t")) && frame.len() <= 256;
                    assert_eq!(is_write_eof(frame.as_bytes()), valid);
                }
            }
            for extra in [r#""t":"eof""#, r#""\u0074":"eof""#, r#""other":0"#] {
                let doubled = format!("{{{extra},{}", &object[1..]);
                assert!(!is_write_eof(doubled.as_bytes()));
            }
        }
    }
    for bad in [
        r#"["eof"]"#,
        r#"{"t":true}"#,
        r#"{"t":null}"#,
        r#"{"t":["eof"]}"#,
        r#"{"t":{"$serde_json::private::RawValue":"\"eof\""}}"#,
        r#"{"t":"eof"} 0"#,
        r#"{"t":"eof",}"#,
    ] {
        assert!(!is_write_eof(bad.as_bytes()));
    }
    assert!(!is_write_eof(b"{\"t\":\"eof\"}\xff"));
}

#[test]
fn every_short_stream_forwards_only_the_initial_binary_prefix() {
    let frames = [
        json!({"kind":"binary","payload":"💡\0"}),
        json!({"kind":"binary","payload":""}),
        json!({"kind":"text","payload":EOF}),
        json!({"kind":"text","payload":"bad"}),
        json!({"kind":"text","payload":format!("{EOF}{}", " ".repeat(246))}),
    ];
    for n in 0..=5 {
        for mut id in 0..frames.len().pow(n) {
            let indices: Vec<_> = (0..n)
                .map(|_| {
                    let index = id % frames.len();
                    id /= frames.len();
                    index
                })
                .collect();
            let input: Vec<_> = indices.iter().map(|&i| &frames[i]).collect();
            let prefix = indices.iter().take_while(|&&i| i < 2).count();
            let data = "💡\0".repeat(indices[..prefix].iter().filter(|&&i| i == 0).count());
            let eof = indices.get(prefix) == Some(&2);
            let abort = prefix + usize::from(eof) < indices.len();
            assert_eq!(
                read(
                    port_halfclose::project_json,
                    json!({"operation":"sequence","input":input})
                ),
                json!({"data":data,"eof_delivered":eof,"abort":abort}),
                "{indices:?}"
            );
        }
    }
}

#[test]
fn legacy_proof_can_never_override_a_lagging_watermark() {
    for bits in 0..32 {
        let (loaded, refreshing, refetched, placement, named) = (
            bits & 1 != 0,
            bits & 2 != 0,
            bits & 4 != 0,
            bits & 8 != 0,
            bits & 16 != 0,
        );
        let marks = [None, Some(0), Some(1), Some(u64::MAX - 1), Some(u64::MAX)];
        for entry in marks {
            for list in marks {
                for elapsed in [-1, 0, 1999, 2000, 2001, i64::MAX] {
                    let got = read(
                        handoff_todo_sync::project_json,
                        json!({
                            "todo_id":named.then_some("todo-1"), "placement_wait":if placement { " reason " } else { "\u{feff}\n" },
                            "loaded":loaded, "refresh_pending":refreshing, "legacy_refetch_done":refetched,
                            "entry_write_seq":entry, "synced_write_seq":list, "legacy_elapsed_ms":elapsed,
                        }),
                    );
                    let legacy = entry.unwrap_or_default() == 0 || list.unwrap_or_default() == 0;
                    let proof = if legacy {
                        refetched && elapsed >= 2000
                    } else {
                        list >= entry
                    };
                    let gone = !placement && named && loaded && !refreshing && proof;
                    let state = if placement {
                        "placement_wait"
                    } else if gone {
                        "gone"
                    } else {
                        "starting"
                    };
                    assert_eq!(got, json!({"state":state,"gone":gone}));
                }
            }
        }
    }
}

fn revisions(calls: Vec<Value>) -> Vec<Value> {
    read(plan_snapshot::project_json, json!({"calls":calls}))["plan_snapshots"]
        .as_array()
        .unwrap()
        .clone()
}

fn call(tool: &str, input: Value, result: Value) -> Value {
    json!({"tool_use_id":"use", "tool":tool, "input":input, "result":result})
}

#[test]
fn failed_replacements_and_rejected_updates_never_partially_change_a_later_revision() {
    let create = call(
        "TaskCreate",
        json!({"subject":"old", "activeForm":"doing"}),
        json!("Task #a-1 created successfully"),
    );
    let show = call(
        "TaskUpdate",
        json!({"taskId":"a-1", "status":"in_progress"}),
        json!("ok"),
    );
    let want = revisions(vec![create.clone(), show.clone()]);
    let mut invalid = vec![
        call("TaskList", json!({}), json!("#a-1 [completed] wrong\n#2 [bad] bad")),
        call("TaskList", json!({}), json!(r#"[{"id":1,"subject":"new"},{"id":2}]"#)),
        call(
            "TodoWrite",
            json!({"todos":[{"content":"new"},{"content":" "}]}),
            json!("ok"),
        ),
        call("Other", json!({"taskId":"a-1"}), json!("ok")),
    ];
    for result in [
        Value::Null,
        json!(" Task #a-1 not found "),
        json!(r#"{"success":false}"#),
        json!(r#"{"error":false}"#),
        json!(r#"{"success":false,"\ud800":null}"#),
        json!(r#"{"\udc01":42,"error":"failed"}"#),
    ] {
        invalid.push(call(
            "TaskUpdate",
            json!({"taskId":"a-1", "subject":"lost", "status":"deleted"}),
            result,
        ));
    }
    for tool in ["TaskCreate", "TaskUpdate", "TaskList", "TodoWrite"] {
        let mut failed = call(
            tool,
            json!({"taskId":"a-1", "plan":[], "todos":[]}),
            json!("Plan updated"),
        );
        failed["is_error"] = json!(true);
        invalid.push(failed);
    }
    for bad in invalid {
        let got = revisions(vec![create.clone(), bad.clone(), show.clone()]);
        assert_eq!(got, [want[0].clone(), Value::Null, want[1].clone()], "{bad}");
    }
}

#[test]
fn list_replacement_preserves_survivor_order_and_counts_past_the_visible_prefix() {
    for len in [0, 1, 99, 100, 101, 112] {
        let rows: Vec<_> = (0..len)
            .map(|i| {
                json!({"id":i, "subject":format!("step {i}"),
            "status":if i + 1 == len {"in_progress"} else {"completed"}})
            })
            .collect();
        let reversed: Vec<_> = (0..len)
            .rev()
            .map(|i| json!({"id":i, "subject":"do not replace"}))
            .collect();
        let plans = revisions(vec![
            call("TaskList", json!({}), json!(json!(rows).to_string())),
            call("TaskList", json!({}), json!(json!({"tasks":reversed}).to_string())),
        ]);
        let shown = &plans[0];
        assert_eq!(shown, &plans[1]);
        assert_eq!(shown["total"], len);
        assert_eq!(shown["done"], (len - 1).max(0));
        assert_eq!(shown["items"].as_array().unwrap().len(), (len as usize).min(100));
        if len != 0 {
            assert_eq!(shown["current"], format!("step {}", len - 1));
        }
    }
}

#[test]
fn current_and_display_text_have_different_unicode_and_line_limits() {
    for n in [119, 120, 121, 399, 400, 401] {
        let text = "💡".repeat(n);
        let plans = revisions(vec![call(
            "TaskCreate",
            json!({"subject":format!(" {text} "),
            "activeForm":format!("  {text}\r\nnext"), "status":"in_progress"}),
            json!(r#"{"task":{"id":1}}"#),
        )]);
        let row = &plans[0]["items"][0];
        let clipped = |limit: usize| format!("{}…", "💡".repeat(limit - 1));
        assert_eq!(plans[0]["current"], if n > 120 { clipped(120) } else { text.clone() });
        assert_eq!(row["subject"], if n > 400 { clipped(400) } else { text.clone() });
        assert_eq!(
            row["active_form"],
            if n + 6 > 400 {
                clipped(400)
            } else {
                format!("{text}\r\nnext")
            }
        );
    }
}

#[test]
fn confirmed_codex_updates_normalize_before_deduplication_and_clear_explicitly() {
    let input = json!({"plan":[{"step":"first","status":"completed"},{"step":"second","status":"inProgress"}]});
    let mut alias = input.clone();
    alias["plan"][1]["status"] = json!("in_progress");
    let ack = json!({"content":" Plan updated\n", "success":true});
    let clear = call("update_plan", json!({"plan":[]}), ack.clone());
    let revisions = revisions(vec![
        call("functions.update_plan", input.clone(), ack.clone()),
        call("update_plan", alias, json!("Plan updated")),
        call(
            "update_plan",
            json!({"plan":[]}),
            json!({"content":"Plan updated", "success":false}),
        ),
        call("update_plan", json!({"plan":[]}), json!("Plan updated!")),
        call(
            "update_plan",
            json!({"plan":[{"step":"bad","status":"other"}]}),
            ack.clone(),
        ),
        call(
            "update_plan",
            json!({"plan":[{"step":" ","status":"pending"}]}),
            ack.clone(),
        ),
        call("update_plan", input.clone(), ack.clone()),
        clear.clone(),
        clear,
        call("update_plan", input, ack),
    ]);
    assert_eq!(
        revisions[0],
        json!({"current":"second","done":1,"total":2,"items":[
        {"id":"todo:0","subject":"first","status":"completed"},
        {"id":"todo:1","subject":"second","status":"in_progress"}]})
    );
    assert!(revisions[1..7].iter().all(Value::is_null));
    assert_eq!(revisions[7], json!({"items":[],"done":0,"total":0}));
    assert!(revisions[8].is_null());
    assert_eq!(revisions[9], revisions[0]);
}

#[test]
fn rollout_fields_merge_in_wire_order_and_rejected_receipts_cannot_clear_the_plan() {
    let aliases = r#"{"calls":[{"tool_use_id":"a","tool":"update_plan","result":{"content":"Plan updated"},
        "input":{"plan":[{"step":"first","status":"pending"}],"Plan":[{"status":"completed"}]}}]}"#;
    let got: Value = serde_json::from_str(&plan_snapshot::project_json(aliases).unwrap()).unwrap();
    assert_eq!(
        got["plan_snapshots"][0],
        json!({"done":1,"total":1,"items":[
        {"id":"todo:0","subject":"first","status":"completed"}]})
    );
    let update = call(
        "update_plan",
        json!({"plan":[{"step":"work","status":"pending"}]}),
        json!("Plan updated"),
    );
    let mut failed = call("update_plan", json!({"plan":[]}), json!("Plan updated"));
    failed["is_error"] = json!(true);
    let unrelated = call(
        "TaskCreate",
        json!({"subject":"ignored"}),
        json!("Task #1 created successfully"),
    );
    let history = revisions(vec![update.clone(), failed, unrelated, update]);
    assert_eq!(history[0]["total"], 1);
    assert!(history[1..].iter().all(Value::is_null));
}

#[test]
fn timestamp_wrappers_and_repeated_plan_fields_match_the_node() {
    let doc: Value = serde_json::from_str(include_str!("../../../tests/plan_receipts_manifest.json")).unwrap();
    let cases = doc["cases"].as_array().unwrap();
    assert_eq!(cases.len(), 9);
    for case in cases {
        // Parsing the request as a Value first would discard the earlier plan members.
        let raw = case["raw"].as_str().unwrap();
        let actual: Value = serde_json::from_str(&plan_snapshot::project_json(raw).unwrap()).unwrap();
        assert_eq!(actual, case["expected"], "{}", case["name"]);
    }
}

#[test]
fn replay_envelopes_are_strict_and_bounded_separately_from_protocol_answers() {
    for (reader, raw, bad) in [
        (
            port_halfclose::project_json as Reader,
            r#"{"operation":"control","input":"bad"}"#,
            r#"{"operation":"sequence","input":[{"kind":{"binary":null},"payload":""}]}"#,
        ),
        (
            handoff_todo_sync::project_json,
            r#"{"loaded":false}"#,
            r#"{"loaded":true,"entry_write_seq":-1}"#,
        ),
        (
            plan_snapshot::project_json,
            r#"{"calls":[]}"#,
            r#"{"calls":[["id","TaskList",{},"[]",false]]}"#,
        ),
    ] {
        for bad in [
            bad,
            "null",
            "[]",
            "{",
            "{}",
            &format!("{raw}{{}}"),
            &format!("{{{},{}", &raw[1..raw.len() - 1], &raw[1..]),
        ] {
            assert!(reader(bad).is_err(), "{bad}");
        }
        let padded = format!("{raw}{}", " ".repeat(REPLAY_LIMIT - raw.len()));
        assert_eq!(reader(&padded).unwrap(), reader(raw).unwrap());
        assert!(reader(&(padded + " ")).is_err());
    }
}

#[test]
fn repeated_full_revisions_stop_at_the_reply_budget() {
    let list = vec![json!({"id":"x".repeat(100_000),"subject":"long id"})];
    let mut calls = vec![call("TaskList", json!({}), json!(json!(list).to_string()))];
    calls.extend(vec![call("TaskUpdate", json!({"taskId":"2"}), json!("ok")); 90]);
    let raw = json!({"calls":calls}).to_string();
    assert!(raw.len() < REPLAY_LIMIT);
    assert_eq!(plan_snapshot::project_json(&raw), Err("plan_snapshot: reply too large"));
}
