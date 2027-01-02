//! Pin the shared contract independently of the native implementation. Every operation is exercised
//! through the same decoder the hosts use. The products below also cover inputs outside the corpus.

use std::collections::{BTreeMap, BTreeSet};

use persona_core::tool_names::{Input, Projection, project, project_json};
use serde_json::{Value, json};

const CASES: &str = include_str!("../../../../../spec/fixtures/tool-names/cases.json");
const NAMES: &str = include_str!("../../../tests/tool_names_manifest.json");

fn run(request: Value) -> Value {
    let result = project_json(&request.to_string()).unwrap_or_else(|err| panic!("{err}: {request}"));
    serde_json::from_str(&result).unwrap()
}

fn check(kind: &str, input: impl Into<Value>) -> Value {
    run(json!({"check":kind,"input":input.into()}))
}

fn row(tool: &str, input: &Value) -> Value {
    run(json!({"check":"tool_subject","tool":tool,"input":input}))
}

fn command(tool: &str, input: &Value) -> Value {
    run(json!({"check":"command_line","tool":tool,"input":input}))
}

fn exact(cases: &[Value], names: &[String]) -> bool {
    names.len() == 81
        && names.iter().all(|s| !s.is_empty())
        && names.iter().collect::<BTreeSet<_>>().len() == 81
        && cases
            .iter()
            .map(|c| c["name"].as_str())
            .eq(names.iter().map(|n| Some(n.as_str())))
}

#[test]
fn exact_manifest_and_complete_results() {
    let doc: Value = serde_json::from_str(CASES).unwrap();
    assert_eq!(doc["version"], 1);
    let cases = doc["cases"].as_array().unwrap();
    let mut names: Vec<String> = serde_json::from_str(NAMES).unwrap();
    assert!(exact(cases, &names));
    names.swap(0, 1);
    assert!(!exact(cases, &names));
    names[1] = names[0].clone();
    assert!(!exact(cases, &names));
    assert!(!exact(cases, &names[1..]));
    let mut counts = BTreeMap::new();
    for case in cases {
        *counts.entry(case["check"].as_str().unwrap()).or_insert(0) += 1;
        let mut request = case.as_object().unwrap().clone();
        let name = request.remove("name").unwrap();
        let expected = request.remove("expected").unwrap();
        let actual = run(Value::Object(request));
        assert_eq!(actual, expected, "{name}");
        let mut wrong = expected;
        match &mut wrong {
            Value::Array(a) if a.len() > 1 => a.swap(0, 1),
            Value::Array(a) => a.push(Value::Null),
            Value::String(s) => s.push('!'),
            Value::Null => wrong = json!(""),
            _ => panic!("unexpected result type for {name}"),
        }
        assert_ne!(actual, wrong, "{name}");
    }
    assert_eq!(
        counts,
        BTreeMap::from([
            ("humanize", 12),
            ("server_name", 8),
            ("mcp_label", 7),
            ("table_name", 3),
            ("subject", 7),
            ("tool_subject", 31),
            ("command_line", 6),
            ("arguments", 7)
        ])
    );
    println!("tool-names 81/81: {counts:?}");
}

#[test]
fn reject_malformed_envelopes_without_echoing_input_or_confusing_absence() {
    for bad in [
        "",
        "{",
        "null",
        "{}",
        r#"["humanize", "x"]"#,
        r#"{"input":"x"}"#,
        r#"{"check":"unknown","input":"private"}"#,
        r#"{"check":0,"input":"abc"}"#,
        r#"{"check":{"humanize":null},"input":"x"}"#,
        r#"{"check":"humanize","input":false}"#,
        r#"{"check":"mcp_label","input":null}"#,
        r#"{"check":"table_name","input":[]}"#,
        r#"{"check":"server_name","input":{}}"#,
        r#"{"check":"subject"}"#,
        r#"{"check":"tool_subject","input":{}}"#,
        r#"{"check":"tool_subject","tool":3,"input":{}}"#,
        r#"{"check":"command_line","tool":"Bash"}"#,
        r#"{"check":"command_line","tool":null,"input":{}}"#,
        r#"{"check":"arguments","input":{},"skipping":[1]}"#,
        r#"{"check":"arguments","input":{},"skipping":null}"#,
        r#"{"check":"arguments","input":{},"skipping":"x"}"#,
        r#"{"check":"subject","input":{},"skipping":[]}"#,
        r#"{"check":"subject","input":{},"tool":"Bash"}"#,
        r#"{"check":"subject","input":{},"expected":"private"}"#,
        r#"{"check":"subject","input":{},"input":{}}"#,
        r#"{"check":"subject","check":"arguments","input":{}}"#,
        r#"{"check":"arguments","input":{"x":1e999}}"#,
        r#"{"check":"arguments","input":{"x":[-1e-999]}}"#,
        r#"{"check":"subject","input":{},"name":"not a request field"}"#,
        r#"{"check":"arguments","input":{},"skipping":[],"skipping":[]}"#,
        r#"{"check":"tool_subject","input":{},"tool":"Read","tool":"Bash"}"#,
        r#"{"check":"subject","input":["\uDFFF"]}"#,
        r#"{"check":"subject","input":{}} {}"#,
    ] {
        assert!(serde_json::from_str::<Input>(bad).is_err(), "{bad}");
        assert_eq!(project_json(bad), Err("tool_names: invalid request"), "{bad}");
    }
    assert_eq!(
        project_json(r#"{"check":"mcp_label","input":"Bash"}"#),
        Ok("null".into())
    );
    assert_eq!(project_json(r#"{"check":"subject","input":null}"#), Ok("\"\"".into()));
    assert_eq!(project_json(r#"{"check":"arguments","input":null}"#), Ok("[]".into()));
}

#[test]
fn words_and_server_prefixes() {
    let mut count = 0;
    for spelling in [
        "API", "AI", "AWS", "CI", "CLI", "CSV", "DevTools", "DNS", "GCP", "GitHub", "GitLab", "GraphQL", "HTML",
        "HTTP", "HTTPS", "ID", "IDs", "IDE", "iOS", "JSON", "LLM", "LSP", "macOS", "MCP", "OAuth", "OpenAI", "PDF",
        "PR", "PRs", "SDK", "SQL", "SSH", "UI", "URI", "URL", "URLs", "YouTube",
    ] {
        let lower = spelling.to_lowercase();
        for sep in ["_", "-", ".", "/", ":", " ", "_-:."] {
            let base = format!("{lower}{sep}build");
            assert_eq!(
                check("humanize", format!("{sep}{base}{sep}")),
                format!("{spelling} build")
            );
            assert_eq!(check("humanize", format!("get{sep}{lower}")), format!("Get {spelling}"));
            for prefix in ["", "plugin_", "claude_ai_", "plugin_claude_ai_"] {
                let server = format!("{prefix}{base}_{}_BUILD", lower.to_uppercase());
                assert_eq!(check("server_name", server), format!("{spelling} Build"));
                count += 1;
            }
        }
    }
    assert_eq!(count, 1036);
    for (prefix, shown) in [("get", "Get"), ("WIP", "WIP"), ("v2", "V2"), ("界_", "界")] {
        for (suffix, words) in [
            ("ServerStart", "server start"),
            ("BuildURL", "build URL"),
            ("Foo2Bar", "foo2 bar"),
        ] {
            assert_eq!(
                check("humanize", format!("{prefix}{suffix}")),
                format!("{shown} {words}")
            );
        }
    }
    assert_eq!(check("server_name", "plugin_"), "Plugin");
    assert_eq!(check("server_name", "claude_ai_"), "Claude AI");
    assert_eq!(check("server_name", "plugin_foo_foo_bar"), "Foo Foo Bar");
}

#[test]
fn server_identity_precedes_every_builtin_table() {
    let input = json!({"title":"subject", "command":"details", "file_path":"/src/special", "taskId":"3"});
    let mut count = 0;
    for (server, shown) in [
        ("github", "GitHub"),
        ("plugin_api_api", "API"),
        ("cloud__persona", "Cloud Persona"),
        ("relay__mcp__files", "Relay MCP Files"),
        ("persona__nested", "Persona Nested"),
        ("relay__mcp__persona", "Relay MCP Persona"),
    ] {
        for (tool, words) in [
            ("Bash", "Bash"),
            ("PowerShell", "Power shell"),
            ("Monitor", "Monitor"),
            ("Read", "Read"),
            ("TaskUpdate", "Task update"),
            ("TaskList", "Task list"),
            ("ReportFindings", "Report findings"),
        ] {
            let full = format!("mcp__{server}__{tool}");
            assert_eq!(check("table_name", full.clone()), full);
            assert_eq!(check("mcp_label", full.clone()), format!("{shown} · {words}"));
            assert_eq!(command(&full, &input), Value::Null);
            assert_eq!(row(&full, &input), "subject");
            count += 1;
        }
    }
    assert_eq!(count, 42);
    for prefix in ["", "mcp__persona__", "mcp__plugin_persona__"] {
        for (tool, prompt) in [("Bash", "$ "), ("PowerShell", "PS> "), ("Monitor", "$ ")] {
            let tool_name = format!("{prefix}{tool}");
            assert_eq!(check("table_name", tool_name.clone()), tool);
            assert_eq!(check("mcp_label", tool_name.clone()), Value::Null);
            for command_text in ["", "test", "\nnext", "hello\nnext"] {
                let args = json!({"command": command_text, "ws":{"url":"wss://example.com"}});
                assert_eq!(command(&tool_name, &args), format!("{prompt}{command_text}"));
            }
        }
    }
    assert_eq!(check("mcp_label", "mcp__alpha__"), "Alpha");
    for name in ["mcp__", "mcp__Bash", "mcp____Bash"] {
        assert_eq!(check("table_name", name), name);
        assert_eq!(check("mcp_label", name), Value::Null);
        assert_eq!(command(name, &input), Value::Null);
    }
    assert_eq!(check("table_name", "mcp_persona_abcdef1234_agent_read"), "agent_read");
    assert_eq!(check("table_name", "mcp_persona_Bash"), "mcp_persona_Bash");
}

#[test]
fn priority_paths_blank_lines_and_fallback_order() {
    let fields = [
        "description",
        "title",
        "subject",
        "name",
        "file_path",
        "filePath",
        "notebook_path",
        "path",
        "url",
        "uri",
        "query",
        "pattern",
        "command",
        "prompt",
    ];
    let mut count = 0;
    for (index, field) in fields.iter().enumerate() {
        for blank in [
            json!(null),
            json!(false),
            json!(4),
            json!({}),
            json!([]),
            json!("\t\n \u{200b}"),
        ] {
            for sep in ["\n", "\r\n", "\r", "\u{b}", "\u{c}", "\u{85}", "\u{2028}", "\u{2029}"] {
                let mut input = json!({"aa":"fallback"});
                for (i, key) in fields.iter().enumerate() {
                    input[*key] = if i < index { blank.clone() } else { json!("later") };
                }
                let path = (4..=7).contains(&index);
                input[*field] = if path {
                    json!(" \t/a\\folder/file.rs/\\ ")
                } else {
                    json!(format!(" \t{sep}  first  {sep} second"))
                };
                assert_eq!(check("subject", input.clone()), if path { "file.rs" } else { "first" });
                input[*field] = blank.clone();
                assert_eq!(
                    check("subject", input),
                    if index == fields.len() - 1 { "fallback" } else { "later" }
                );
                count += 1;
            }
        }
    }
    assert_eq!(count, 672);
    assert_eq!(check("subject", json!({"path":"///"})), "///");
    assert_eq!(
        check("subject", json!({"x":"\n", "z":"z", "a":"  a\nb", "q":false})),
        "a"
    );
}

#[test]
fn open_payloads_keep_literal_keys_and_first_values_at_every_depth() {
    let data = r#"{"check":"arguments","input":{"$serde_json::private::RawValue":"not JSON","a":{"b":1,"b":2},"é":"first","é":"last"}}"#;
    let actual: Value = serde_json::from_str(&project_json(data).unwrap()).unwrap();
    assert_eq!(actual.as_array().unwrap().len(), 3);
    assert_eq!(actual[0]["id"], "$serde_json::private::RawValue");
    assert_eq!(actual[0]["value"], "not JSON");
    assert_eq!(actual[1]["value"], r#"{"b":1}"#);
    assert_eq!(actual[2]["id"], "e\u{301}");
    assert_eq!(actual[2]["value"], "first");
    for depth in [1, 4, 16, 64, 256] {
        let data = format!(
            r#"{{"check":"arguments","input":{{"x":{}true{}}}}}"#,
            "[".repeat(depth),
            "]".repeat(depth)
        );
        if depth > 128 {
            assert!(project_json(&data).is_err());
        } else {
            let got: Value = serde_json::from_str(&project_json(&data).unwrap()).unwrap();
            let want = if depth == 1 {
                "true".to_owned()
            } else {
                format!("{}true{}", "[".repeat(depth), "]".repeat(depth))
            };
            assert_eq!(got[0]["value"], want);
        }
    }
}

#[test]
fn swift_character_and_host_boundaries() {
    assert_eq!(check("humanize", "fooᴬBar"), "Foo ᴬ bar");
    assert_eq!(check("humanize", "get一Thing"), "Get一 thing");
    for (script, title) in [
        ("éname:'bad'", "fallback"),
        ("name:\u{3000}`job`", "job"),
        ("name: 'a\r\nb'", "a\r\nb"),
        ("notname: 'bad', name: 'good'", "good"),
    ] {
        assert_eq!(
            row(
                "Workflow",
                &json!({"script":script,"scriptPath":"/tmp/fallback-wf_42.js"})
            ),
            title
        );
    }
    assert_eq!(check("server_name", "plugin_e\u{301}_é"), "E\u{301}");
    assert_eq!(
        run(json!({"check":"arguments","input":{"e\u{301}":"yes"},"skipping":["é"]})),
        json!([])
    );
    for (url, display) in [
        ("https://user@example.com:8888/path", "example.com"),
        ("https://[2001:db8::1]:443/a", "2001:db8::1"),
        ("https://é.EXAMPLE.org/a", "%C3%A9.example.org"),
        ("//example.org?query", "example.org"),
        ("http://foo:notanum/path", "http://foo:notanum/path"),
        ("ht!tp://foo/bar", "ht!tp://foo/bar"),
    ] {
        assert_eq!(row("WebFetch", &json!({"url":url})), display);
    }
    let input = json!({"plan":"## Heading\r\nbody", "message":" a\r\nb", "command":" a\r\nb"});
    assert_eq!(row("ExitPlanMode", &input), "Heading\r\nbody");
    assert_eq!(row("SendMessage", &input), " a\r\nb");
    assert_eq!(row("mcp__persona__Bash", &input), " a\r\nb");
    assert_eq!(check("subject", input), "a");
}

#[test]
fn source_derived_display_boundaries_are_not_platform_guesses() {
    // Foundation's JSONEncoder sorts UTF-8 keys, unlike String.sorted() on the top-level row IDs.
    let args = check(
        "arguments",
        json!({"meta":{"e\u{301}":1,"f":2}, "b":"a\u{200b}b", "c":"hi\n\u{200b}\nnext"}),
    );
    assert_eq!(args[0]["code"], false);
    assert_eq!(args[1]["value"], "hi\n\u{200b}\nnext");
    assert_eq!(args[2]["value"], "{\"e\u{301}\":1,\"f\":2}");
    assert_eq!(row("Read", &json!({"file_path":"///"})), "");
    assert_eq!(row("Read", &json!({"file_path":"/"})), "/");
    assert_eq!(row("WebFetch", &json!({"url":"https://[foo!bar]/a"})), "foo!bar");
    assert_eq!(check("humanize", "fooǅbar"), "Fooǆbar");
    for script in ["meta.name: 'wrong'", "a'name: 'wrong'", "a:name: 'wrong'"] {
        assert_eq!(
            row("Workflow", &json!({"script":script,"scriptPath":"miss.js"})),
            "miss"
        );
    }
    let input = json!({"subject":"fallback", "phone":"device", "query":"battery"});
    for (tool, expected) in [
        ("mail_send", "send"),
        ("phone_contacts", "contacts"),
        ("iphone_status", ""),
        ("iphone_look", "device"),
    ] {
        for prefix in ["", "mcp__persona__", "mcp__plugin_persona__"] {
            assert_eq!(row(&format!("{prefix}{tool}"), &input), expected);
        }
        assert_eq!(row(&format!("mcp__external__{tool}"), &input), "fallback");
    }
}

#[test]
fn row_precedence_delays_and_findings() {
    let mut count = 0;
    for subject in ["", "task"] {
        for active in ["", "working"] {
            for id in ["", "3"] {
                for summary in ["", "sent"] {
                    for recipient in ["", "peer"] {
                        let args = json!({"subject":subject, "activeForm":active, "taskId":id, "description":"do\nnext",
                            "summary":summary, "message":"heading\nnext", "to":recipient, "recipient":"other"});
                        assert_eq!(
                            row("TaskCreate", &args),
                            if subject.is_empty() { "do" } else { subject }
                        );
                        let expected = [subject, active, if id.is_empty() { "" } else { "#3" }]
                            .into_iter()
                            .find(|s| !s.is_empty())
                            .unwrap_or_default();
                        assert_eq!(row("TaskUpdate", &args), expected);
                        assert_eq!(
                            row("SendMessage", &args),
                            format!(
                                "{} · {}",
                                if recipient.is_empty() { "other" } else { recipient },
                                if summary.is_empty() { "heading" } else { summary }
                            )
                        );
                        count += 1;
                    }
                }
            }
        }
    }
    assert_eq!(count, 32);
    for (delay, display) in [
        (-1, "0 s"),
        (0, "0 s"),
        (59, "59 s"),
        (60, "1 min"),
        (61, "1m 1s"),
        (3599, "59m 59s"),
        (3600, "1 hr 0 min"),
        (3659, "1 hr 0 min"),
        (7261, "2 hr 1 min"),
    ] {
        for seconds in [json!(delay), json!(delay.to_string()), json!(delay as f64 + 0.75)] {
            for reason in ["", "wait\nmore"] {
                let args = json!({"reason":reason, "delaySeconds":seconds});
                assert_eq!(
                    row("ScheduleWakeup", &args),
                    if reason.is_empty() { display } else { "wait" }
                );
            }
        }
    }
    for n in 0..=20 {
        let items = vec![json!({"short_summary":"short\nmore","summary":"full"}); n];
        let expected = match n {
            0 => String::new(),
            1 => "short".into(),
            _ => format!("{n} findings"),
        };
        assert_eq!(row("ReportFindings", &json!({"findings":items})), expected);
    }
    let typed = |req| project(&serde_json::from_value(req).unwrap());
    assert_eq!(
        typed(json!({"check":"tool_subject","tool":"ReportFindings","input":{"findings":[{},{}]}})),
        Projection::Findings(2)
    );
    assert_eq!(
        typed(json!({"check":"tool_subject","tool":"ScheduleWakeup","input":{"delaySeconds":61}})),
        Projection::WakeupSeconds(61)
    );
}

#[test]
fn argument_shapes_number_spelling_order_and_skipping() {
    let mut count = 0;
    for (value, expected, code, lines) in [
        (json!("  abc "), "abc", true, 1),
        (json!(" x y "), "x y", false, 1),
        (json!("λ"), "λ", false, 1),
        (
            json!("  first\r\n\t\n    next\u{2029}third\nfourth "),
            "first\n    next\nthird\nfourth",
            false,
            3,
        ),
        (json!(null), "null", true, 1),
        (json!(false), "false", true, 1),
        (json!(-0.0), "0", true, 1),
        (json!(1e-5), "1e-05", true, 1),
        (json!(1e-4), "0.0001", true, 1),
        (json!(-1e-7), "-1e-07", true, 1),
        (json!(2.0_f64.powi(-25)), "2.9802322387695312e-08", true, 1),
        (json!(2.0_f64.powi(-24)), "5.960464477539063e-08", true, 1),
        (json!(1e18), "1000000000000000000", true, 1),
        (json!(-1e20), "-1e+20", true, 1),
        (json!(i64::MIN), "-9223372036854775808", true, 1),
        (json!(i64::MAX), "9.223372036854776e+18", true, 1),
        (json!([null, true, "x y", 12.0, 1e20]), "true, x y, 12, 1e+20", true, 1),
        (json!([null]), "", true, 1),
        (json!([{}, [false, null]]), "[{},[false,null]]", true, 1),
        (
            json!({"z":1e16,"a":{"z":-0.0,"b":"x/y\n", "c":1e-5}}),
            r#"{"a":{"b":"x/y\n","c":1e-05,"z":-0},"z":1e+16}"#,
            true,
            1,
        ),
    ] {
        for mask in 0..16 {
            let mut skipping = Vec::new();
            let mut expected_rows = Vec::new();
            let mut input = json!({"empty":" \t\r", "none":[], "nothing":{}});
            for (i, (key, label)) in [
                ("title", "Title"),
                ("file_path", "File path"),
                ("alpha", "Alpha"),
                ("repoURL", "Repo URL"),
            ]
            .iter()
            .enumerate()
            {
                input[*key] = value.clone();
                if mask & (1 << i) == 0 {
                    expected_rows.push(json!({"id":key,"label":label,"value":expected,"code":code,"lines":lines}));
                } else {
                    skipping.push(key);
                }
            }
            let result = run(json!({"check":"arguments","input":input,"skipping":skipping}));
            assert_eq!(result, Value::Array(expected_rows), "{value}, mask {mask}");
            count += 1;
        }
    }
    assert_eq!(count, 320);
}

#[test]
fn cap_is_in_extended_graphemes_after_folding_but_before_display() {
    for suffix in [" x", "\nend", "\n\t\nend"] {
        let long = "a".repeat(10_000);
        let actual = check(
            "arguments",
            json!({"a":format!("{long}{suffix}"), "b":[null, "", long], "c":[{"q":long}]}),
        );
        assert_eq!(actual[0]["value"], "a".repeat(300));
        assert_eq!(actual[0]["code"], false);
        assert_eq!(actual[0]["lines"], if suffix.contains('\n') { 3 } else { 1 });
        assert_eq!(actual[1]["value"], format!(", {}", "a".repeat(298)));
        assert_eq!(actual[2]["value"], format!("[{{\"q\":\"{}", "a".repeat(293)));
    }
    for glyph in ["x", "界", "🦀", "e\u{301}", "👩‍💻", "🇨🇦"] {
        for length in 298..=302 {
            let long = glyph.repeat(length);
            let cut = glyph.repeat(length.min(300));
            let actual = check(
                "arguments",
                json!({"a": long, "b":[long], "c":{"x":long}, "d":format!("{long}\n \nend")}),
            );
            assert_eq!(actual[0]["value"], cut);
            assert_eq!(actual[0]["code"], glyph.is_ascii());
            assert_eq!(actual[1]["value"], cut);
            assert_eq!(actual[2]["value"], format!("{{\"x\":\"{}", glyph.repeat(294)));
            assert_eq!(actual[3]["code"], false);
            assert_eq!(actual[3]["lines"], 3);
            assert_eq!(
                actual[3]["value"],
                format!("{cut}{}", &"\nend"[..300usize.saturating_sub(length)])
            );
        }
    }
}
