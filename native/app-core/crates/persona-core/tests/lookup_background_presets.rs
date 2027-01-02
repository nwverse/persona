//! The name manifest pins coverage. Only expanded requests cross the replay boundary.

#![cfg(feature = "lookup-background-presets")]

use std::collections::BTreeSet;

use persona_core::{REPLAY_LIMIT, main_chat_background, onboard_presets, people_lookup_bounds};
use serde_json::{Value, json};

type Reader = fn(&str) -> Result<String, &'static str>;
const MANIFEST: &str = include_str!("../../../tests/lookup_background_presets_manifest.json");

fn rows(raw: &str, section: &str, names: &Value, count: usize) -> Vec<Value> {
    let doc: Value = serde_json::from_str(raw).unwrap();
    if section != "cases" || doc.get("version").is_some() {
        assert_eq!(doc["version"], 1);
    }
    let cases = doc[section].as_array().unwrap();
    let actual: Vec<_> = cases.iter().map(|r| r["name"].as_str().unwrap()).collect();
    assert_eq!(actual.len(), count);
    assert_eq!(actual.iter().collect::<BTreeSet<_>>().len(), count);
    assert_eq!(&json!(actual), names);
    cases.clone()
}

fn replay(project: Reader, input: Value) -> Value {
    serde_json::from_str(&project(&input.to_string()).unwrap()).unwrap()
}

fn expand(v: &Value) -> Value {
    match v {
        Value::Array(items) => Value::Array(items.iter().map(expand).collect()),
        Value::Object(fields) if fields.contains_key("repeat") => {
            let suffix = v["repeat"]
                .as_str()
                .unwrap()
                .repeat(v["count"].as_u64().unwrap() as usize);
            json!(v["prefix"].as_str().unwrap().to_owned() + &suffix)
        }
        Value::Object(fields) => Value::Object(fields.iter().map(|(k, v)| (k.clone(), expand(v))).collect()),
        _ => v.clone(),
    }
}

fn lookup(operation: &str, input: Value) -> Value {
    replay(
        people_lookup_bounds::project_json,
        json!({"operation":operation, "input":input}),
    )
}

#[test]
fn all_three_bounds_have_independent_fixture_results() {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    let doc = include_str!("../../../../../spec/fixtures/people-lookup-bounds/cases.json");
    let suites = &manifest["people_lookup_bounds"];
    assert_eq!(suites.as_object().unwrap().len(), 3);
    for (op, count) in [("parse_href", 17), ("client_wire", 6), ("provider_wire", 7)] {
        for row in rows(doc, &format!("{op}_cases"), &suites[op], count) {
            let got = lookup(op, expand(&row["input"]));
            assert_eq!(got, expand(&row["expected"]), "{}", row["name"]);
        }
    }
}

#[test]
fn href_decodes_utf8_once_before_counting_scalars() {
    let parse = |href: &str| lookup("parse_href", json!({"href":href}));
    for (plain, escaped) in [
        ("a", "%61"),
        ("é", "%C3%A9"),
        ("€", "%e2%82%ac"),
        ("😀", "%F0%9F%98%80"),
    ] {
        for n in 0..=130 {
            let id = plain.repeat(n);
            for (source, limit) in [("", 128), ("a/", 109), ("dir/", 107)] {
                let query = format!("persona://person/{source}{id}");
                let encoded = format!("PERSONA://PERSON/{}{}", source.to_uppercase(), escaped.repeat(n));
                let expected = if (1..=limit).contains(&n) {
                    json!({"query":query,"source":source.strip_suffix('/')})
                } else {
                    Value::Null
                };
                assert_eq!(parse(&query), expected);
                assert_eq!(parse(&encoded), expected);
            }
        }
    }
    assert_eq!(
        parse(" persona://person/Ab_Z-9/x+%2520 "),
        json!({"query":"persona://person/ab_z-9/x+%20","source":"ab_z-9"})
    );
    for path in [
        "%",
        "%0",
        "%GG",
        "%FF",
        "%ED%A0%80",
        "%C0%80",
        "%F0%9F%98",
        "a%00b",
        "%0aA",
        "a%0D",
        "a%09b",
        "a%7fb",
        "a\n",
        "\ra",
        "a\0b",
        "a#b",
        "a?b",
        "_dir/id",
        "/id",
        "abc/",
        "a/b/c",
        "a b",
    ] {
        assert_eq!(parse(&format!("persona://person/{path}")), Value::Null, "{path}");
    }
}

#[test]
fn bounded_rewrites_preserve_order_and_never_double_wrap() {
    for n in 1..=130 {
        let id = "😀".repeat(n);
        let src = format!("persona://person/{id}");
        for modern in [true, false] {
            let mut expected = vec![];
            if n <= if modern { 111 } else { 128 } {
                expected.push(if modern { src.as_str() } else { id.as_str() });
            }
            expected.push("sibling");
            assert_eq!(
                lookup(
                    "client_wire",
                    json!({"queries":[src,"sibling",src," sibling ","a\nb"],"supports_sourceless_uri":modern})
                ),
                json!({"wire_queries":expected})
            );
        }
        let provider = |query: &str| {
            lookup(
                "provider_wire",
                json!({"prefixes":["/","a\0b","dir"," GH "],"target_source":"gh","query":query}),
            )
        };
        let wire = format!("persona://person/GH/{id}");
        let expected = json!({"ok":n<=108,"wire_query":if n<=108 {wire.as_str()} else {""}});
        for q in [&src, &id, &wire] {
            assert_eq!(provider(q), expected);
        }
    }
    for q in ["@handle", "dir:id", "PERSONA://PERSON/src/id"] {
        assert_eq!(
            lookup(
                "provider_wire",
                json!({"query":q,"prefixes":["dir"],"target_source":"dir"})
            ),
            json!({"ok":true,"wire_query":q})
        );
    }
}

#[test]
fn provider_prefers_a_simple_fold_match_without_expanding_or_normalizing_the_alias() {
    for (prefix, target, matched) in [
        ("ä", "Ä", true),
        ("Σ", "ς", true),
        ("K", "k", true),
        ("ſ", "S", true),
        ("\u{1fd3}", "\u{390}", true),
        ("\u{1fe3}", "\u{3b0}", true),
        ("\u{fb05}", "\u{fb06}", true),
        ("ı", "I", false),
        ("İ", "i", false),
        ("ß", "ss", false),
        ("ß", "ẞ", true),
        ("\u{200b}", "", false),
        ("\u{180e}", "", false),
    ] {
        let wire = lookup(
            "provider_wire",
            json!({
                "prefixes":["first",prefix],"target_source":target,"query":"persona://person/id"
            }),
        );
        let selected = if matched { prefix } else { "first" };
        assert_eq!(wire["wire_query"], format!("persona://person/{selected}/id"));
    }
}

#[test]
fn every_owner_signal_vetoes_every_detachable_fixture() {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    let doc = include_str!("../../../../../spec/fixtures/main-chat-background/cases.json");
    for row in rows(doc, "cases", &manifest["main_chat_background"], 46) {
        let classify = |evidence| replay(main_chat_background::project_json, evidence);
        let evidence = &row["evidence"];
        assert_eq!(classify(evidence.clone()), row["expect"], "{}", row["name"]);
        if row["expect"] == "" {
            continue;
        }
        for key in [
            "owner_subscribed",
            "owner_quoted",
            "owner_request_context",
            "historical_card_answer",
            "absorbed_owner_message",
            "waiting_on_owner",
            "needs_attention",
            "supervision_user",
            "wake",
            "has_ask_user",
            "has_notify_user",
            "has_urgent_call",
            "has_terminal_error_or_refusal",
            "has_user_facing_task_review",
            "has_user_facing_ask_escalate",
        ] {
            let mut signal = evidence.clone();
            signal[key] = json!(true);
            assert_eq!(classify(signal), "", "{} / {key}", row["name"]);
        }
    }
}

#[test]
fn internal_receipts_require_full_proof_and_correct_provenance() {
    let detach = |mut extra: Value| {
        extra["has_items"] = json!(true);
        extra["source_kind"] = json!("conversation");
        replay(main_chat_background::project_json, extra)
    };
    let proof = r#"{"background":true,"message":"ok"}"#;
    for suffix in ["", " ", "{}", "trailing"] {
        let expected = if suffix.trim().is_empty() { "conversation" } else { "" };
        assert_eq!(
            detach(json!({"ask_escalate_receipt":format!("{proof}{suffix}")})),
            expected
        );
        assert_eq!(
            detach(json!({"task_review_verdict":"accepted","task_review_receipt":format!("{proof}{suffix}")})),
            expected
        );
    }
    let marker = r#"{"background":{"$serde_json::private::RawValue":"true"}}"#;
    let bad_header = "Created At: 2026-01-01t00:00:00z\nCompleted At: 2026-01-01t00:00:01z\n";
    for extra in [
        json!({"task_review_verdict":"accepted"}),
        json!({"task_review_verdict":"accepted","task_review_receipt":marker}),
        json!({"ask_escalate_receipt":marker}),
        json!({"ask_escalate_receipt":format!("{bad_header}{proof}")}),
        json!({"task_plan_receipt":r#"{"state":"open","opaque":1e999}"#}),
        json!({"ask_escalate_receipt":r#"{"background":true,"error":""}"#}),
        json!({"task_review_verdict":"accepted","task_review_receipt":r#"{"background":true,"x":1,"\u0078":2}"#}),
        json!({"task_review_verdict":"parked","task_review_receipt":r#"{"OWNER_ACTION":true}"#}),
        json!({"task_plan_receipt":r#"{"Needs_Start":true}"#}),
        json!({"legacy_fold_tool_names":["persona.phone_notify"],"unrecovered_error":"none"}),
        json!({"legacy_fold_tool_names":vec!["Read";10],"unrecovered_error":"none"}),
    ] {
        assert_eq!(detach(extra), "");
    }
    assert_eq!(
        detach(json!({"legacy_fold_tool_names":["ask_user"],"owner_alert":"none"})),
        "conversation"
    );
    assert_eq!(detach(json!({"reply_text":"A quote: API Error: 403"})), "conversation");
    assert_eq!(
        replay(
            main_chat_background::project_json,
            json!({"has_items":true,"source_kind":"future","injected_state":"supervise"})
        ),
        ""
    );
}

#[test]
fn preset_catalog_diff_is_ordered_and_idempotent() {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    let doc = include_str!("../../../../../spec/fixtures/onboard-presets/cases.json");
    for mut row in rows(doc, "cases", &manifest["onboard_presets"], 7) {
        let fields = row.as_object_mut().unwrap();
        let name = fields.remove("name").unwrap();
        let expected = match fields.remove("expected_error") {
            Some(code) => json!({"error":code}),
            None => json!({"changes":fields.remove("expected").unwrap()}),
        };
        let project = onboard_presets::project_json;
        let bytes = project(&row.to_string()).unwrap();
        assert_eq!(serde_json::from_str::<Value>(&bytes).unwrap(), expected, "{name}");
        if let Some(before) = row.get_mut("before").and_then(Value::as_array_mut) {
            before.reverse();
        }
        assert_eq!(project(&row.to_string()).unwrap(), bytes, "{name}");
    }
    let keys = [
        "assistant.task_workspace_preference",
        "assistant.auto_supervision_mode",
        "assistant.autopull_idle_directions",
    ];
    for preset in ["daily", "development", "multi_machine", "read_only"] {
        for mask in 0..8 {
            let settings: Vec<_> = keys
                .iter()
                .zip([
                    json!({"kind":"text","text":"prefer-new"}),
                    json!({"kind":"text","text":"off"}),
                    json!({"kind":"boolean","boolean":true}),
                ])
                .enumerate()
                .filter(|(i, _)| mask & (1 << i) != 0)
                .map(|(_, (key, value))| json!({"key":key,"value":value}))
                .rev()
                .collect();
            let mut request = json!({"preset":preset,"enabled":true,"request_changes":settings});
            let diff = replay(onboard_presets::project_json, request.clone());
            let changes = diff["changes"].as_array().unwrap();
            assert_eq!(changes.len(), 3);
            let mut after = vec![];
            for (key, change) in keys.iter().zip(changes) {
                assert_eq!(change["key"], *key);
                assert!(change.get("before").is_none());
                after.push(json!({"key":key,"value":change["after"]}));
            }
            request["before"] = json!(after);
            assert_eq!(replay(onboard_presets::project_json, request), json!({"changes":[]}));
        }
    }
}

#[test]
fn feature_precedes_validation_and_only_known_typed_overrides_are_admitted() {
    let preview = |input| replay(onboard_presets::project_json, input);
    let invalid = json!({"error":"invalid"});
    let unavailable = json!({"error":"unavailable"});
    assert_eq!(preview(json!({"preset":"future"})), unavailable);
    assert_eq!(preview(json!({"preset":"future","enabled":true})), invalid);
    let key = "assistant.autopull_idle_directions";
    let value = json!({"kind":"boolean"});
    let change = json!({"key":key,"value":value});
    for overrides in [
        json!([change, change]),
        json!([{"key":"modules","value":value}]),
        json!([{"key":key,"value":{"kind":"text","text":"off"}}]),
        json!([{"key":key,"value":{"kind":"unset"}}]),
    ] {
        assert_eq!(
            preview(json!({"preset":"daily","enabled":true,"request_changes":overrides})),
            invalid
        );
    }
    assert_eq!(
        preview(json!({"preset":"daily","enabled":true,"before":[{"key":key,"value":{"kind":"future"}}]})),
        unavailable
    );
    let bytes = onboard_presets::project_json(r#"{"preset":"daily","enabled":true}"#).unwrap();
    assert_eq!(
        bytes,
        concat!(
            r#"{"changes":[{"key":"assistant.task_workspace_preference","after":{"kind":"text","text":"prefer-existing"}},"#,
            r#"{"key":"assistant.auto_supervision_mode","after":{"kind":"text","text":"outcomes"}},"#,
            r#"{"key":"assistant.autopull_idle_directions","after":{"kind":"boolean","boolean":false}}]}"#
        )
    );
}

#[test]
fn borrowed_and_escaped_queries_count_scalars_after_the_same_rewrite() {
    for n in 105..=130 {
        let text = "é".repeat(n);
        let id = format!("persona://person/{text}");
        let input = json!({"operation":"client_wire", "input":{"queries":[id, text, "x", "\u{feff}x", "a\0b"]}});
        let want = if n <= 128 { json!([text, "x"]) } else { json!(["x"]) };
        let expected = json!({"wire_queries":want}).to_string();
        let read = people_lookup_bounds::project_json;
        let raw = input.to_string();
        assert_eq!(read(&raw).unwrap(), expected);
        assert_eq!(read(&raw.replacen('é', "\\u00e9", 1)).unwrap(), expected);
        let scoped = lookup(
            "provider_wire",
            json!({"prefixes":["first","T"],"target_source":"t","query":id}),
        );
        assert_eq!(scoped["ok"], n <= 109);
        let href = lookup("parse_href", json!({"href":format!("PERSONA://PERSON/T/%20{text}%20")}));
        assert_eq!(!href.is_null(), n <= 109);
    }
}

#[test]
fn receipt_keys_preserve_both_duplicate_proof_and_last_non_null_owner_rules() {
    for escaped in ["note", r"no\u0074e"] {
        for n in [0, 1, 32, 256] {
            let metadata = (0..n).map(|i| format!(r#","k{i}":1e400"#)).collect::<String>();
            let proof = format!(r#"{{"background":true{metadata},"note":null}}"#);
            assert_eq!(
                replay(
                    main_chat_background::project_json,
                    json!({"has_items":true,
                "source_kind":"conversation","task_review_verdict":"accepted","task_review_receipt":proof})
                ),
                "conversation"
            );
            let receipt = format!(r#"{{"background":true{metadata},"note":null,"{escaped}":true}}"#);
            let evidence = json!({"has_items":true,"source_kind":"conversation","task_review_verdict":"accepted",
                                  "task_review_receipt":receipt});
            assert_eq!(replay(main_chat_background::project_json, evidence), "");
        }
    }
    for (token, expected) in [("false", "conversation"), ("null", ""), ("true", "")] {
        let receipt = format!(r#"{{"NEEDS_START":true,"need\u017f_start":{token}}}"#);
        assert_eq!(
            replay(
                main_chat_background::project_json,
                json!({"has_items":true,
            "source_kind":"conversation","task_plan_receipt":receipt})
            ),
            expected
        );
    }
}

#[test]
fn preset_slots_validate_displaced_rows_and_keep_only_the_last_stored_value() {
    let read = onboard_presets::project_json;
    let key = "assistant.auto_supervision_mode";
    let setting = |text: &str| json!({"key":key,"value":{"kind":"text","text":text}});
    for n in [1, 3, 32, 512] {
        let mut before = vec![setting(""); n];
        before.push(setting("<&>\u{2028}"));
        let mut input = json!({"preset":"daily","enabled":true,"before":before});
        let raw = read(&input.to_string()).unwrap();
        assert!(raw.contains(r"\u003c\u0026\u003e\u2028"));
        input["request_changes"] = json!([setting("off"), setting("off")]);
        assert_eq!(replay(read, input.clone()), json!({"error":"invalid"}));
        input["enabled"] = json!(false);
        assert_eq!(replay(read, input.clone()), json!({"error":"unavailable"}));
        input["before"][0]["value"]["text"] = json!(false);
        assert!(read(&input.to_string()).is_err());
    }
}

#[test]
fn malformed_requests_never_look_like_a_negative_answer() {
    let readers: [(Reader, &str, &str); 3] = [
        (
            people_lookup_bounds::project_json,
            r#"{"operation":"parse_href","input":{"href":"😀"}}"#,
            r#"{"operation":"parse_href","input":{"href":"a","href":"b"}}"#,
        ),
        (
            main_chat_background::project_json,
            r#"{"has_items":false}"#,
            r#"{"has_items":true,"has_items":false}"#,
        ),
        (
            onboard_presets::project_json,
            r#"{"preset":"daily"}"#,
            r#"{"preset":"daily","before":[["modules",{}]]}"#,
        ),
    ];
    for (project, valid, invalid) in readers {
        for raw in ["{", "{}", "[]", "true", "{}{}", "null", invalid] {
            assert!(project(raw).is_err(), "{raw}");
        }
        let expected = project(valid).unwrap();
        assert!(project(&valid.replacen('{', r#"{"expected":null,"#, 1)).is_err());
        let mut padded = valid.to_owned() + &" ".repeat(REPLAY_LIMIT - valid.len());
        assert_eq!(project(&padded).unwrap(), expected);
        padded.push(' ');
        assert!(project(&padded).is_err());
    }
}
