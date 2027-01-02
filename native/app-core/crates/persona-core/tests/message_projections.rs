//! Compare complete results with independent fixture expansion and, locally, the live readers.

use std::collections::BTreeSet;
use std::io::Write;
use std::process::{Command, Stdio};

use persona_core::forward;
use persona_core::input_clip::{self, Encoding, MAX_INPUT, clip};
use persona_core::time_rule::{self, Calendar, LocalDay, TimeForm, classify};
use serde_json::{Value, json};

fn fixtures() -> Value {
    let output = Command::new("python3")
        .args(["-I", "../../tests/message_projection_cases.py"])
        .stderr(Stdio::inherit())
        .output()
        .unwrap();
    assert!(output.status.success());
    serde_json::from_slice(&output.stdout).unwrap()
}

fn names(rows: &Value) -> Vec<&str> {
    rows.as_array()
        .unwrap()
        .iter()
        .map(|r| r["name"].as_str().unwrap())
        .collect()
}

fn forward(input: Value) -> Value {
    serde_json::from_str(&forward::project_json(&input.to_string()).unwrap()).unwrap()
}

fn verify(suite: &str, request: &Value, expected: &Value, name: &str) {
    let raw = request.to_string();
    let result = match suite {
        "forward" => forward::project_json(&raw),
        "time_rule" => time_rule::project_json(&raw),
        "sdk" | "go" => input_clip::project_json(&raw),
        _ => panic!("unknown suite"),
    }
    .unwrap_or_else(|error| panic!("{suite}/{name}: {error}"));
    if matches!(suite, "sdk" | "go") {
        let expected = expected.as_str().unwrap();
        assert!(result.len() <= MAX_INPUT);
        assert_eq!(result.len(), expected.len(), "{suite}/{name}");
        assert_eq!(result, expected, "{suite}/{name}");
        let mode = if suite == "go" { Encoding::Go } else { Encoding::Sdk };
        assert_eq!(clip(&result, mode).unwrap(), result, "{suite}/{name} idempotence");
    } else {
        assert_eq!(
            serde_json::from_str::<Value>(&result).unwrap(),
            *expected,
            "{suite}/{name}"
        );
    }
}

#[test]
fn complete_messages_days_and_both_encodings() {
    let cases = fixtures();
    let manifest: Value =
        serde_json::from_str(include_str!("../../../tests/message_projection_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    assert_eq!(cases.as_object().unwrap().len(), 4);
    for (suite, key, count) in [
        ("forward", "forward", 12),
        ("time_rule", "time_rule", 12),
        ("go", "input_clip", 21),
        ("sdk", "input_clip", 21),
    ] {
        let mut actual = names(&cases[suite]);
        assert_eq!(actual.len(), count);
        assert_eq!(actual.iter().collect::<BTreeSet<_>>().len(), count);
        assert!(actual.iter().all(|s| !s.is_empty()));
        assert_eq!(json!(actual), manifest[key]);
        actual.swap(0, 1);
        assert_ne!(json!(actual), manifest[key]);
        for row in cases[suite].as_array().unwrap() {
            let request = &row["input"];
            if matches!(suite, "go" | "sdk") {
                assert_eq!(request["encoding"], suite);
            }
            verify(suite, request, &row["expected"], row["name"].as_str().unwrap());
        }
    }
}

fn block(msg: &str, url: &str, text: &str) -> Value {
    json!({"title":"<&\"&lt;>","url":url,"msg":msg,"text":text,
        "attributes":{"z":"last","a":"first","author":"A & B","role":"agent","time":"now"}})
}

#[test]
fn bounded_forward_round_trips_and_runs() {
    let tags = [
        "<persona-context>",
        "</persona-context>",
        "< / PERSONA-context >",
        "<x>",
        "<persona-contextual>",
        "a &lt; b 🌻",
    ];
    for machine in ["m", "a b", "é%"] {
        for session in ["s", "a/b", "🌻"] {
            for item in ["", "a#3", "a b", "x:y/z", "a+b&c=3", "%23", "🌻"] {
                let url = forward(json!({"operation":"url", "machine":machine, "session":session, "item":item}));
                for text in tags {
                    let b = block(item, url.as_str().unwrap(), text);
                    let xml = forward(json!({"operation":"write", "blocks":[b]}));
                    let raw = xml.as_str().unwrap();
                    assert!(raw.contains(r#"role="agent" author="A &amp; B" time="now" a="first" z="last""#));
                    assert_eq!(raw.matches("</persona-context>").count(), 1);
                    let mut expected = b;
                    expected["kind"] = json!("forward");
                    expected["origin"] = json!({"machine":machine,"session":session});
                    if !item.is_empty() {
                        expected["origin"]["item"] = json!(item);
                    }
                    assert_eq!(
                        forward(json!({"operation":"read", "message":raw})),
                        json!({"blocks":[expected],"rest":"","groups":[[0]]})
                    );
                }
            }
        }
    }
    // Every four-position sequence of two chats, an invalid link and a separator.
    for bits in 0..256 {
        let codes = (0..4).map(|i| (bits >> (2 * i)) & 3).collect::<Vec<_>>();
        let mut message = String::new();
        for c in &codes {
            let kind = if *c == 3 { "quote" } else { "forward" };
            let url = [
                "persona://session/a/s",
                "persona://session/b/s",
                "https://example.com",
                "",
            ][*c as usize];
            message.push_str(&format!(
                "<persona-context kind=\"{kind}\" url=\"{url}\" msg=\"m\">a</persona-context>\n"
            ));
        }
        let result = forward(json!({"operation":"read", "message":message}));
        let groups: Vec<Vec<usize>> = serde_json::from_value(result["groups"].clone()).unwrap();
        assert!(groups.iter().all(|g| !g.is_empty()));
        assert_eq!(
            groups.iter().flatten().copied().collect::<Vec<_>>(),
            (0..4).filter(|&i| codes[i] != 3).collect::<Vec<_>>()
        );
        for i in 1..4 {
            let together = groups.iter().any(|g| g.contains(&i) && g.contains(&(i - 1)));
            assert_eq!(together, codes[i] < 2 && codes[i - 1] == codes[i]);
        }
    }
}

#[test]
fn nested_and_adjacent_forward_tokens_preserve_literal_text() {
    for depth in [1, 2, 3, 32, 257] {
        let nested = format!(
            "{}body{}",
            "<persona-context>".repeat(depth),
            "</persona-context>".repeat(depth)
        );
        let message =
            format!("<persona-context kind='forward' title='&amp;lt;&#39;&#x1F980;'>{nested}</persona-context>tail");
        let read = forward(json!({"operation":"read", "message":message}));
        assert_eq!(read["blocks"][0]["title"], "&lt;'🦀");
        assert_eq!(read["blocks"][0]["text"], nested);
        assert_eq!(read["rest"], "tail");
    }
    for before in ["", "<", "< / ", "é&", "&lt;", "🦀\n"] {
        for after in [">", "_", "x", "7", "-", "", "<x>", "&lt;", "🦀"] {
            let suffix = format!(" / PeRsoNa-context{after}");
            let text = format!("{before}<{suffix}");
            let xml = forward(json!({"operation":"write", "blocks":[block("id", "", &text)]}));
            let angle = if matches!(after, "_" | "x" | "7") { "<" } else { "&lt;" };
            assert!(xml.as_str().unwrap().contains(&format!("\n{before}{angle}{suffix}\n")));
            let read = forward(json!({"operation":"read", "message":xml}));
            assert_eq!(read["blocks"][0]["text"], text);
        }
    }
}

#[test]
fn budgets_in_code_points_and_stable_missing_picks() {
    assert_eq!((forward::EACH, forward::TOTAL, forward::MOST), (20000, 60000, 30));
    for count in 1..=30 {
        let n = forward::limit(count).unwrap();
        assert!(n <= 20000 && n * count <= 60000 && (n == 20000 || (n + 1) * count > 60000));
        let mut blocks = vec![block("x", "", "a"); count];
        let kept = "🌻".repeat(n);
        blocks[0]["text"] = json!(kept.clone() + "b");
        let msg =
            forward(json!({"operation":"write","blocks":blocks,"cut_note":"cut </persona-context>","note":" ok "}));
        let read = forward(json!({"operation":"read","message":msg}));
        assert_eq!(read["blocks"].as_array().unwrap().len(), count);
        assert_eq!(read["blocks"][0]["text"], kept + "\n\ncut </persona-context>");
        assert_eq!(read["rest"], "ok");
    }
    let picks = ["gone", "b", "missing", "a"].map(|id| block(id, "persona://session/m/s", "x"));
    let msg = forward(json!({"operation":"write", "blocks":picks,"chat_order":["a","b","a"]}));
    let read = forward(json!({"operation":"read", "message":msg}));
    let ids = read["blocks"]
        .as_array()
        .unwrap()
        .iter()
        .map(|b| b["origin"]["item"].as_str().unwrap())
        .collect::<Vec<_>>();
    assert_eq!(ids, ["a", "b", "gone", "missing"]);
    assert_eq!(read["groups"], json!([[0, 1, 2, 3]]));
    let literal = "<persona-context kind=\"forward\">unfinished";
    assert_eq!(
        forward(json!({"operation":"read","message":literal})),
        json!({"blocks":[],"groups":[],"rest":literal})
    );
}

#[test]
fn bounded_calendar_rounding_and_cutovers() {
    let fixed = Calendar::Offset { minutes: 0 };
    for seconds in 0..86400 {
        let now = format!(
            "2026-04-01T{:02}:{:02}:{:02}Z",
            seconds / 3600,
            (seconds / 60) % 60,
            seconds % 60
        );
        let form = classify("2026-04-01T00:00:00Z", &now, &fixed).unwrap();
        match form {
            TimeForm::JustNow => assert!(seconds < 45),
            TimeForm::Minutes { count } => {
                assert!((45..3570).contains(&seconds) && (1..=59).contains(&count));
                assert!((-30..30).contains(&(seconds - i32::from(count) * 60)));
            }
            TimeForm::Hours { count } => {
                assert!(seconds >= 3570 && (1..=23).contains(&count));
                assert!(
                    (-1800..1800).contains(&(seconds - i32::from(count) * 3600)) || count == 23 && seconds >= 84600
                );
            }
            _ => panic!("same day"),
        }
    }
    for (at, now, minutes, date, shows_year) in [
        ("2025-12-31T15:59:59Z", "2025-12-31T16:00:00Z", 480, "2025-12-31", true),
        (
            "2024-03-01T04:59:00Z",
            "2024-03-01T05:02:00Z",
            -300,
            "2024-02-29",
            false,
        ),
        ("1969-12-31T23:59:59Z", "1970-01-01T00:00:00Z", 0, "1969-12-31", true),
        (
            "2026-04-01T18:14:59-00:00",
            "2026-04-02T00:00:01+05:45",
            345,
            "2026-04-01",
            false,
        ),
    ] {
        assert_eq!(
            classify(at, now, &Calendar::Offset { minutes }),
            Some(TimeForm::Date {
                date: date.into(),
                shows_year
            })
        );
        assert_eq!(
            classify(now, at, &Calendar::Offset { minutes }),
            Some(TimeForm::JustNow)
        );
    }
    let local = Calendar::Local {
        at: LocalDay(2026, 11, 1),
        now: LocalDay(2026, 11, 1),
    };
    for zone in [&local, &Calendar::Timestamps {}] {
        assert_eq!(
            classify("2026-11-01T01:30:00-04:00", "2026-11-01T01:30:00-05:00", zone),
            Some(TimeForm::Hours { count: 1 })
        );
        assert_eq!(
            classify("2026-11-01T00:00:00-04:00", "2026-11-01T23:59:00-05:00", zone),
            Some(TimeForm::Hours { count: 23 })
        );
    }
    assert_eq!(
        classify("2026-04-01T00:00:00.000000001Z", "2026-04-01T00:00:45Z", &fixed),
        Some(TimeForm::JustNow)
    );
}

#[test]
fn validated_wire_days_and_fraction_precision() {
    use persona_core::state::utc_timestamp;
    for (day, next) in [
        ("0000-02-29", "0000-03-01"),
        ("1969-12-31", "1970-01-01"),
        ("2000-02-29", "2000-03-01"),
        ("9999-12-30", "9999-12-31"),
    ] {
        let end = format!("{next}T00:00:00Z");
        let midnight = utc_timestamp(&end).unwrap();
        let at = format!("{day}t23:59:59.999999999999z");
        assert_eq!(utc_timestamp(&at), Some(midnight - 1));
        assert_eq!(
            classify(&at, &end, &Calendar::Timestamps {}),
            Some(TimeForm::Date {
                date: day.into(),
                shows_year: day[..4] != next[..4],
            })
        );
        for precision in 1..=18 {
            let digits = "1".repeat(precision);
            let fraction = "111111111"[..precision.min(9)].parse::<i128>().unwrap()
                * 10i128.pow(9u32.saturating_sub(precision as u32));
            let timestamp = format!("{next}T00:00:00.{digits}+00:00");
            assert_eq!(utc_timestamp(&timestamp), Some(midnight + fraction));
            assert!(utc_timestamp(&timestamp.replace('+', "x+")).is_none());
        }
    }
    for raw in [
        "1900-02-29T00:00:00Z",
        "2026-12-31T24:00:00Z",
        "0000-01-01T00:00:00+24:00",
        "2026-12-31T23:59:60Z",
        "2026-12-31T23:59:59.Z",
        "2026-12-31T23:59:59.01-01:60",
    ] {
        assert!(utc_timestamp(raw).is_none());
    }
}

#[test]
fn string_passes_numeric_edges_and_deep_input() {
    let text = "🌻a".repeat(6000);
    let result = clip(&json!({"a":text}).to_string(), Encoding::Sdk).unwrap();
    let expected = format!("{}\n…（已截断，共 30000 字节）", "🌻a".repeat(2457));
    assert_eq!(result, json!({"a":expected}).to_string());
    let medium = vec!["a".repeat(5000); 6];
    let result = clip(&json!({"b":medium}).to_string(), Encoding::Go).unwrap();
    let value: Value = serde_json::from_str(&result).unwrap();
    assert_eq!(value.as_object().unwrap().len(), 1);
    for s in value["b"].as_array().unwrap() {
        assert_eq!(
            s,
            &json!(format!(
                "{}\n…（已截断，共 5000 字节）",
                "a".repeat((MAX_INPUT - 25) / 6 - 48)
            ))
        );
    }
    let raw = format!(" \n{{\"n\":1e1000,\"x\": [{}]}}\t", "0,".repeat(18000) + "1");
    let result = clip(&raw, Encoding::Go).unwrap();
    assert!(result.starts_with("{\"n\":1e1000,"));
    assert!(result.contains(&format!("共 {} 字节", raw.len())));
    let deep = format!("{{\"a\":{}0{} }}", "[".repeat(15000), "]".repeat(15000));
    let out = clip(&deep, Encoding::Go).unwrap();
    assert!(out.starts_with(r#"{"a":[],"zz_persona_clipped":{"note":"Omitted 1 array items and 0 object fields."#));
    for s in [" [] ", " -0", "true", r#"{"zz_persona_clipped":null}"#] {
        assert_eq!(clip(s, Encoding::Go).unwrap(), s);
    }
}

#[test]
fn duplicate_property_positions_and_encoder_numbers() {
    for (raw, expected) in [
        (r#"{"b":1,"a":2,"b":3}"#, r#"{"b":3,"a":2}"#),
        (r#"{"\ud800":1,"\ud801":2,"\ud800":3}"#, r#"{"\ud800":3,"\ud801":2}"#),
        (r#"{"b":[1],"a":0,"\u0062":{"x":1},"b":[2,3]}"#, r#"{"b":[2,3],"a":0}"#),
        (
            r#"{"2":1,"00":3,"10":5,"z":2,"00":0}"#,
            r#"{"2":1,"10":5,"00":0,"z":2}"#,
        ),
    ] {
        assert_eq!(clip(raw, Encoding::Sdk).unwrap(), expected);
        assert_eq!(clip(raw, Encoding::Go).unwrap(), raw);
    }
    let numbers = r#"{"a":[1e-07,1e-09,1e-10,1e20,1e21]}"#;
    let padded = format!("{numbers}{}", " ".repeat(MAX_INPUT));
    for mode in [Encoding::Go, Encoding::Sdk] {
        assert_eq!(
            clip(&padded, mode).unwrap(),
            r#"{"a":[1e-7,1e-9,1e-10,100000000000000000000,1e+21]}"#
        );
    }
}

#[test]
fn malformed_attributes_do_not_swallow_the_next_valid_field() {
    for prefix in ["flag", "other=bare", "flag other=bare", "attr = raw"] {
        let message = format!(
            r#"<persona-context {prefix} kind="forward" url="persona://session/m/s" msg="id">hi</persona-context>"#
        );
        let read = forward(json!({"operation":"read", "message":message}));
        assert_eq!(read["groups"], json!([[0]]));
        assert_eq!(read["blocks"][0]["origin"]["item"], "id");
    }
}

#[test]
fn malformed_input_never_supplies_the_result() {
    for text in ["null", "[1]", "", "{}", "{", r#"{"expected":{}}"#, "[]", "{}{}"] {
        assert!(forward::project_json(text).is_err());
        assert!(time_rule::project_json(text).is_err());
        assert!(input_clip::project_json(text).is_err());
    }
    for text in [
        r#"{"operation":"budget","count":31}"#,
        r#"{"operation":"budget","count":0}"#,
        r#"{"operation":"write","blocks":[]}"#,
        r#"{"operation":"write","blocks":[["a","b","c",{},"x"]]}"#,
        r#"{"operation":"read","message":"x","message":"y"}"#,
        r#"{"operation":"read","message":"x","expected":{}}"#,
    ] {
        assert!(forward::project_json(text).is_err(), "{text}");
    }
    for key in ["", "msg", "kind", "title", "url", "z\">", "a b"] {
        let mut b = block("a", "", "x");
        b["attributes"][key] = json!("injected");
        assert!(forward::project_json(&json!({"operation":"write","blocks":[b]}).to_string()).is_err());
    }
    assert!(
        forward::project_json(&json!({"operation":"write","blocks":vec![block("a","","x");31]}).to_string()).is_err()
    );
    for calendar in [
        json!({"source":"local","at":[2025,2,29],"now":[2025,3,1]}),
        json!({"source":"offset","minutes":1440}),
        json!({"source":"timestamps","extra":0}),
        json!({"source":"system"}),
        json!(["timestamps"]),
    ] {
        let input = json!({"at":"2025-02-28T19:00:00Z","now":"2025-03-01T12:00:00Z","calendar":calendar});
        assert!(time_rule::project_json(&input.to_string()).is_err(), "{input}");
    }
    for bad in [
        r#"{"encoding":"other","json":"{}"}"#,
        r#"{"encoding":"sdk","json":{}}"#,
        r#"{"encoding":"sdk","json":"1 2"}"#,
        r#"{"encoding":"go","json":"{","expected":"{}"}"#,
    ] {
        assert!(input_clip::project_json(bad).is_err());
    }
}

#[test]
#[ignore = "requires the Go toolchain, Node and installed web dependencies"]
fn differential_against_web_go_and_runtime() {
    let mut cases = fixtures();
    for mode in ["go", "sdk"] {
        for raw in [
            r#"{"b":1,"a":2,"b":3}"#.to_owned(),
            r#"{"\ud800":1,"\ud801":2,"\ud800":3}"#.to_owned(),
            format!(
                r#"{{"b":1e1000,"a":2,"b":3.0,"values":[{}]}}"#,
                "1,".repeat(14000) + "1"
            ),
            format!(r#"{{"b":1e1000,"a":2,"b":3.0,"long":"{}"}}"#, "x".repeat(26000)),
            format!(
                r#"{{"a":[1e-07,1e-09,1e-10,1e20,1e21],"values":[{}]}}"#,
                "0,".repeat(14000) + "0"
            ),
            format!(
                r#"{{"\ud800":"hi\ud800","a":"\udcff","v":[{}]}}"#,
                "10,".repeat(11000) + "0"
            ),
            format!(r#"{{"n":-0,"k":1e1000,"v":[{}]}}"#, "null,".repeat(5500) + "0"),
            format!(
                r#"{{"a":"\ud800{}","v":[{}]}}"#,
                "x".repeat(14000),
                "true,".repeat(5300) + "0"
            ),
        ] {
            cases[mode]
                .as_array_mut()
                .unwrap()
                .push(json!({"name":"encoder edges", "input":{"encoding":mode, "json":raw}}));
        }
        for text in ["a", "🌻a", "\"\\\n", "<>&\u{2028}\u{2029}"] {
            for count in [1, 2, 5, 11, 91] {
                let s = text.repeat(30000 / count);
                let raw = json!({"a":vec![s;count],"b":[true,null,0.25,1e-6,1e-7,1e20,1e21],"z":"small"}).to_string();
                cases[mode]
                    .as_array_mut()
                    .unwrap()
                    .push(json!({"name":"strings", "input":{"encoding":mode, "json":raw}}));
            }
        }
    }
    // The oracle receives only requests, never the expected values or the Rust results.
    let mut requests = json!({});
    for (key, rows) in cases.as_object().unwrap() {
        requests[key] = Value::Array(rows.as_array().unwrap().iter().map(|r| r["input"].clone()).collect());
    }
    let mut child = Command::new("node")
        .arg("../../tests/message_differential.mjs")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    child
        .stdin
        .take()
        .unwrap()
        .write_all(requests.to_string().as_bytes())
        .unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success());
    let readers: Value = serde_json::from_slice(&output.stdout).unwrap();
    for (suite, rows) in cases.as_object().unwrap() {
        let actual = readers[suite].as_array().unwrap();
        assert_eq!(actual.len(), rows.as_array().unwrap().len());
        for (row, expected) in rows.as_array().unwrap().iter().zip(actual) {
            verify(suite, &row["input"], expected, row["name"].as_str().unwrap());
        }
        println!(
            "{suite}: {}/{} complete results, zero differences",
            actual.len(),
            actual.len()
        );
    }
}
