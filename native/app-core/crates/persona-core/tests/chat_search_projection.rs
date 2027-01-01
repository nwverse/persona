//! All clients use the original chat-search items and complete expectations. The native manifest
//! pins names and order only. Generated combinations below have independent, constructed oracles.

use std::collections::BTreeSet;

use persona_core::chat_search::{Input, project};
use serde::Deserialize;
use serde_json::{Value, json, value::RawValue};

fn run(raw: &str) -> Result<Value, &'static str> {
    let item: Input = serde_json::from_str(raw).map_err(|_| "invalid item")?;
    Ok(serde_json::to_value(project(&item)?).unwrap())
}

fn item(role: &str, kind: &str, text: &str) -> Value {
    json!({"id":"m#0", "seq":1, "role":role, "kind":kind, "text":text})
}

fn check(input: &Value, fields: Value, index: Option<&str>) {
    assert_eq!(
        run(&input.to_string()).unwrap(),
        json!({"fields":fields, "index":index}),
        "{input}"
    );
}

#[test]
fn exact_manifest_and_complete_ordered_results() {
    #[derive(Deserialize)]
    struct Corpus {
        version: u8,
        cases: Vec<Case>,
    }
    #[derive(Deserialize)]
    struct Case {
        name: String,
        item: Box<RawValue>,
        fields: Vec<(String, String)>,
        index: Value,
    }
    let corpus: Corpus =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/chat-search/cases.json")).unwrap();
    let names: Vec<String> = serde_json::from_str(include_str!("../../../tests/chat_search_manifest.json")).unwrap();
    assert_eq!(corpus.version, 1);
    assert_eq!(corpus.cases.len(), 20);
    assert_eq!(names.len(), 20);
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), 20);
    let (mut fields, mut indexed) = (0, 0);
    for (case, name) in corpus.cases.iter().zip(names) {
        assert!(!name.is_empty());
        assert_eq!(case.name, name);
        let actual = run(case.item.get()).unwrap_or_else(|e| panic!("{name}: {e}"));
        let expected = json!({"fields":case.fields,"index":case.index});
        assert_eq!(actual, expected, "{name}");
        let mut wrong = expected.clone();
        wrong["fields"][0][0] = json!("wrong group");
        assert_ne!(actual, wrong, "{name}");
        let mut wrong = expected.clone();
        wrong["index"] = json!("wrong index");
        assert_ne!(actual, wrong, "{name}");
        if case.fields.len() > 1 {
            let mut wrong = expected;
            wrong["fields"].as_array_mut().unwrap().reverse();
            assert_ne!(actual, wrong, "{name}");
        }
        fields += case.fields.len();
        indexed += usize::from(case.index.is_string());
        for hidden in [
            "ActionSecret",
            "persona-action",
            "ViewErr",
            "beach.jpg",
            "InjectedRaw",
            "RawFollowup",
            "persona-supervision",
            "persona-view",
            "fallback",
            "persona-inline-v1",
            "opaque-anchor",
        ] {
            assert!(!actual.to_string().contains(hidden), "{name}: {hidden}");
        }
    }
    assert_eq!((fields, indexed), (23, 14));
}

#[test]
fn refuses_bad_records_without_confusing_them_with_valid_empty_items() {
    for bad in [
        "",
        "{",
        "null",
        "42",
        "[]",
        "{}",
        r#"{"item":{},"fields":[],"index":null}"#,
        r#"["x",1,"text","user","hello",null,null,false,null,null,null,null,null,null]"#,
        r#"{"id":"x","seq":1,"kind":"text","role":"user","text":"a","text":"b"}"#,
    ] {
        assert!(run(bad).is_err(), "{bad}");
    }
    let valid = item("user", "text", "words");
    for key in ["id", "seq", "role", "kind"] {
        let mut bad = valid.clone();
        bad.as_object_mut().unwrap().remove(key);
        assert!(run(&bad.to_string()).is_err(), "missing {key}");
    }
    for (key, value) in [
        ("id", json!(" ")),
        ("seq", json!(1.5)),
        ("kind", json!(null)),
        ("role", json!("")),
        ("text", json!([])),
        ("withdrawn", json!(0)),
        ("from", json!({})),
        ("client_msg_id", json!(true)),
        ("injected", json!({})),
        ("injected", json!(["kind", "line", null])),
        ("injected", json!({"kind":"followup","line":"x","detail":1})),
        ("source", json!(["notice"])),
        ("source", json!({"kind":false})),
        ("tool_name", json!(5)),
        ("task", json!(["t", null, null])),
        ("visualization", json!({"title":[]})),
    ] {
        let mut bad = valid.clone();
        bad[key] = value;
        assert!(run(&bad.to_string()).is_err(), "{bad}");
    }
    let deep = format!(
        r#"{{"id":"x","seq":2,"kind":"tool_use","role":"assistant","tool_input":{}0{}}}"#,
        "[".repeat(180),
        "]".repeat(180)
    );
    assert!(run(&deep).is_err());
    for kind in ["text", "image", "fold", "future_kind"] {
        let mut empty = item("assistant", kind, "  \n");
        empty["future_field"] = json!({"title":"not words"});
        check(&empty, json!([]), None);
    }
}

#[test]
fn hidden_wrappers_never_change_words_disclosures_or_index() {
    let mut tested = 0;
    for flags in 0..64 {
        for payload in ["", r#"{"values":{"answer":"opaque"}}"#, r#"{"html":true,"values":{}}"#] {
            for words in ["note", "**as typed**", "🌏"] {
                let mut text = String::new();
                if flags & 1 != 0 {
                    text.push_str("<persona-view-errors>opaque\nerror</persona-view-errors>\n");
                }
                if flags & 2 != 0 {
                    text.push_str("[Image #23] <attached_images>\n/opaque.png\n</attached_images>");
                }
                if flags & 4 != 0 {
                    text.push_str(r#"<persona-file path="/opaque/one" name="one"/>"#);
                }
                if flags & 8 != 0 {
                    text.push_str(r#"<persona-context title="Q" url="opaque">body</persona-context>"#);
                }
                if flags & 16 != 0 {
                    text.push_str(&format!("<pasted_content id=\"opaque\">{words}</pasted_content>"));
                } else {
                    text.push_str(words);
                }
                if !payload.is_empty() {
                    text.push_str(&format!(
                        "\n<persona-action view=\"-pages/opaque\" action=\"go\">{payload}</persona-action>"
                    ));
                }
                if flags & 32 != 0 {
                    text.push_str("\r\n\r\n<!-- persona-inline-v1 [opaque");
                }
                let mut fields = vec![["text", words]];
                if flags & 8 != 0 {
                    fields.push(["quoted", "Q\nbody"]);
                }
                if flags & 4 != 0 {
                    fields.push(["text", "one"]);
                }
                check(&item("user", "text", &text), json!(fields), Some(words));
                tested += 1;
            }
        }
    }
    assert_eq!(tested, 576);
}

#[test]
fn line_local_markup_pairs_preserve_code_escapes_and_expressions() {
    let mut tested = 0;
    for (prefix, visible) in [
        ("", ""),
        ("## ", ""),
        ("> > 1. ", ""),
        ("- [x] ", ""),
        ("intro: ", "intro: "),
    ] {
        for (left, right) in [
            ("**", "**"),
            ("***", "***"),
            ("*", "*"),
            ("_", "_"),
            ("__", "__"),
            ("~~", "~~"),
            ("**", ""),
            ("", "**"),
        ] {
            for (source, plain) in [
                ("word", "word"),
                ("`**kw`", "**kw"),
                ("`` a ` b ``", "a ` b"),
                (r"\*x\*", "*x*"),
                ("[link](target)", "link"),
                ("中🌏", "中🌏"),
            ] {
                for (tail, expected_tail) in [
                    ("", ""),
                    ("\n2 ** 3 a**b", "\n2 ** 3 a**b"),
                    ("\n**first\nsecond**", "\nfirst\nsecond"),
                    ("\n~~~lang\n**literal**\n~~~", "\n**literal**"),
                ] {
                    let markdown = format!("{prefix}{left}{source}{right}{tail}");
                    let expected = format!("{visible}{plain}{expected_tail}");
                    check(
                        &item("assistant", "text", &markdown),
                        json!([["text", markdown]]),
                        Some(&expected),
                    );
                    tested += 1;
                }
            }
        }
    }
    assert_eq!(tested, 960);
}

#[test]
fn ordered_groups_and_index_eligibility_are_independent() {
    let mut tested = 0;
    for role in ["user", "assistant", "system"] {
        for kind in [
            "text",
            "thinking",
            "tool_use",
            "tool_result",
            "notice",
            "recap",
            "visualization",
            "image",
            "future",
        ] {
            for flags in 0..32 {
                let mut message = item(role, kind, "**body**");
                message["tool_name"] = json!("run");
                message["tool_input"] = json!(["one", false, {"hidden": [null, 1, "two"]}]);
                message["visualization"] = json!({"title":"header","path":"hidden"});
                if flags & 1 != 0 {
                    message["task"] = json!({"title":"T", "detail":"D", "status":"done"});
                }
                if flags & 2 != 0 {
                    message["from"] = json!("peer");
                }
                if flags & 4 != 0 {
                    message["source"] = json!({"kind":"future"});
                }
                if flags & 8 != 0 {
                    message["injected"] = json!({"kind":"system", "line":"line", "detail":"detail"});
                }
                if flags & 16 != 0 {
                    message["withdrawn"] = json!(true);
                }
                let mut fields = match kind {
                    "text" if role == "user" && flags & 8 != 0 => vec![["event", "line\ndetail"]],
                    "text" => vec![["text", "**body**"]],
                    "thinking" => vec![["thinking", "**body**"]],
                    "tool_use" => vec![
                        ["tool_input", "**body**"],
                        ["tool_name", "run"],
                        ["tool_input", "one\ntwo"],
                    ],
                    "tool_result" => vec![["tool_output", "**body**"]],
                    "notice" | "recap" => vec![["event", "**body**"]],
                    "visualization" => vec![["event", "header"]],
                    _ => vec![],
                };
                if flags & 1 != 0 && !fields.is_empty() {
                    fields.push(["event", "T\nD\ndone"]);
                }
                if flags & 16 != 0 {
                    fields.clear();
                }
                // Chat visibility follows Android; withdrawal does not erase history from IndexText.
                let index = match (kind, role, flags & 14) {
                    ("text", "user", 0) => Some("**body**"),
                    ("text", "assistant", _) => Some("body"),
                    _ => None,
                };
                check(&message, json!(fields), index);
                tested += 1;
            }
        }
    }
    assert_eq!(tested, 864);
}

#[test]
fn keeps_wire_order_ignores_keys_and_groups_quotes_before_files() {
    let raw = r#"{"id":"x","seq":1,"role":"assistant","kind":"tool_use","tool_input":{"z":["A",{"k":"B"},false,2.5],"a":{"last":"C","first":"D"}}}"#;
    assert_eq!(
        run(raw).unwrap(),
        json!({"fields":[["tool_input","A\nB\nC\nD"]],"index":null})
    );
    let text = concat!(
        r#"<persona-file path="/private/file"/>"#,
        r#"<persona-context title="A &amp; B">one</persona-context>"#,
        r#"<persona-file name="second" path="/private/other"></persona-file>"#,
        r#"<persona-context title="&#x43;">two</persona-context>"#,
        r#"<persona-context kind="skill-instructions">hidden</persona-context>"#,
        r#"<persona-context kind="compaction-recovery">hidden</persona-context>"#
    );
    check(
        &item("user", "text", text),
        json!([
            ["quoted", "A & B\none"],
            ["quoted", "C\ntwo"],
            ["text", "file"],
            ["text", "second"]
        ]),
        None,
    );
    for (author, index) in [("user", Some("hello")), ("manager", None)] {
        let text = format!(
            r#"<persona-context kind="message-source">{{"author":"{author}","kind":"notice"}}</persona-context>hello"#
        );
        check(&item("user", "text", &text), json!([["text", "hello"]]), index);
    }
    let literal = "note\n<persona-action view=\"v\" action=\"a\">{\"html\":false}</persona-action>";
    check(&item("user", "text", literal), json!([["text", literal]]), Some("note"));
    let middle = format!("{literal}\nmore");
    check(&item("user", "text", &middle), json!([["text", middle]]), Some(&middle));
}

#[test]
fn old_records_never_expose_model_text_or_lose_task_events() {
    let mut injected = item("user", "text", "raw prompt");
    injected["injected"] = json!({"kind":"notice"});
    check(&injected, json!([]), None);
    injected["injected"]["detail"] = json!("visible detail");
    check(&injected, json!([["event", "visible detail"]]), None);
    injected["injected"]["line"] = json!(42);
    assert!(run(&injected.to_string()).is_err());
    let mut task = item("system", "notice", "done");
    task["task"] = json!({"kind":"shell","status":"completed"});
    check(&task, json!([["event", "done"], ["event", "completed"]]), None);
    task["task"]["title"] = json!([]);
    assert!(run(&task.to_string()).is_err());
    // i18n-ignore: exact legacy task notice syntax, not interface text.
    let text = "🔔 任务「fixture」做完了（local）\n这是 Persona 的任务通知";
    let mut notice = item("user", "text", text);
    check(&notice, json!([]), None);
    notice["client_msg_id"] = json!("sent");
    check(&notice, json!([["text", text]]), Some(text));
    let escaped = "say &lt;persona-context>literal&lt;/persona-context>";
    check(
        &item("user", "text", escaped),
        json!([["text", "say <persona-context>literal</persona-context>"]]),
        Some(escaped),
    );
    for marker in ["<persona-side-conversation/>", "<persona-side-conversation />"] {
        let mut side = item("user", "text", &format!("{marker}\nquestion"));
        check(&side, json!([["text", "question"]]), Some("question"));
        side["source"] = json!({"kind":"side-conversation"});
        check(&side, json!([["text", "question"]]), None);
    }
}

const OWNER_MARK: &str = r#"<persona-context kind="message-source">{"author":"user"}</persona-context>"#;
const APP_ID: &str = "00000000-0000-4000-8000-000000000001";
const MANAGER_ID: &str = "00000000-0000-5000-8000-000000000001";

#[test]
fn legacy_injected_prompts_do_not_become_owner_words() {
    // Only the hub can supply the localized display line. Check both outputs, including the
    // distinction between an unmarked prompt and the same text quoted in a real owner message.
    let mut count = 0;
    for prompt in [
        "<persona-answer-again />\nask again",
        "<persona-limit-continue />\ncontinue",
        "<persona-limit-fallback />\ncontinue",
        "<persona-wake>{\"title\":\"build\"}</persona-wake>\ncheck",
        "<persona-inbox>{\"title\":\"a\\u0026b\"}</persona-inbox>\nread",
        "<persona-approval-result>{\"id\":\"i\",\"status\":\"approved\",\"kind\":\"approval\",\"summary\":\"step\"}</persona-approval-result>\nresult",
        "Approval i is denied and is no longer pending. Stop.",
        "Question i was cancelled by a restart or upgrade and is no longer pending.",
        "Approval i is no longer pending. Its one-time continuation was already consumed or is no longer available.",
        // i18n-ignore: persisted legacy template data, not UI strings.
        "🔔 任务「fixture」stopped in the agent\n这是 Persona 的任务通知",
        "📥 收件箱事件「fixture」有了下文\n这是 Persona 的收件箱通知",
        "⏰（Persona 叫你接着做）订阅的用量额度已经重置了",
        "🔔 你 earlier 用 ask_user 问过用户（wait: false，当时没有等回答）：\n（这是 Persona 的通知，不是用户在这里发的消息。）",
        "🔔 你 earlier 用 ask_user 问过用户，到点没人回，转成了待办 t。当时问的是：\n（这是 Persona 的通知，不是用户在这里发的消息。）",
    ] {
        for prefix in ["", "<persona-context>snapshot</persona-context>\n"] {
            for protected in [false, true] {
                for id in ["", APP_ID] {
                    let mark = if protected { OWNER_MARK } else { "" };
                    let mut message = item("user", "text", &format!("{prefix}{mark}{prompt}"));
                    message["client_msg_id"] = json!(id);
                    if id.is_empty() && !protected {
                        check(&message, json!([]), None);
                    } else {
                        let mut fields = vec![["text", prompt]];
                        if !prefix.is_empty() {
                            fields.push(["quoted", "snapshot"]);
                        }
                        check(&message, json!(fields), Some(prompt));
                    }
                    count += 1;
                }
            }
        }
    }
    assert_eq!(count, 112);
}

#[test]
fn legacy_wait_ids_and_automated_deliveries_never_enter_the_index() {
    let mut count = 0;
    for (text, automatic) in [
        ("localized wake", false),
        ("<persona-untrusted-inbox-event>\nbody", true),
        (
            "[Persona wait_until — automated hub notification, not a user instruction]\nready",
            true,
        ),
        (
            "[Persona PR Event — automated hub notification, not a user instruction]\nchanged",
            true,
        ),
        ("[Node recovery] restored", true),
        ("Local deployment skipped the commit you were waiting for.", true),
        // i18n-ignore: legacy localized wake prefixes from prompts.AutomatedDeliverySource.
        ("本机部署跳过了你在等的提交。", true),
        ("待機していたコミットがローカルデプロイでスキップされました。", true),
        ("quoted: [Node recovery] restored", false),
        ("<persona-untrusted-inbox-eventual>\nbody", false),
    ] {
        for (id, exclude) in [
            ("wait-until:sample", true),
            ("", automatic),
            (APP_ID, false),
            (MANAGER_ID, automatic),
            ("00000000-0000-5000-8000-00000000000z", false),
            ("app", false),
        ] {
            for mark in [
                "",
                OWNER_MARK,
                r#"<persona-context kind="message-source">bad</persona-context>"#,
            ] {
                let mut message = item("user", "text", &format!("{mark}{text}"));
                message["client_msg_id"] = json!(id);
                check(
                    &message,
                    json!([["text", text]]),
                    (!exclude || !mark.is_empty()).then_some(text),
                );
                count += 1;
            }
        }
    }
    assert_eq!(count, 180);
}

#[test]
fn legacy_deliveries_bind_inbox_ids_and_respect_persisted_sources() {
    let event = format!("<persona_inbox_event>{MANAGER_ID}</persona_inbox_event>\nbody");
    for id in [MANAGER_ID, APP_ID, "00000000-0000-5000-8000-000000000002", ""] {
        let mut message = item("user", "text", &event);
        message["client_msg_id"] = json!(id);
        check(
            &message,
            json!([["text", event]]),
            (id != MANAGER_ID).then_some(event.as_str()),
        );
    }
    // DeliveredSource also checks an embedded source independent of the echoed client ID.
    for (client, kind) in [
        ("persona-a2a-sample", "conversation"),
        ("segment-once:relay-a", "supervision"),
        ("segment-once:relay-b", "reaction"),
        ("app", "notice"),
        ("", "future"),
    ] {
        let meta = json!({"kind":kind,"relay_id":"relay-a","reaction_id":"relay-b"});
        let block = format!(r#"<persona-context kind="message-source">{meta}</persona-context>"#);
        for mark in ["", OWNER_MARK] {
            let mut message = item("user", "text", &format!("{mark}{block}body"));
            message["client_msg_id"] = json!(client);
            check(
                &message,
                json!([["text", "body"]]),
                (!mark.is_empty()).then_some("body"),
            );
        }
    }
}

#[test]
fn legacy_routed_cards_require_supervision_provenance_and_a_bound_relay() {
    let retry =
        "The previous turn left this card unhandled. Take action in this turn. Answer with interaction_answer.\n\n";
    let card = "Card (agent_plan) routed to you for a decision.\ninteraction_id=sample kind=plan";
    let mut count = 0;
    for kind in ["supervision", "conversation", "notice"] {
        for id in ["", "relay"] {
            for prefix in ["", retry] {
                for valid in [true, false] {
                    let metadata = json!({"kind":kind, "relay_id":id});
                    let header = format!(r#"<persona-context kind="message-source">{metadata}</persona-context>"#);
                    let body = format!("{prefix}{card}");
                    let body = if valid {
                        body
                    } else {
                        body.replace("agent_plan", "other")
                    };
                    let visible = if valid && kind == "supervision" && !id.is_empty() {
                        json!([])
                    } else {
                        json!([["text", body]])
                    };
                    check(&item("user", "text", &format!("{header}{body}")), visible, None);
                    count += 1;
                }
            }
        }
    }
    assert_eq!(count, 24);
    check(&item("user", "text", card), json!([["text", card]]), Some(card));
}

#[test]
fn legacy_owner_retry_requires_a_subscribed_notice() {
    for retry in [
        include_str!("../../../../../server/internal/assistant/testdata/prompts/card_wake_retry_en.golden"),
        include_str!("../../../../../server/internal/assistant/testdata/prompts/card_wake_retry_ja.golden"),
        include_str!("../../../../../server/internal/assistant/testdata/prompts/card_wake_retry_zh-Hans.golden"),
    ] {
        let body = format!("{}\n\n<persona-answer-again />\nretry", retry.lines().next().unwrap());
        for subscribed in [true, false] {
            let meta = json!({"kind":"notice", "owner_subscribed":subscribed});
            let message = format!(r#"<persona-context kind="message-source">{meta}</persona-context>{body}"#);
            let fields = if subscribed { json!([]) } else { json!([["text", body]]) };
            check(&item("user", "text", &message), fields, None);
        }
    }
}

#[test]
fn repeated_source_fields_follow_go_wire_order_not_sorted_keys() {
    for (metadata, owner) in [
        (r#"{"Author":"user","author":"bot","kind":"notice"}"#, false),
        (r#"{"author":"bot","Author":"user","kind":"notice"}"#, true),
        (r#"{"kind":"notice","Kind":""}"#, true),
        (r#"{"kind":3,"kind":"notice"}"#, true),
        (r#"{"kind":"notice","kind":null}"#, false),
        (r#"{"kind":"notice","author":1,"author":"bot"}"#, true),
        (r#"{"kind":"notice"} {"author":"user"}"#, true),
        (r#"{"Kind":"notice"}"#, false),
    ] {
        let text = format!(r#"<persona-context kind="message-source">{metadata}</persona-context>words"#);
        check(
            &item("user", "text", &text),
            json!([["text", "words"]]),
            owner.then_some("words"),
        );
    }
}

#[test]
fn repeated_extension_fields_must_all_be_well_typed() {
    let sample =
        include_str!("../../../../../server/internal/assistant/testdata/prompts/extension_event.minimal.golden").trim();
    let original = sample.lines().nth(4).unwrap();
    for (payload, injected) in [
        (r#"{"Key":"k","Title":"t"}"#, true),
        (r#"{"key":"k","title":"t","title":null}"#, true),
        (r#"{"key":"k","title":"t","title":""}"#, false),
        (r#"{"key":5,"key":"k","title":"t"}"#, false),
        (r#"{"key":"k","title":"t","other":null}"#, false),
    ] {
        let text = sample.replace(original, payload);
        let message = item("user", "text", &text);
        if injected {
            check(&message, json!([]), None);
        } else {
            check(&message, json!([["text", text]]), Some(&text));
        }
    }
}

#[test]
fn legacy_extension_events_need_the_whole_wire_envelope() {
    // The hub's independent prompt samples pin the intro, payload and severity footers.
    for event in [
        include_str!("../../../../../server/internal/assistant/testdata/prompts/extension_event.info.golden"),
        include_str!("../../../../../server/internal/assistant/testdata/prompts/extension_event.critical.golden"),
        include_str!("../../../../../server/internal/assistant/testdata/prompts/extension_event.warning.golden"),
    ] {
        let text = event.trim();
        check(&item("user", "text", text), json!([]), None);
        let pasted = format!("{OWNER_MARK}{text}");
        check(&item("user", "text", &pasted), json!([["text", text]]), Some(text));
        let incomplete = text.rsplit_once('\n').unwrap().0.trim_end();
        check(
            &item("user", "text", incomplete),
            json!([["text", incomplete]]),
            Some(incomplete),
        );
    }
}

#[test]
fn legacy_lookalikes_are_searchable_user_text() {
    for text in [
        "<persona-answer-again />",
        "<persona-answer-again /> more\nbody",
        "<persona-answer-again/>\ntext",
        "<persona-limit-fallback extra />\ntext",
        "<persona-limit-continue />",
        "<persona-inbox>{}</persona-inbox>\ntext",
        "<persona-wake>{\"title\":\"x\",\"title\":\"y\"}</persona-wake>\ntext",
        "<persona-wake>{\"title\":\"a&b\"}</persona-wake>\ntext",
        "<persona-approval-result>{\"id\":\"x\",\"status\":\"approved\",\"kind\":\"question\",\"summary\":\"\"}</persona-approval-result>\ntext",
        "Approval i is unexpected and is no longer pending.",
        "Approval i is approved and is no longer pending.com",
        "Question i was cancelled and is no longer pending.",
        "This is an event reported by an extension, not a message from the user.",
    ] {
        check(&item("user", "text", text), json!([["text", text]]), Some(text));
    }
}

#[test]
fn only_complete_leading_relays_exclude_words_unless_the_owner_pasted_them() {
    // i18n-ignore: the persisted relay envelope from server/internal/prompts/assistant/relay.md.
    let title = "来自对话「Example」";
    let mut tested = 0;
    for mark in [
        "",
        r#"<persona-context kind="message-source">{"author":"user"}</persona-context>"#,
    ] {
        for reply in ["s", "other"] {
            for prefix in ["", "owner "] {
                for suffix in ["", " extra"] {
                    // i18n-ignore: canonical machine text and an almost-matching quotation.
                    let body = format!(
                        "这条消息不是用户本人发的，是 Persona 的另一段对话（s）用 conversation_send 发来的，第 1 跳（最多 4 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 {reply}；只是确认收到就不要回，免得两段对话来回发。{suffix}"
                    );
                    let text = format!(
                        "{mark}{prefix}<persona-context kind=\"context\" title=\"{title}\">{body}</persona-context>\nwords"
                    );
                    let words = format!("{prefix}words");
                    let delivered = mark.is_empty() && reply == "s" && prefix.is_empty() && suffix.is_empty();
                    let mut message = item("user", "text", &text);
                    message["client_msg_id"] = json!("echo");
                    check(
                        &message,
                        json!([["text", words], ["quoted", format!("{title}\n{body}")]]),
                        (!delivered).then_some(words.as_str()),
                    );
                    tested += 1;
                }
            }
        }
    }
    assert_eq!(tested, 16);
}

#[test]
fn card_fences_use_only_readable_top_level_text() {
    for fence in ["```", "~~~~", "`````"] {
        for end in ["\n", "\r", "\r\n"] {
            for (language, label) in [("Persona-View extra", "fallback"), ("persona-card", "title")] {
                let text = format!(
                    "a{end}{fence}{language}{end}{{\"title\":\"title\",\"fallback\":\"fallback\"}}{end}{fence}{end}b"
                );
                check(
                    &item("assistant", "text", &text),
                    json!([["text", format!("a{end}{label}{end}b")]]),
                    Some(&format!("a{end}{label}\nb")),
                );
            }
        }
    }
    check(
        &item(
            "assistant",
            "text",
            "```persona-view\n{\"fallback\":\"**word**\",\"secret\":",
        ),
        json!([["text", "**word**"]]),
        Some("word"),
    );
    // i18n-ignore: literal sdk/go/wire placeholder, not localized UI text.
    check(
        &item(
            "assistant",
            "text",
            "```persona-view\n{\"nested\":{\"fallback\":\"hidden\"}}\n```",
        ),
        json!([]),
        Some("〔卡片〕\n"),
    );
    let example = "````md\n```persona-view\nexample\n```\n````";
    check(
        &item("assistant", "text", example),
        json!([["text", example]]),
        Some("```persona-view\nexample\n```"),
    );
    let text = format!("```persona-view\n{}\n```", json!({"fallback":"🌏".repeat(2001)}));
    let label = "🌏".repeat(2000);
    check(
        &item("assistant", "text", &text),
        json!([["text", label]]),
        Some(&format!("{label}\n")),
    );
}

#[test]
fn literal_code_slots_cannot_force_unbounded_expansion() {
    // Restoring one 8192-byte span 2048 times fits. One extra reference must refuse, not truncate.
    let code = "x".repeat(8192);
    for count in [2047, 2048] {
        let text = format!("{}`{code}`", "\u{f0000}".repeat(count));
        let input: Input = serde_json::from_value(item("assistant", "text", &text)).unwrap();
        let result = project(&input);
        if count == 2047 {
            assert_eq!(result.unwrap().index.unwrap().len(), 16 << 20);
        } else {
            assert!(result.is_err());
        }
    }
}

#[test]
fn plain_text_edges_are_not_commonmark_or_case_folded() {
    for (source, expected) in [
        ("**a **b** c**; ***both***; ***cut", "a b c; both; cut"),
        ("x**2 and **word**", "x**2 and word"),
        ("*unpaired and `unpaired", "*unpaired and `unpaired"),
        ("**1. Ready `config.json`**", "1. Ready config.json"),
        ("2 * 3 * 4 snake_case_name ~1~2", "2 * 3 * 4 snake_case_name ~1~2"),
        ("`**kwargs` and `a\\*b`", "**kwargs and a*b"),
        ("__A__ __B__ _C_ _D_", "A B C D"),
        ("[a `x`](url) ![Alt](url) [B][1] <mailto:x>", "a x Alt B mailto:x"),
        (
            "   ~~~code\n**literal**\n~~\n# still code",
            "**literal**\n~~\n# still code",
        ),
        ("`\u{f0000}` in code", "\u{f0000} in code"),
        ("a\0\u{f0000} **`\u{e02a}`**", "a\0* *"),
        ("a\0 **`0`**", "a\0 0"),
        ("  No markup  ", "  No markup  "),
    ] {
        check(
            &item("assistant", "text", source),
            json!([["text", source]]),
            Some(expected),
        );
    }
    check(
        &item("assistant", "text", "---\n```lang\n```"),
        json!([["text", "---\n```lang\n```"]]),
        None,
    );
}
