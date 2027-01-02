//! Shared host expectations are expanded without calling Rust. The matrices below
//! assert independent invariants outside those examples, including malformed input.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::{REPLAY_LIMIT, inbox_sources, provider_import_link, session_info};
use serde_json::{Value, json};

type Project = fn(&str) -> Result<String, &'static str>;

fn reader(op: &str) -> Project {
    match op {
        "detail" | "errors" | "server" => session_info::project_json,
        "encode" | "links" => provider_import_link::project_json,
        "presence" | "options" => inbox_sources::project_json,
        _ => panic!("unknown suite"),
    }
}

fn run(op: &str, input: Value) -> Value {
    let raw = reader(op)(&json!({"operation":op, "input":input}).to_string()).unwrap();
    serde_json::from_str(&raw).unwrap()
}

#[test]
fn all_53_session_61_provider_and_7_source_cases() {
    let output = Command::new("python3")
        .args(["-I", "../../tests/session_provider_inbox_cases.py"])
        .stderr(Stdio::inherit())
        .output()
        .unwrap();
    assert!(output.status.success());
    let doc: Value = serde_json::from_slice(&output.stdout).unwrap();
    let manifest: Value =
        serde_json::from_str(include_str!("../../../tests/session_provider_inbox_manifest.json")).unwrap();
    assert_eq!(doc["names"], manifest);
    assert_eq!(doc["cases"].as_object().unwrap().len(), 7);
    for (op, count) in [
        ("detail", 21),
        ("errors", 18),
        ("server", 14),
        ("encode", 7),
        ("links", 54),
        ("presence", 6),
        ("options", 1),
    ] {
        let rows = doc["cases"][op].as_array().unwrap();
        let names: Vec<_> = rows.iter().map(|row| row["name"].as_str().unwrap()).collect();
        assert_eq!(rows.len(), count);
        assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(json!(names), manifest[op]);
        for (i, row) in rows.iter().enumerate() {
            let request = &row["input"];
            assert_eq!(request["operation"], op);
            let result = reader(op)(&request.to_string()).unwrap();
            let actual: Value = serde_json::from_str(&result).unwrap();
            assert_eq!(actual, row["expected"], "{op}/{i}");
            if i == 0 {
                let mut padded = request.to_string();
                padded.push_str(&" ".repeat(REPLAY_LIMIT - padded.len()));
                assert_eq!(reader(op)(&padded).unwrap(), result);
                padded.push(' ');
                assert!(reader(op)(&padded).is_err());
            }
        }
        println!("{op}: {count}/{count}");
    }
}

fn target() -> Value {
    json!({"machine_id":"m", "session_id":"s"})
}

fn server(body: &Value) -> Value {
    run(
        "server",
        json!({"target":target(), "owner":"mgr", "listed":false, "raw_body":body}),
    )
}

fn detail(body: &Value) -> Value {
    run("detail", json!({"target":target(), "lookup":true, "body":body}))
}

fn history() -> Value {
    json!({"machine_id":"m", "session_id":"s", "status":"offline", "archived":false,
           "can_fork":true,"transcript_path":"/work/history", "history_unavailable":false,
           "capabilities":{"read":true, "send":false}})
}

#[test]
fn mismatches_win_before_tombstones_and_archive_or_history() {
    for (key, wrong) in [
        ("machine_id", json!("other")),
        ("session_id", json!("other")),
        ("machine_id", json!(false)),
        ("session_id", json!(0)),
        ("session_id", json!("")),
    ] {
        for deleted in [false, true] {
            for status in ["offline", "deleted", "working"] {
                for archived in [false, true] {
                    let mut body = history();
                    body[key] = wrong.clone();
                    body["deleted"] = json!(deleted);
                    body["status"] = json!(status);
                    body["archived"] = json!(archived);
                    assert_eq!(detail(&body), json!({"outcome":"non_detail"}));
                    for listed in [false, true] {
                        let mut request = json!({"target":target(),"listed":listed,"owner":"owner","raw_body":body});
                        if listed {
                            request["row"] = json!({"machine_id":"m","session_id":"s","archived":true});
                        }
                        assert_eq!(
                            run("server", request),
                            json!({"outcome":"identity_mismatch", "http_status":502, "code":"invalid_session_info"})
                        );
                    }
                }
            }
        }
    }
}

#[test]
fn only_read_survives_history_recovery_and_only_exact_agent_snapshots_open() {
    for field in [
        "send",
        "interrupt",
        "approve",
        "terminal",
        "attach",
        "modes",
        "model",
        "close",
        "rename",
        "queue_edit",
        "queue_send_now",
        "rewind",
        "rewind_code",
        "edit_in_place",
        "answer_questions",
        "permission_modes",
        "takeover",
        "claude_takeover",
        "future",
    ] {
        for value in [
            json!(true),
            json!(["x"]),
            json!({"running":false}),
            json!("true"),
            json!(1),
        ] {
            let mut body = history();
            body["capabilities"][field] = value;
            assert_eq!(detail(&body)["outcome"], "non_detail");
            let row = &server(&body)["body"];
            let accepted = detail(row);
            assert_eq!(accepted["outcome"], "found_unlisted");
            assert_eq!(accepted["row"]["can_fork"], false);
            assert_eq!(accepted["row"]["unlisted"], true);
            for (name, flag) in accepted["row"]["capabilities"].as_object().unwrap() {
                assert_eq!(flag, &(name == "read"));
            }
        }
    }
    for machine in [None, Some(json!("")), Some(json!("m")), Some(Value::Null)] {
        for assistant in [true, false] {
            let mut row = json!({"session_id":"s","assistant":assistant,"archived":true});
            if let Some(mid) = &machine {
                row["machine_id"] = mid.clone();
            }
            let got = detail(&row);
            if assistant {
                assert_eq!(got, json!({"outcome":"non_detail"}));
            } else {
                assert_eq!(got["outcome"], "found_archived");
                assert_eq!(got["row"]["machine_id"], "m");
            }
        }
    }
}

#[test]
fn only_a_readable_confirmed_404_can_request_a_prefix() {
    for status in [200, 400, 403, 404, 405, 410, 429, 500, 501, 502, 599] {
        for body in [
            "",
            "[]",
            "null",
            "42",
            "false",
            "{",
            "{}{}",
            r#"{"code":false}"#,
            r#"{"code":0}"#,
            r#"{"code":"not_found "}"#,
            r#"{"code":null}"#,
            r#"{"code":""}"#,
            r#"{"session_id":"other"}"#,
            r#"{"machine_id":"bad","code":"conversation_deleted"}"#,
            r#"{"code":"not_found","code":"not_found"}"#,
        ] {
            let got = run("errors", json!({"target":target(),"status":status,"body":body}));
            assert_eq!(got["allow_prefix"], false);
            assert_eq!(
                got["outcome"],
                if matches!(status, 405 | 501) {
                    "non_detail"
                } else {
                    "error"
                }
            );
        }
        for code in [
            None,
            Some("not_found"),
            Some("conversation_deleted"),
            Some("session_hidden"),
            Some("future"),
        ] {
            for confirmed in [true, false] {
                for reason in ["no_transcript", "unknown_session"] {
                    let mut body = json!({"confirmed_missing":confirmed,"reason":reason});
                    if let Some(c) = code {
                        body["code"] = json!(c);
                    }
                    let got = run(
                        "errors",
                        json!({"target":target(),"status":status,"body":body.to_string()}),
                    );
                    let allow = status == 404
                        && matches!(code, None | Some("not_found"))
                        && confirmed
                        && reason == "unknown_session";
                    assert_eq!(got["allow_prefix"], allow);
                    assert_eq!(got["outcome"] == "not_found", allow);
                    assert_eq!(
                        got["outcome"] == "deleted",
                        matches!(status, 404 | 410) && code == Some("conversation_deleted")
                    );
                    assert_eq!(got["code"].as_str(), code);
                }
            }
        }
    }
}

#[test]
fn only_verified_history_overrides_the_node_and_newer_activity_unhides_it() {
    for status in [
        json!("offline"),
        json!(""),
        json!("working"),
        json!("new"),
        json!(0),
        Value::Null,
    ] {
        for path in ["", "/work/log"] {
            for unavailable in [true, false] {
                let mut body = history();
                body["status"] = status.clone();
                body["transcript_path"] = json!(path);
                body["history_unavailable"] = json!(unavailable);
                let got = server(&body);
                if (status == "" || status == "offline") && !path.is_empty() && !unavailable {
                    assert_eq!(got["outcome"], "synthesized_unlisted");
                    assert_eq!(got["body"]["title"], "s");
                } else {
                    assert_eq!(got["outcome"], "passthrough");
                    assert_eq!(got["body"], body);
                }
            }
        }
    }
    for (when, hidden) in [
        ("", true),
        ("2026-01-01T00:00:00Z", true),
        ("2026-01-01T01:00:00+01:00", true),
        ("2026-01-01T00:00:00.000000001Z", false),
    ] {
        for listed in [true, false] {
            let mut request = json!({"target":target(),"owner":"mgr","listed":listed,"raw_body":history(),
                                    "deleted_ledger":{"s":"2026-01-01T00:00:00Z"}});
            if listed {
                request["row"] = json!({"session_id":"s","archived":true,"status":"offline","updated_at":when});
            } else {
                request["raw_body"]["last_activity"] = json!(when);
            }
            let got = run("server", request);
            assert_eq!(got["outcome"] == "hidden", hidden);
        }
    }
}

#[test]
fn the_client_fills_a_sparse_machine_and_zero_archive_time_does_not_override_the_node() {
    for id in [None, Some(""), Some("m")] {
        let mut row = json!({"session_id":"s","archived":true});
        if let Some(mid) = id {
            row["machine_id"] = json!(mid);
        }
        let snapshot = run(
            "server",
            json!({"target":target(),"owner":"mgr","listed":true,
            "row":row,"call_error":{"code":"not_found"}}),
        );
        assert_eq!(snapshot["outcome"], "archived_snapshot");
        assert_eq!(snapshot["body"]["machine_id"], id.unwrap_or_default());
        assert_eq!(detail(&snapshot["body"])["row"]["machine_id"], "m");
        for when in [
            "0001-01-01T00:00:00Z",
            "0001-01-01T01:00:00+01:00",
            "2026-03-02T12:00:00Z",
        ] {
            row["archive_changed_at"] = json!(when);
            let node_time = "2026-01-01T00:00:00Z";
            let overlay = run(
                "server",
                json!({"target":target(),"owner":"mgr","listed":true,
                "row":row,"raw_body":{"session_id":"s","archive_changed_at":node_time}}),
            );
            assert_eq!(overlay["outcome"], "archived_overlay");
            assert_eq!(
                overlay["body"]["archive_changed_at"],
                if when.starts_with("0001") { node_time } else { when }
            );
        }
    }
}

fn encode(provider: Value) -> Value {
    run("encode", json!({"provider":provider}))
}

fn paste(text: &str) -> Value {
    run("links", json!({"text":text}))
}

#[test]
fn broken_escapes_and_unknown_version_bytes_have_distinct_notes() {
    for (version, code) in [
        ("%FF", "link_version"),
        ("%FF%30", "link_version"),
        ("%z", "link_invalid"),
        ("%FF%", "link_invalid"),
    ] {
        for text in [
            format!("persona://provider/import?v={version}&data=e30"),
            format!("https://example.invalid/#import=e30&v={version}"),
        ] {
            assert_eq!(paste(&text)["notes"], json!([{"code":code}]));
        }
    }
    let p = json!({"name":"Example","source":"persona","base_url":"https://example.invalid/$API"});
    let encoded = encode(p);
    let text = format!("https://example.invalid/#{}", encoded["fragment"].as_str().unwrap());
    assert_eq!(
        paste(&text),
        json!({"format":"link","drafts":[],"notes":[{"code":"url_shell", "name":"Example"}]})
    );
    for name in ["sk-example-only", "https://example.invalid", "Copied PLACEHOLDER"] {
        let encoded = run(
            "encode",
            json!({"provider":{"name":name,"source":"persona",
            "base_url":"https://example.invalid/$API"},"key":"PLACEHOLDER"}),
        );
        let text = format!("https://example.invalid/#{}", encoded["fragment"].as_str().unwrap());
        assert_eq!(
            paste(&text),
            json!({"format":"link","drafts":[],"notes":[{"code":"url_shell"}]})
        );
    }
}

#[test]
fn encoding_preserves_order_and_excludes_stored_keys_on_every_carrier() {
    for (kind, api) in [("launcher", "messages"), ("api", "chat"), ("api", "responses")] {
        for (n, expected_chars) in [(0, 5), (1, 6), (58, 59), (59, 59), (60, 60), (61, 60)] {
            let name = format!("{}😀tail", "x".repeat(n));
            let p = json!({"name":"gw","source":"persona","base_url":"https://example.invalid/",
                "kind":kind,"api":api,"api_key":"PLACEHOLDER","display_name":name,"model":" b ",
                "models":[{"id":" a "},{"id":"b","tool_calls":false,"efforts":["low","future","low"]},{"id":"b "}]});
            let encoded = encode(p);
            let title = encoded["payload"]["name"].as_str().unwrap();
            assert!(title.encode_utf16().count() <= 60 && name.starts_with(title));
            assert_eq!(title.chars().count(), expected_chars);
            assert!(encoded["payload"].get("auth").is_none());
            let data = encoded["fragment"].as_str().unwrap().strip_prefix("import=").unwrap();
            assert!(
                data.bytes()
                    .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
            );
            for prefix in [
                "CINDY://provider/import?v=1&data=",
                "persona://provider/import?%76=1&data=",
                "HtTPs://example.invalid/#imp%6frt=",
            ] {
                let opened = paste(&format!("{prefix}{data}"));
                let draft = &opened["drafts"][0];
                assert_eq!(draft["models"], json!(["b", "a"]));
                assert_eq!(draft["model"], "b");
                assert_eq!(draft["api_key"], "");
                assert_eq!(draft["display_name"], title);
                assert_eq!(draft["api"], api);
                assert_eq!(draft["kind"], kind);
            }
        }
    }
}

#[test]
fn model_budget_falls_back_as_a_whole_and_notes_never_echo_bad_data() {
    for (n, fields, fit) in [
        (256, 0, "full"),
        (257, 0, "none"),
        (200, 100, "ids"),
        (200, 200, "ids"),
        (200, 250, "none"),
    ] {
        let models: Vec<_> = (0..n)
            .map(|i| json!({"id":format!("m{i}{}","i".repeat(fields/2)),"name":"n".repeat(fields)}))
            .collect();
        let out = encode(
            json!({"name":"gw","source":"persona","kind":"api","api":"chat","base_url":"https://example.invalid","models":models}),
        );
        assert_eq!(out["fit"], fit);
        assert!(out["fragment"].as_str().unwrap().len() <= 32768);
    }
    for suffix in [
        "v=1&data=PLACEHOLDER%zz",
        "v=PLACEHOLDER&data=x",
        "v=1&data=x#PLACEHOLDER",
        "v=1&data=PLACEHOLDER\nmore",
    ] {
        let got = paste(&format!("persona://provider/import?{suffix}"));
        assert_eq!(got["format"], "link");
        assert_eq!(got["drafts"], json!([]));
        assert_eq!(got["notes"].as_array().unwrap().len(), 1);
        assert!(!got.to_string().contains("PLACEHOLDER"));
    }
}

#[test]
fn retained_visibility_is_independent_for_each_source_and_choices_keep_order() {
    for a in 0..4 {
        let offers = json!({"a":a&1 != 0,"b":a&2 != 0});
        for b in 0..4 {
            let stored = json!({"a":b&1 != 0,"b":b&2 != 0});
            let out = run("presence", json!({"offers":offers,"stored_sources":stored}));
            assert_eq!(out, json!({"a":(a|b)&1 != 0,"b":(a|b)&2 != 0}));
        }
        for unknown in [json!({"offers":offers}), json!({"offers":offers,"stored_sources":null})] {
            assert_eq!(run("presence", unknown), json!({"a":true,"b":true}));
        }
    }
    let value = run(
        "options",
        json!({"source_options":[null, 0, {"source":" "}, {"source":" a "},
        {"source":"a","name":"later"}, {"source":"a","source_label":" b "}, {"source":"d","name":" Label "}]}),
    );
    assert_eq!(
        value,
        json!([
            {"source":"a","source_label":"","name":"","display_label":"a"},
            {"source":"a","source_label":"b","name":"","display_label":"b"},
            {"source":"d","source_label":"","name":"Label","display_label":"Label"}
        ])
    );
}

#[test]
fn borrowed_choices_preserve_joined_keys_and_fallback_on_open_rows() {
    for label in ["tag", "\0", "part\0two", "🦀"] {
        let joined = format!("b\0{label}");
        for reverse in [false, true] {
            let mut rows = vec![
                json!({"source":" a\0b ", "source_label":label, "name":" first "}),
                json!({"source":"a", "source_label":joined, "name":" second "}),
            ];
            if reverse {
                rows.reverse();
            }
            let expected = run("options", json!({"source_options":rows}));
            assert_eq!(expected.as_array().unwrap().len(), 1);
            assert_eq!(expected[0]["display_label"], if reverse { "second" } else { "first" });
            rows[0]["extra"] = json!([false]);
            rows.push(json!({"source":7}));
            assert_eq!(run("options", json!({"source_options":rows})), expected);
        }
    }
    let raw = r#"{"operation":"options","input":{"source_options":[{"source":"a","name":"old","name":7}]}}"#;
    assert_eq!(
        inbox_sources::project_json(raw).unwrap(),
        r#"[{"source":"a","source_label":"","name":"","display_label":"a"}]"#
    );
}

#[test]
fn copied_models_and_errors_decode_escaped_and_literal_fields_identically() {
    let provider = r#"{"operation":"encode","input":{"provider":{"name":"example","source":"persona","kind":"api","api":"chat","base_url":"https://example.invalid","models":[{"id":"first","name":"First"},{"id":"second"}]}}}"#;
    let error = r#"{"operation":"errors","input":{"target":{"machine_id":"m","session_id":"s"},"status":404,"body":"missing"}}"#;
    for (project, input, from, to) in [
        (
            provider_import_link::project_json as Project,
            provider,
            "first",
            r"f\u0069rst",
        ),
        (provider_import_link::project_json, provider, "First", r"\u0046irst"),
        (session_info::project_json, error, "missing", r"miss\u0069ng"),
    ] {
        assert_eq!(project(input).unwrap(), project(&input.replace(from, to)).unwrap());
    }
}

#[test]
fn invalid_envelopes_are_not_business_refusals() {
    for op in ["detail", "errors", "server", "encode", "links", "presence", "options"] {
        for input in ["[]", "{}", "null", "{", "{}{}", "true"] {
            let json = format!(r#"{{"operation":"{op}","input":{input}}}"#);
            assert!(reader(op)(&json).is_err(), "{op}");
        }
        for raw in [
            r#"{"operation":"unknown","input":{}}"#,
            r#"{"operation":{"options":null},"input":{"source_options":[]}}"#,
            r#"{"operation":"links","operation":"links","input":{"text":""}}"#,
            r#"{"operation":"links","input":{"text":"","text":""}}"#,
        ] {
            assert!(reader(op)(raw).is_err());
        }
    }
    let wrong_word = r#"{"operation":"encode","input":{"provider":{"name":"example","models":[{"id":"a","efforts":[{"low":null}]}]}}}"#;
    assert!(provider_import_link::project_json(wrong_word).is_err());
    assert_eq!(
        server(&Value::Null),
        json!({"outcome":"passthrough","http_status":200,"body":null})
    );
    let json = r#"{"operation":"detail","input":{"target":{"machine_id":"m","session_id":"s"},"lookup":true,"body":{"machine_id":"m","session_id":"s","archived":false,"status":"offline","capabilities":{"read":true,"send":true,"send":false}}}}"#;
    assert_eq!(session_info::project_json(json).unwrap(), r#"{"outcome":"non_detail"}"#);
}
