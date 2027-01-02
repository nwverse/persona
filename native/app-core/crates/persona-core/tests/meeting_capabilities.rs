//! Only inputs cross the projection boundary. The three hosts pin the same ordered names.

#![cfg(any(feature = "meeting-echo", feature = "status-replay"))]

use std::collections::BTreeSet;

use persona_core::REPLAY_LIMIT;
#[cfg(feature = "status-replay")]
use persona_core::{capability_matrix, meeting_transcription_problems};
use serde_json::{Value, json};

type Reader = fn(&str) -> Result<String, &'static str>;

fn cases(suite: &str, raw: &str, count: usize) -> Vec<Value> {
    let manifest: Value =
        serde_json::from_str(include_str!("../../../tests/meeting_capabilities_manifest.json")).unwrap();
    let doc: Value = serde_json::from_str(raw).unwrap();
    assert_eq!(doc["version"], 1);
    let rows = doc["cases"].as_array().unwrap();
    let names: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
    assert_eq!(names.len(), count);
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
    assert_eq!(manifest[suite], json!(names));
    rows.clone()
}

fn read(project: Reader, input: &Value) -> Value {
    serde_json::from_str(&project(&input.to_string()).unwrap()).unwrap()
}

fn check_boundary(project: Reader, input: &Value) {
    for bad in ["", "{", "{}", "{}{}", "null", "[]", "true"] {
        assert!(project(bad).is_err(), "{bad}");
    }
    let mut raw = input.to_string();
    let expected = project(&raw).unwrap();
    raw.push_str(&" ".repeat(REPLAY_LIMIT - raw.len()));
    assert_eq!(project(&raw).unwrap(), expected);
    raw.push(' ');
    assert!(project(&raw).is_err());
}

#[cfg(feature = "meeting-echo")]
mod echo {
    use super::*;
    use persona_core::meeting_echo::project_json;

    #[test]
    fn shared_echo_cases() {
        let rows = cases(
            "meeting_echo",
            include_str!("../../../../../spec/fixtures/meeting-echo/cases.json"),
            25,
        );
        check_boundary(project_json, &rows[0]["input"]);
        for row in rows {
            assert_eq!(read(project_json, &row["input"]), row["expected"], "{}", row["name"]);
        }
    }

    fn echoes(start: f64, end: f64, text: &str, spans: Value) -> bool {
        let input = json!({"line": {"start": start, "end": end, "text": text}, "spans": spans});
        read(project_json, &input)["echo"].as_bool().unwrap()
    }

    #[test]
    fn inclusive_edges_and_point_lines_do_not_share_a_margin_with_old_spans() {
        let span = json!([{"start": 10, "end": 20, "text": "abcd"}]);
        for t in [9.5_f64.next_down(), 9.5, 20.5, 20.5_f64.next_up()] {
            for end in [t, t - 11.0] {
                assert_eq!(echoes(t, end, "ab", span.clone()), (9.5..=20.5).contains(&t));
            }
        }
        assert!(echoes(1.0, 9.5, "ab", span.clone()));
        assert!(!echoes(1.0, 9.5_f64.next_down(), "ab", span));
        for legacy in [
            json!([{"start": 10, "end": 20}]),
            json!([{"start": 10, "end": 20, "text": ""}]),
        ] {
            for t in [9.9, 10.0, 20.0, 20.1] {
                assert_eq!(echoes(t, t - 1.0, "", legacy.clone()), (10.0..=20.0).contains(&t));
            }
            assert!(echoes(18.0, 22.0, "", legacy.clone()));
            assert!(!echoes(18.0, 22.0_f64.next_up(), "", legacy));
        }
        let raw = r#"{"line":{"start":0,"end":119.99999999999999,"text":"a"},"spans":[{"start":120.5,"end":122,"text":"a"}]}"#;
        assert_eq!(project_json(raw).unwrap(), r#"{"echo":false}"#);
    }

    #[test]
    fn containment_counts_unique_scalar_pairs_of_the_line_only() {
        let letters = "abcdefghijklmnopqrstuvwxyz";
        for total in 1..letters.len() {
            let text = &letters[..=total];
            for found in 0..=total {
                let spoken = &text[..=found];
                let span = json!([{"start":0,"end":1,"text":spoken}]);
                assert_eq!(echoes(0.0, 1.0, text, span), found * 5 >= total * 3);
            }
        }
        for (line, spoken, want) in [
            ("ababababcd", "aba", false),  // repeated hits cannot improve two of four
            ("abcdefefef", "abcd", false), // the reverse pair fe makes six pairs
            ("abcdeeeee", "abcd", true),   // repeated misses cannot lower three of five
            ("", "abc", false),
            ("!", "!", false),
            ("a", " ", false), // a nonempty span never falls back to the old rule
            ("\u{16ee}\u{0301}", "\u{16ee}", false),
            ("Cafe\u{301}\u{301} \u{2460}", "CAFÉ1", true),
            ("ＡİΣ", "aiσ", true),
            ("㋐ ﾊﾞ", "アバ", true),
            ("𐐀", "x𐐨y", true),
            ("\u{323b0}\u{11de0}", "\u{323b0}\u{11de0}", true),
            ("\u{209d}", "\u{209d}", false), // Unicode 18 compatibility mapping, unassigned in Go 17
            ("e\u{5c8}\u{301}", "e", true),
        ] {
            let span = json!([{"start":0,"end":1,"text":spoken}]);
            assert_eq!(echoes(0.0, 1.0, line, span), want, "{line:?}");
        }
    }

    #[test]
    fn each_span_must_match_on_its_own() {
        let mut spans = vec![];
        for (start, text) in [(0, "abc"), (0, "def"), (2, "abcdef"), (0, "abcdef")] {
            spans.push(json!({"start":start, "end":start+1, "text":text}));
            let want = spans.len() == 4;
            assert_eq!(echoes(0.0, 1.0, "abcdef", json!(spans)), want);
            spans.reverse();
            assert_eq!(echoes(0.0, 1.0, "abcdef", json!(spans)), want);
        }
        assert!(!echoes(0.0, 1.0, "a", json!([])));
    }

    #[test]
    fn both_field_orders_validate_the_whole_window_and_reset_pair_hits() {
        let line = r#""line":{"start":1,"end":2,"text":"ABCDEF"}"#;
        for repeats in [1, 2, 31, 64, 256] {
            let mut spans = vec![json!({"start":1, "end":2, "text":"abcabc"}); repeats];
            for (text, expected) in [("def", Some(false)), ("Ａbcd", Some(true)), ("later", None)] {
                spans.push(json!({"start":1, "end":2, "text":text}));
                if expected.is_none() {
                    spans.last_mut().unwrap()["start"] = Value::Null;
                }
                let list = format!(r#""spans":{}"#, json!(spans));
                for input in [format!("{{{line},{list}}}"), format!("{{{list},{line}}}")] {
                    if let Some(want) = expected {
                        assert_eq!(project_json(&input).unwrap(), json!({"echo":want}).to_string());
                    } else {
                        assert_eq!(project_json(&input).unwrap_err(), "meeting_echo: invalid input");
                    }
                }
            }
        }
        for fields in [
            format!("{line},{line}"),
            format!(r#""spans":[],"spans":[],{line}"#),
            format!(r#""spans":[],{line},"future":true"#),
            format!(r#"{line},"spans":[],{line}"#),
        ] {
            assert!(project_json(&format!("{{{fields}}}")).is_err());
        }
    }

    #[test]
    fn reject_bad_or_nonfinite_times_including_after_a_match() {
        let valid = r#"{"start":0,"end":1,"text":"a"}"#;
        for bad in ["NaN", "-Infinity", "1e400", "-1e400", "null", "true", r#""1""#] {
            for broken in [
                valid.replace(":0,", &format!(":{bad},")),
                valid.replace(":1,", &format!(":{bad},")),
            ] {
                assert!(project_json(&format!(r#"{{"line":{broken},"spans":[]}}"#)).is_err());
                assert!(project_json(&format!(r#"{{"line":{valid},"spans":[{valid},{broken}]}}"#)).is_err());
            }
        }
        for bad in [
            r#"{"line":{"start":0,"end":1},"spans":[]}"#,
            r#"{"line":[0,1,"a"],"spans":[]}"#,
            r#"{"line":{"start":0,"end":1,"text":"a"},"spans":[[0,1,"a"]]}"#,
            r#"{"line":{"start":0,"start":2,"end":1,"text":"a"},"spans":[]}"#,
            r#"{"line":{"start":0,"end":1,"text":"a"},"spans":[{"start":0,"end":1,"text":null}]}"#,
        ] {
            assert!(project_json(bad).is_err(), "{bad}");
        }
    }
}

#[cfg(feature = "status-replay")]
#[test]
fn shared_problems_from_job_or_hub() {
    let project = meeting_transcription_problems::project_json;
    let rows = cases(
        "meeting_transcription_problems",
        include_str!("../../../../../spec/fixtures/meeting-transcription-problems/cases.json"),
        9,
    );
    check_boundary(project, &json!({"problem":"future"}));
    let mut jobs = 0;
    for row in rows {
        let expected = json!({"problem": row["problem"], "kind":row.get("kind").unwrap()});
        if let Some(code) = row.get("extension_code") {
            jobs += 1;
            assert_eq!(read(project, &json!({"extension_code": code})), expected);
        }
        assert_eq!(read(project, &json!({"problem": row["problem"]})), expected);
    }
    assert_eq!(jobs, 7);
    for code in [
        "",
        "bad_frame",
        "no_interim",
        "Upstream_busy",
        "upstream_busy ",
        "future\0code",
    ] {
        assert_eq!(
            read(project, &json!({"extension_code":code})),
            json!({"problem":"upstream_failed","kind":"failed"})
        );
        assert_eq!(
            read(project, &json!({"problem":code})),
            json!({"problem":code,"kind":null})
        );
    }
    for bad in [
        r#"{"extension_code":null}"#,
        r#"{"problem":42}"#,
        r#"{"problem":"a","extension_code":"b"}"#,
        r#"{"problem":"a","problem":"b"}"#,
        r#"{"problem":"a","kind":"busy"}"#,
        r#"["problem","a"]"#,
    ] {
        assert!(project(bad).is_err(), "{bad}");
    }
}

#[cfg(feature = "status-replay")]
#[test]
fn escaped_codes_and_expanded_notices_round_trip() {
    let project = meeting_transcription_problems::project_json;
    for key in ["problem", "extension_code"] {
        let input = format!(r#"{{"{key}":"upstream\u005fbusy"}}"#);
        assert_eq!(project(&input).unwrap(), r#"{"problem":"upstream_busy","kind":"busy"}"#);
    }
    for n in [0, 1, 63, 128, 4096] {
        let code = "\0\n\"🦀".repeat(n);
        assert_eq!(
            read(project, &json!({"problem":code})),
            json!({"problem":code,"kind":null})
        );
        assert_eq!(
            read(project, &json!({"extension_code":code})),
            json!({"problem":"upstream_failed","kind":"failed"})
        );
    }
}

#[cfg(feature = "status-replay")]
#[test]
fn shared_capabilities_and_every_snapshot() {
    let project = capability_matrix::project_json;
    let rows = cases(
        "capability_matrix",
        include_str!("../../../../../spec/fixtures/capability-matrix/cases.json"),
        6,
    );
    check_boundary(project, &rows[0]["input"]);
    for row in &rows {
        assert_eq!(read(project, &row["input"]), row["expected"]);
    }
    // Combine the five independent single-outage answers, not a copy of the production table.
    let keys = [
        "model_configured",
        "launcher_installed",
        "hub_online",
        "push_enabled",
        "channel_connected",
        "work_queued",
    ];
    for mask in 0..64 {
        let mut input = json!({});
        let mut expected = rows[5]["expected"].clone();
        for (i, key) in keys.iter().enumerate() {
            let ready = mask & (1 << i) != 0;
            input[*key] = json!(ready);
            if i < 5 && !ready {
                expected["capabilities"][i] = rows[i]["expected"]["capabilities"][i].clone();
            }
        }
        if mask & 32 == 0 {
            expected["capabilities"][2].as_object_mut().unwrap().remove("queued");
        }
        expected["state"] = json!(match mask & 31 {
            31 => "ok",
            v if v & 3 == 3 => "degraded",
            _ => "blocked",
        });
        assert_eq!(read(project, &input), expected, "{mask:06b}");
    }
    for key in keys {
        let mut bad = rows[0]["input"].clone();
        bad.as_object_mut().unwrap().remove(key);
        assert!(project(&bad.to_string()).is_err());
        bad[key] = json!(0);
        assert!(project(&bad.to_string()).is_err());
    }
    assert!(project("[true,true,true,true,true,false]").is_err());
}
