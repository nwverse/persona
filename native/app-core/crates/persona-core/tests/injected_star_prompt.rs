//! Independent shared answers, bounded generators and an optional real Go/Web batch.
//! The Android host tests compare the actual Kotlin readers to JNI, not a port of them.

use std::collections::BTreeSet;
use std::path::Path;
use std::process::{Command, Stdio};

use persona_core::{injected, star_prompt};
use serde_json::{Value, json};

const BASE: &str = include_str!("../../../../../spec/fixtures/injected/cases.json");
const SPLIT: &str = include_str!("../../../../../spec/fixtures/injected/split/lost_tasks.json");
const STARS: &str = include_str!("../../../../../spec/fixtures/star-prompt/cases.json");
const MANIFEST: &str = include_str!("../../../tests/injected_star_prompt_manifest.json");

fn fixture(raw: &str) -> Value {
    let doc: Value = serde_json::from_str(raw).unwrap();
    assert_eq!(doc["version"], 1);
    doc
}

fn ordered(rows: &[Value], names: &[Value], count: usize) -> bool {
    let mut seen = BTreeSet::new();
    rows.len() == count
        && names.len() == count
        && rows
            .iter()
            .zip(names)
            .all(|(row, name)| name.as_str().is_some_and(|s| !s.is_empty() && seen.insert(s)) && row["name"] == *name)
}

fn current_injected() -> Vec<Value> {
    let base = fixture(BASE);
    let split = fixture(SPLIT);
    let mut rows = base["cases"].as_array().unwrap().clone();
    let replacements = split["cases"].as_array().unwrap();
    assert_eq!(rows.len(), 18);
    assert_eq!(split["replaces"], json!(["system_lost_tasks"]));
    assert_eq!(replacements.len(), 1);
    assert_eq!(replacements[0]["name"], split["replaces"][0]);
    assert_eq!(rows[11]["name"], split["replaces"][0]);
    assert_eq!(rows[11]["input"], replacements[0]["input"]);
    assert_eq!(rows[11]["expected"]["line"], "node 重启过，2 个后台任务停了");
    assert_eq!(
        replacements[0]["expected"]["line"],
        "助手所在电脑上的 Persona 重启过，2 个后台任务停了"
    );
    rows.retain(|row| !split["replaces"].as_array().unwrap().contains(&row["name"]));
    assert_eq!(rows.len(), 17);
    rows.extend_from_slice(replacements);
    rows
}

fn message(text: &str) -> Value {
    let output = injected::project_json(&json!({"text":text}).to_string()).unwrap();
    let value: Value = serde_json::from_str(&output).unwrap();
    assert_eq!(value, json!(injected::parse(text).unwrap()));
    value
}

fn prompt(input: &Value) -> Value {
    let output = star_prompt::project_json(&input.to_string()).unwrap();
    serde_json::from_str(&output).unwrap()
}

#[test]
fn current_order_removes_frozen_row_and_appends_the_full_split() {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 2);
    let mut names = manifest["injected"].as_array().unwrap().clone();
    let rows = current_injected();
    assert!(ordered(&rows, &names, 18));
    assert!(!ordered(fixture(BASE)["cases"].as_array().unwrap(), &names, 18));
    names.swap(11, 17);
    assert!(!ordered(&rows, &names, 18));
    let mut absent = 0;
    for row in rows {
        let expected = row.get("expected").unwrap();
        let input = row.get("input").unwrap();
        assert_eq!(input.as_object().unwrap().len(), 1);
        let actual = message(input["text"].as_str().unwrap());
        assert_eq!(&actual, expected, "{}", row["name"]);
        if actual.is_null() {
            absent += 1;
        } else {
            for key in ["kind", "state", "line"] {
                assert!(!actual[key].as_str().unwrap().is_empty());
            }
            for key in ["title", "machine", "detail"] {
                assert!(actual.get(key).is_none_or(|s| !s.as_str().unwrap().is_empty()));
            }
            assert!(actual.get("todo_id").is_none());
        }
    }
    assert_eq!(absent, 3);
    println!("injected: 18/18 complete results (15 notices, 3 null); frozen and swapped orders rejected");
}

#[test]
fn all_prompt_steps_keep_explicit_nulls_and_all_visibility_fields() {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    let mut names = manifest["star-prompt"].as_array().unwrap().clone();
    let doc = fixture(STARS);
    let rows = doc["cases"].as_array().unwrap();
    assert!(ordered(rows, &names, 13));
    names.swap(0, 1);
    assert!(!ordered(rows, &names, 13));
    for row in rows {
        let request = json!({"state":row.get("state").unwrap(), "event":row.get("event").unwrap(), "now":row.get("now").unwrap()});
        assert_eq!(prompt(&request), row["expected"], "{}", row["name"]);
    }
    println!("star-prompt: 13/13 complete results; swapped order rejected");
}

#[test]
fn strict_objects_and_byte_limits_keep_rejection_distinct_from_no_match() {
    for bad in ["", "null", "false", "not JSON", "{}", "[]", r#"{"expected":null}"#] {
        assert!(injected::project_json(bad).is_err());
        assert!(star_prompt::project_json(bad).is_err());
    }
    for bad in [
        r#"["text"]"#,
        r#"{"text":null}"#,
        r#"{"text":1}"#,
        r#"{"text":"x"}{}"#,
        r#"{"text":"\uD800"}"#,
        r#"{"text":"a","text":"b"}"#,
        r#"{"text":"x","expected":null}"#,
        r#"{"text":"x","client_msg_id":"id"}"#,
        r#"{"text":"x","injected":{}}"#,
    ] {
        assert_eq!(injected::project_json(bad), Err("injected: invalid input"), "{bad}");
    }
    assert_eq!(injected::project_json(r#"{"text":""}"#), Ok("null".into()));
    let full = "🔔".repeat(injected::MAX_TEXT_BYTES / 4);
    assert_eq!(message(&full), Value::Null);
    let over = full + "x";
    assert!(injected::parse(&over).is_err());
    assert!(injected::project_json(&json!({"text":over}).to_string()).is_err());
    let padded = " ".repeat(512 * 1024) + r#"{"text":""}"#;
    assert!(injected::project_json(&padded).is_err());
}

const WAIT: i64 = 259_200_000;
fn state(launches: i32, threshold: i32, until: Option<i64>, flags: u8) -> Value {
    json!({"launches":launches, "threshold":threshold, "snoozedUntil":until,
           "done":flags & 1 != 0, "pillHidden":flags & 2 != 0, "welcomed":flags & 4 != 0})
}

#[test]
fn borrowed_and_escaped_messages_keep_the_owned_null_and_header_bytes() {
    for input in [r#"{"text":"ordinary"}"#, r#"{"text":"\u006frdinary"}"#] {
        assert_eq!(injected::project_json(input).unwrap().as_bytes(), b"null");
    }
    // The clock can be escaped, and whitespace at both ends still trims away.
    let plain = r#"{"text":" ⏰ example（定时任务） "}"#;
    let escaped = r#"{"text":"\t\u23f0 example（定时任务）\n"}"#;
    let output = injected::project_json(plain).unwrap();
    assert_eq!(serde_json::from_str::<Value>(&output).unwrap()["state"], "daily");
    assert_eq!(injected::project_json(escaped).unwrap(), output);
}

#[test]
fn no_missing_or_forged_events_invalid_fields_or_wrapping_arithmetic() {
    let valid = json!({"state":state(0, 20, None, 0), "now":0, "event":null});
    let reject = |v: &Value| assert!(star_prompt::project_json(&v.to_string()).is_err(), "{v}");
    for key in ["now", "event", "state"] {
        let mut bad = valid.clone();
        bad.as_object_mut().unwrap().remove(key);
        reject(&bad);
    }
    for key in valid["state"].as_object().unwrap().keys() {
        let mut bad = valid.clone();
        bad["state"].as_object_mut().unwrap().remove(key);
        reject(&bad);
        for wrong in [json!("1"), json!(-1), json!(1.5), json!(u64::MAX)] {
            bad["state"][key] = wrong;
            reject(&bad);
        }
    }
    for (key, value) in [
        ("event", json!("")),
        ("event", json!("Launch")),
        ("event", json!("unknown")),
        ("event", json!(0)),
        ("event", json!({"launch":null})),
        ("event", json!(false)),
        ("event", json!(["later"])),
        ("state", json!([0, 20, null, false, false, false])),
        ("state", Value::Null),
        ("expected", json!({})),
        ("now", json!(-1)),
        ("now", json!(1.0)),
        ("now", json!(u64::MAX)),
    ] {
        let mut bad = valid.clone();
        bad[key] = value;
        reject(&bad);
    }
    reject(&json!([0, valid["state"], null]));
    let raw = valid.to_string();
    for bad in [
        raw.replace("\"now\":", "\"now\":1,\"now\":"),
        raw.replace("\"done\":", "\"done\":true,\"done\":"),
        raw.replace("\"threshold\":", "\"card\":true,\"threshold\":"),
        " ".repeat(4096) + &raw,
    ] {
        assert!(star_prompt::project_json(&bad).is_err(), "{bad}");
    }
    reject(&json!({"state":state(i32::MAX, 20, None, 0),"event":"launch","now":0}));
    reject(&json!({"state":valid["state"],"event":"later","now":i64::MAX-WAIT+1}));
    let last = prompt(&json!({"state":valid["state"],"event":"later","now":i64::MAX-WAIT}));
    assert_eq!(last["state"]["snoozedUntil"], i64::MAX);
}

const MARKER: &str = "这是 Persona 的任务通知";
const LOST: &str = "⚠️ 运行你的 node 刚重启过";

// Construct complete outputs from known parts, not by parsing the generated text.
fn injected_matrix() -> Vec<(String, Value)> {
    let mut rows = Vec::new();
    for title in ["a", "看「《书》（页）」", "a」没开起来（z）", "🦀 e\u{301}"] {
        for (verb, state, suffix) in [
            ("做完了", "done", "做完了"),
            ("在等用户", "needs", "在等你"),
            ("被模型服务出错打断了", "interrupted", "被打断了"),
            ("没开起来", "failed", "没开起来"),
        ] {
            for machine in ["", "desktop", "a（b）」「"] {
                let mut head = format!("🔔 任务「{title}」{verb}");
                let mut expected =
                    json!({"kind":"task_notice","state":state,"title":title,"line":format!("任务「{title}」{suffix}")});
                if !machine.is_empty() {
                    head.push_str(&format!("（{machine}）"));
                    expected["machine"] = json!(machine);
                }
                rows.push((format!("{head}\n（{MARKER}）"), expected.clone()));
                rows.push((format!("{head}\nearlier\n{MARKER}\n\nprivate"), expected));
                rows.push((format!("{head}\nquoted bell only"), Value::Null));
                rows.push((format!("{head}!\n{MARKER}"), Value::Null));
            }
        }
        for (reason, state) in [
            ("你之前安排的跟进", "once"),
            ("定时任务", "daily"),
            ("定时任务，每 5 分钟", "interval"),
            ("定时任务，每 a（b", "interval"),
        ] {
            let line = if state == "once" {
                format!("跟进「{title}」到时间了")
            } else {
                format!("定时任务「{title}」开始运行")
            };
            for (body, detail) in [
                ("", ""),
                ("\nnotes", ""),
                ("\n\n（知识库 hint", ""),
                ("\n\n a\n\nb ", "a\n\nb"),
                ("\nnote\nnote\n\n a\n\n（知识库 hint", "a"),
                ("\n\na\n\n（知识库 1\n\n（知识库 2", "a\n\n（知识库 1"),
            ] {
                let mut expected = json!({"kind":"followup","title":title,"state":state,"line":line});
                if !detail.is_empty() {
                    expected["detail"] = json!(detail);
                }
                rows.push((format!("⏰ {title}（{reason}）{body}"), expected));
            }
        }
    }
    for n in ["0", "2", "0005", "999999999999999999999", "-1", "", "２"] {
        for (wait, title) in [("", ""), ("deploy", "deploy"), ("x」 and 「y", "x")] {
            let mut expected = Value::Null;
            if !matches!(n, "-1" | "" | "２") {
                expected = json!({"kind":"followup","state":"wake","line":format!("Persona 叫醒了它：看看「{title}」好了没有")});
                if !title.is_empty() {
                    expected["title"] = json!(title);
                }
            }
            rows.push((
                format!("⏰（Persona 叫醒你，第 {n} 次）你上一轮停下时说在等「{wait}」。"),
                expected,
            ));
        }
    }
    for count in 0..=6 {
        let tasks = "- sample\n".repeat(count);
        let number = if count == 0 {
            String::new()
        } else {
            format!("{count} 个")
        };
        let line = format!("助手所在电脑上的 Persona 重启过，{number}后台任务停了");
        rows.push((
            format!("{LOST} - not a task\n - x\n{tasks}-no space\nend"),
            json!({"kind":"system","state":"lost_tasks","line":line}),
        ));
    }
    for invalid in [
        "",
        "\n",
        "普通内容",
        "⏰ 明天开会",
        "⏰ （定时任务）",
        "⏰ task（定时任务，每 ）",
        "⏰ task（定时任务，每 a）b）",
        "⏰（Persona 叫醒你，第 1 次）",
        "⚠ 运行你的 node 刚重启过",
        "🔔 任务「」做完了",
        "🔔 任务「x」做完了（）",
        "🔔 任务「x」完成了",
    ] {
        rows.push((format!("{invalid}\n{MARKER}"), Value::Null));
    }
    let mut batch = Vec::new();
    for (lead, eligible) in [
        ("", true),
        (" \t\n", true),
        ("<persona-context>snapshot</persona-context>\n", true),
        (
            "<persona-context kind=\"context\" title=\"t\">x<persona-context>nested</persona-context></persona-context>\n<persona-context>y</persona-context> ",
            true,
        ),
        (
            "<persona-context>open <persona-context>literal</persona-context>\n",
            true,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"notice"}</persona-context>"#,
            true,
        ),
        (
            r#"<persona-context>snapshot</persona-context><persona-context kind="message-source">{"author":"user","kind":"notice"}</persona-context>"#,
            false,
        ),
        (
            r#"<persona-context kind="message-source">broken</persona-context>"#,
            false,
        ),
        ("<persona-context>unclosed\n", false),
        ("user: <persona-context>x</persona-context>", false),
    ] {
        for (text, expected) in &rows {
            batch.push((
                format!("{lead}{text}"),
                if eligible { expected.clone() } else { Value::Null },
            ));
        }
    }
    batch
}

#[test]
fn task_notice_uses_the_rightmost_complete_suffix() {
    // The status inside the machine leaves a bare closing parenthesis. Reject only that candidate.
    let head = "🔔 任务「x」做完了（pc」做完了）";
    assert_eq!(
        message(&format!("{head}\n{MARKER}")),
        json!({"kind":"task_notice","state":"done","title":"x","machine":"pc」做完了","line":"任务「x」做完了"})
    );
    assert_eq!(message(head), Value::Null);
    assert_eq!(message(&format!("{head}!\n{MARKER}")), Value::Null);

    // With two complete candidates, the greedy title ends at the later one.
    assert_eq!(
        message(&format!("🔔 任务「x」做完了（pc」在等用户（lab）\n{MARKER}")),
        json!({"kind":"task_notice","state":"needs","title":"x」做完了（pc","machine":"lab",
               "line":"任务「x」做完了（pc」在等你"})
    );
}

#[test]
fn bounded_context_provenance_and_template_grammar() {
    let matrix = injected_matrix();
    assert_eq!(matrix.len(), 3280);
    for (text, expected) in &matrix {
        assert_eq!(&message(text), expected, "{text:?}");
    }
    assert_eq!(
        message(&format!(
            "<persona-context>{MARKER}</persona-context>🔔 任务「x」做完了"
        )),
        Value::Null
    );
    println!("injected: {} context and grammar combinations", matrix.len());
}

// These noncanonical prefixes can hide the owner or change whose input the message
// is. Pin the full results separately instead of silently filtering the differences.
// The flags name which reader accepts that particular task header: Go, then Web.
fn source_probes() -> [(&'static str, bool, bool); 10] {
    [
        (
            r#"<persona-context kind="context" title="a/>" url="">quote</persona-context>"#,
            true,
            false,
        ),
        (
            r#"<persona-context title="a > b" kind="message-source">{"author":"user"}</persona-context>"#,
            false,
            true,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"reaction","reaction_id":"r1","relay_id":"r2"}</persona-context>"#,
            true,
            true,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"notice","author":"user","Author":"other"}</persona-context>"#,
            true,
            false,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"notice","author":"other","Author":"user"}</persona-context>"#,
            false,
            true,
        ),
        (
            r#"<persona-context kind="message-source">{"Kind":"notice"}</persona-context>"#,
            true,
            false,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"notice","author":123}</persona-context>"#,
            false,
            true,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"notice","author":null}</persona-context>"#,
            true,
            true,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"   "}</persona-context>"#,
            true,
            false,
        ),
        (
            r#"<persona-context kind="message-source">{"kind":"notice","title":3}</persona-context>"#,
            false,
            true,
        ),
    ]
}

#[test]
fn first_source_vetoes_pasted_notices_even_with_aliases_or_quoted_examples() {
    let task = format!("🔔 任务「x」做完了\n{MARKER}");
    for (lead, _, _) in source_probes() {
        assert_eq!(message(&format!("{lead}\n{task}")), Value::Null, "{lead}");
    }
    let valid = r#"<persona-context kind="message-source">{"kind":"reaction","reaction_id":"r1","relay_id":"r1"}</persona-context>"#;
    assert_eq!(message(&format!("{valid}\n{task}")), message(&task));
    for lead in [
        r#"<persona-context kind="message-source">{"author":"user"}</persona-context><persona-context kind="message-source">{"kind":"notice"}</persona-context>"#,
        r#"<persona-context kind="message-source">{"kind":"notice","Author":"user"}</persona-context>"#,
        r#"<persona-context kind="message-source">{"kind":42}</persona-context>"#,
        "<persona-context/foo>not a tag</persona-context>",
        "<persona-context-extra>x</persona-context>",
        "<persona-context />",
        "&lt;persona-context&gt;quoted&lt;/persona-context&gt;",
    ] {
        assert_eq!(message(&format!("{lead}{task}")), Value::Null, "{lead}");
    }
}

#[test]
fn bounded_device_states_compare_complete_steps_and_invariants() {
    let mut checked = 0;
    let now = 1_798_761_600_000_i64;
    for launches in [0, 1, 19, 20, 39, 40, 45, 80, i32::MAX / 2, i32::MAX - 1, i32::MAX] {
        for threshold in [0, 1, 20, 40, i32::MAX / 2, i32::MAX / 2 + 1, i32::MAX] {
            for until in [None, Some(0), Some(now - 1), Some(now), Some(now + 1)] {
                for flags in 0..8 {
                    let before = state(launches, threshold, until, flags);
                    for event in [
                        None,
                        Some("launch"),
                        Some("later"),
                        Some("star"),
                        Some("hidePill"),
                        Some("onboarded"),
                    ] {
                        let input = json!({"state":before,"event":event,"now":now});
                        checked += 1;
                        if event == Some("launch") && launches == i32::MAX {
                            assert!(star_prompt::project_json(&input.to_string()).is_err());
                            continue;
                        }
                        let actual = prompt(&input);
                        let mut after = before.clone();
                        let mut toast = false;
                        match event {
                            Some("launch") => after["launches"] = json!(launches + 1),
                            Some("later") => {
                                // Independent wide arithmetic: choose the first positive power-of-two multiple
                                // strictly beyond launches, then cap to the reference's signed count range.
                                let multiple = (1..=31)
                                    .map(|k| i64::from(threshold.max(1)) << k)
                                    .find(|&v| v > i64::from(launches))
                                    .unwrap();
                                let next = multiple.min(i64::from(i32::MAX));
                                assert!(next > i64::from(launches) || launches == i32::MAX);
                                after["threshold"] = json!(next);
                                after["snoozedUntil"] = json!(now + WAIT);
                            }
                            Some("star") => after["done"] = json!(true),
                            Some("hidePill") => after["pillHidden"] = json!(true),
                            Some("onboarded") => {
                                toast = flags & 5 == 0;
                                after["welcomed"] = json!(true);
                            }
                            None => (),
                            _ => unreachable!(),
                        }
                        let active = flags & 1 == 0 && event != Some("star");
                        let pill = active && flags & 2 == 0 && event != Some("hidePill");
                        let reached = i64::from(launches) + i64::from(event == Some("launch")) >= i64::from(threshold);
                        let card = active && event != Some("later") && reached && until.unwrap_or(0) <= now;
                        assert_eq!(
                            actual,
                            json!({"state":after,"pill":pill,"card":card,"toast":toast}),
                            "{input}"
                        );
                    }
                }
            }
        }
    }
    assert_eq!(checked, 18480);
    println!("star-prompt: {checked} transitions including cooldown equality and signed count limits");
}

#[test]
#[ignore = "requires Go, Node 24 and the locked Web dependencies; see native/app-core/README.md"]
fn differential_against_go_and_web() {
    let mut texts: Vec<_> = current_injected()
        .into_iter()
        .map(|row| row["input"]["text"].as_str().unwrap().to_owned())
        .collect();
    texts.extend(injected_matrix().into_iter().map(|(text, _)| text));
    let common = texts.len();
    // Hub-only newer grammar: older native clients must not infer these from pasted text.
    let probes = [
        (
            format!("🔔 任务「x」stopped in the agent\n{MARKER}"),
            json!({"kind":"task_notice","state":"interrupted","title":"x","line":"任务「x」被打断了"}),
        ),
        (
            "<persona-wake>{\"title\":\"x\"}</persona-wake>\nbody".to_owned(),
            json!({"kind":"followup","state":"wake","title":"x","line":"Persona 叫醒了它：看看「x」好了没有"}),
        ),
        (
            "⏰（Persona 叫你接着做）订阅的用量额度已经重置了".to_owned(),
            json!({"kind":"followup","state":"limit_continue","line":"用量额度重置了，Persona 让它接着做"}),
        ),
    ];
    texts.extend(probes.iter().map(|(text, _)| text.clone()));
    let sources = source_probes();
    texts.extend(
        sources
            .iter()
            .map(|(lead, _, _)| format!("{lead}\n🔔 任务「x」做完了\n{MARKER}")),
    );
    let matched = json!({"kind":"task_notice","state":"done","title":"x","line":"任务「x」做完了"});
    let script = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../tests/injected_differential.mjs");
    let mut child = Command::new("node")
        .arg(script)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    let sent = serde_json::to_writer(child.stdin.take().unwrap(), &texts);
    let out = child.wait_with_output().unwrap();
    assert!(out.status.success(), "reference batch: {}", out.status);
    sent.unwrap();
    let results: Value = serde_json::from_slice(&out.stdout).unwrap();
    for reader in ["go", "web"] {
        let rows = results[reader].as_array().unwrap();
        assert_eq!(rows.len(), texts.len());
        for (i, (text, reference)) in texts.iter().zip(rows).enumerate() {
            let actual = message(text);
            if i < common {
                assert_eq!(&actual, reference, "{reader} row {i}: {text:?}");
            } else {
                assert_eq!(actual, Value::Null);
                let expected = if let Some((_, go)) = probes.get(i - common) {
                    if reader == "go" { go } else { &Value::Null }
                } else {
                    let (_, go, web) = sources[i - common - probes.len()];
                    let accepts = if reader == "go" { go } else { web };
                    if accepts { &matched } else { &Value::Null }
                };
                assert_eq!(reference, expected, "{reader} probe {text:?}");
            }
        }
    }
    println!(
        "injected: {common} equal Rust/Go/Web; {} pinned Go-only forms; {} ambiguous sources checked separately",
        probes.len(),
        sources.len()
    );
}
