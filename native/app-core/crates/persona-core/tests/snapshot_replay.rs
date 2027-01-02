use std::collections::BTreeSet;

use persona_core::{REPLAY_LIMIT, agent_highlights, speakers_align, todo_push};
use serde_json::{Value, json};

type Project = fn(&str) -> Result<String, &'static str>;

fn run(project: Project, input: Value) -> Value {
    serde_json::from_str(&project(&input.to_string()).unwrap()).unwrap()
}

fn same(actual: &Value, expected: &Value) -> bool {
    match (actual, expected) {
        (Value::Number(a), Value::Number(b)) => (a.as_f64().unwrap() - b.as_f64().unwrap()).abs() <= 1e-9,
        (Value::Object(a), Value::Object(b)) => {
            a.len() == b.len() && b.iter().all(|(k, v)| a.get(k).is_some_and(|x| same(x, v)))
        }
        (Value::Array(a), Value::Array(b)) => a.len() == b.len() && a.iter().zip(b).all(|(a, b)| same(a, b)),
        _ => actual == expected,
    }
}

#[test]
fn utf8_bytes_bound_real_requests() {
    for (project, raw) in [
        (
            speakers_align::project_json as Project,
            r#"{"operation":"number","input":{"raw_turns":[[0,1,"🐾"]]}}"#,
        ),
        (
            agent_highlights::project_json,
            r#"{"now":"2026-12-01T00:00:00Z","records":[]}"#,
        ),
        (
            todo_push::project_json,
            r#"{"owner":"m","todo":{"id":"t","recommend":"🐾","asked_at":"2026-01-01T00:00:00Z"}}"#,
        ),
    ] {
        let control = project(raw).unwrap();
        let padded = format!("{raw}{}", " ".repeat(REPLAY_LIMIT - raw.len()));
        assert_eq!(project(&padded).unwrap(), control);
        assert!(project(&(padded + " ")).is_err());
    }
}

#[test]
fn numbering_is_independent_of_order_and_matches_only_once() {
    for old in ["s1", "s2", "s10"] {
        for left in 1..=10 {
            for right in 1..=10 {
                for swapped in [true, false] {
                    let mut raw = [[0, left], [10, 10 + right]];
                    if swapped {
                        raw.reverse();
                    }
                    let turns = raw.map(|[a, b]| json!([a, b, if a == 0 { "later_key" } else { "a" }]));
                    let result = run(
                        speakers_align::project_json,
                        json!({"operation":"pair","input":{
                        "prev_turns":[[0,18,old],[1,20,old]],"raw_turns":turns,"next":11,
                        "people":[{"id":old,"me":true,"name":"  User "}]}}),
                    );
                    assert_eq!(result["next"], 12);
                    assert_eq!(
                        result["people"],
                        json!([{"id":old,"me":true,"name":"User"},{"id":"s11"}])
                    );
                    let first = usize::from(swapped);
                    assert_eq!(result["turns"][first][2], if left >= right { old } else { "s11" });
                    assert_eq!(result["turns"][1 - first][2], if left >= right { "s11" } else { old });
                }
            }
        }
    }
}

#[test]
fn sparse_scan_preserves_enclosing_tracks_numeric_ties_and_candidate_limits() {
    for n in [2, 9, 10, 63, 127] {
        let mut turns = vec![json!([0, 1, " long "]), json!([n + 2, n + 5, "long"])];
        turns.extend((1..=n).map(|i| json!([i, i + 1, format!("c{i}")])));
        for _ in 0..2 {
            let request = json!({"operation":"pair","input":{"raw_turns":turns,
                "prev_turns":[[n+2,n+5,"s10"],[n+2,n+5,"s2"],[1,2,"s1"]]}});
            let result = run(speakers_align::project_json, request);
            for (raw, paired) in turns.iter().zip(result["turns"].as_array().unwrap()) {
                match raw[2].as_str().unwrap().trim() {
                    "long" => assert_eq!(paired[2], "s2"),
                    "c1" => assert_eq!(paired[2], "s1"),
                    _ => assert_ne!(paired[2], "s10"),
                }
            }
            turns.reverse();
        }
    }
    let prev: Vec<_> = (1..=256).map(|i| json!([0, 1, format!("s{i}")])).collect();
    for n in [512, 513] {
        let raw: Vec<_> = (0..n).map(|i| json!([0, 1, format!("{i:03}")])).collect();
        let input = json!({"operation":"pair","input":{"raw_turns":raw,"prev_turns":prev}});
        let result = speakers_align::project_json(&input.to_string());
        if n == 512 {
            let answer: Value = serde_json::from_str(&result.unwrap()).unwrap();
            for i in 0..n {
                assert_eq!(answer["turns"][i][2], format!("s{}", i + 1));
            }
        } else {
            assert!(result.is_err());
        }
    }
}

#[test]
fn attribution_keeps_lexical_wire_order_and_trim_validates_the_discarded_suffix() {
    let input = r#"{"operation":"align","input":{"turns":[[0,2,"s2"],[0,2,"s10"]],"covered":[[0,2]],"timing":"exact","quality":"ok","segments":[{"start":0,"end":2,"source":"hub"}]}}"#;
    assert_eq!(
        speakers_align::project_json(input).unwrap(),
        r#"{"results":[{"over":{"s10":2.0,"s2":2.0},"speaker":"s2","speaker_unsure":true}]}"#
    );
    let bad = r#"{"operation":"trim","input":{"length":1,"turns":[[0,5,"s1"],[9,9,"s2"]]}}"#;
    assert!(speakers_align::project_json(bad).is_err());
}

#[test]
fn overlap_is_a_union_before_merging_and_thresholds_are_not_rounded_for_display() {
    for split in 1..10 {
        for quality in ["ok", "low"] {
            for minor in [false, true] {
                let got = run(
                    speakers_align::project_json,
                    json!({"operation":"align","input":{
                    "turns":[[0,split,"s10"],[0,split,"s10"],[split,10,"s2"]],"covered":[[0,3],[1,5]],
                    "timing":"exact","quality":quality,"next":11,"people":[{"id":"s10","minor":minor},{"id":"s2"}],
                    "segments":[{"start":0,"end":10,"source":"device"}]}}),
                );
                let row = &got["results"][0];
                assert_eq!(row["over"]["s10"].as_f64(), Some(split.into()));
                assert_eq!(row["speaker"], if split > 5 { "s10" } else { "s2" });
                assert_eq!(
                    row["speaker_unsure"],
                    quality == "low" || (3..=7).contains(&split) || (minor && split > 5)
                );
            }
        }
    }
    let got = run(
        speakers_align::project_json,
        json!({"operation":"stats","input":{
        "turns":[[0,8,"s1"],[5,10,"s1"],[10,19,"s2"]],"covered":[[0,20]],"timing":"turn","next":4,
        "people":[{"id":"s3"},{"id":"s1"},{"id":"s2","merged_into":"s1"}],
        "segments":[{"start":0,"end":19,"source":"hub"}]}}),
    );
    assert!(same(
        &got,
        &json!({"original":{"s1":[10,1],"s2":[9,0]},"merged":{"s1":[19,1]},"minor_ids":["s3","s1"]})
    ));
}

#[test]
fn absent_and_null_timeline_lists_are_empty_but_not_arbitrary_values() {
    let empty = json!({"turns":[], "people":[], "next":1});
    for (op, input, lists, expected) in [
        ("number", json!({}), vec!["raw_turns"], empty.clone()),
        ("pair", json!({}), vec!["raw_turns", "prev_turns"], empty),
        ("trim", json!({"length":1}), vec!["turns"], json!({"turns":[]})),
        (
            "align",
            json!({"timing":"turn", "quality":"ok"}),
            vec!["turns", "covered", "segments"],
            json!({"results":[]}),
        ),
        (
            "stats",
            json!({"timing":"exact"}),
            vec!["turns", "covered", "segments"],
            json!({"original":{}, "merged":{}, "minor_ids":[]}),
        ),
        (
            "quality",
            json!({"timing":"exact", "duration":100, "attendees":3}),
            vec!["turns", "covered", "segments"],
            json!({"quality":"low", "reason":"too_little_speech"}),
        ),
    ] {
        let request = |body: &Value| json!({"operation":op, "input":body});
        assert_eq!(run(speakers_align::project_json, request(&input)), expected, "{op}");
        for field in lists {
            let mut body = input.clone();
            for value in [Value::Null, json!([])] {
                body[field] = value;
                assert_eq!(
                    run(speakers_align::project_json, request(&body)),
                    expected,
                    "{op}.{field}"
                );
            }
            for bad in [json!({}), json!(false), json!([null])] {
                body[field] = bad;
                assert!(
                    speakers_align::project_json(&request(&body).to_string()).is_err(),
                    "{op}.{field}"
                );
            }
        }
    }
}

#[test]
fn malformed_timelines_and_expansion_are_refused() {
    for turn in [
        json!([0, 0, "c"]),
        json!([1, 0, "c"]),
        json!([-1, 1, "c"]),
        json!([0, 1, " "]),
        json!([1, 2]),
        json!([0, 1, "c", 2]),
    ] {
        let input = json!({"operation":"number","input":{"raw_turns":[turn]}});
        assert!(speakers_align::project_json(&input.to_string()).is_err());
    }
    for prev in ["s0", "s001", "S1", "s+1", "s9223372036854775807"] {
        let request = json!({"operation":"pair","input":{"prev_turns":[[0,5,prev]],"raw_turns":[[0,5,"c"]]}});
        assert!(speakers_align::project_json(&request.to_string()).is_err());
    }
    let dense: Vec<_> = (1..=400).map(|i| json!([0, 5, format!("s{i}")])).collect();
    let input = json!({"operation":"pair","input":{"prev_turns":dense,"raw_turns":dense}}).to_string();
    assert!(input.len() < REPLAY_LIMIT && speakers_align::project_json(&input).is_err());
    for bad in [
        r#"{"operation":{"number":null},"input":{"raw_turns":[]}}"#,
        r#"{"operation":"stats","input":{"turns":[],"segments":[],"covered":[],"timing":"future"}}"#,
        r#"{"operation":"number","input":{"raw_turns":[[0,1e309,"x"]]}}"#,
        r#"{"operation":"trim","input":{"length":1,"turns":[],"length":2}}"#,
        r#"{"operation":"pair","input":{"prev_turns":[],"raw_turns":[],"next":3,"people":[{"id":"s1","merged_into":"s2"},{"id":"s2","merged_into":"s1"}]}}"#,
    ] {
        assert!(speakers_align::project_json(bad).is_err(), "{bad}");
    }
}

#[test]
fn caps_and_dedup_apply_after_visibility_with_a_total_tie_break() {
    let now = "2026-12-07T12:00:00Z";
    for n in [0, 1, 14, 15, 16, 24, 25, 26, 40] {
        let mut records = Vec::new();
        for i in (0..n).rev() {
            for state in ["needs_you", "working", "idle"] {
                let row = json!({"machine_id":"m", "session_id":format!("{state}-{i:03}"), "state":state});
                records.push(json!({"session":row,"hidden_by_directory":true}));
                records.push(json!({"session":row,"last_opened_at":"2026-12-04T12:00:00Z"}));
                records.push(json!({"session":row,"pin_session":true}));
            }
        }
        let result = run(agent_highlights::project_json, json!({"now":now,"records":records}));
        let groups = result["groups"].as_array().unwrap();
        assert_eq!(groups.len(), if n == 0 { 0 } else { 3 });
        for (group, (state, cap)) in groups.iter().zip([("needs_you", n), ("working", 25), ("idle", 15)]) {
            let items = group["items"].as_array().unwrap();
            assert_eq!(items.len(), n.min(cap));
            for (i, item) in items.iter().enumerate() {
                assert_eq!(item["session_id"], format!("{state}-{i:03}"));
                assert_eq!(item["pinned"], false);
            }
        }
    }
}

#[test]
fn equal_concatenated_keys_retain_arrival_order_across_the_cut() {
    for (state, cap) in [("needs_you", 36), ("working", 25), ("idle", 15)] {
        let records: Vec<_> = (0..36)
            .map(|i| {
                json!({
                    "session":{"state":state,"title":i.to_string(),
                        "machine_id":format!("{}m", "\0".repeat(i)), "session_id":format!("s{}", "\0".repeat(36-i))},
                    "last_opened_at":"2026-12-04T12:00:00Z"
                })
            })
            .collect();
        let mut request = json!({"now":"2026-12-07T12:00:00Z", "records": records});
        let result = run(agent_highlights::project_json, request.clone());
        let items = result["groups"][0]["items"].as_array().unwrap();
        assert_eq!(items.len(), cap);
        for (i, item) in items.iter().enumerate() {
            assert_eq!(item["summary"]["title"], i.to_string());
        }
        request["records"][35]["session"]["rev"] = json!(false);
        assert!(agent_highlights::project_json(&request.to_string()).is_err());
    }
}

#[test]
fn exact_stop_window_unknown_phase_and_sparse_summary() {
    for (stamp, included) in [
        ("2026-12-06T11:59:59.999999999Z", false),
        ("2026-12-06T12:00:00Z", true),
    ] {
        let result = run(
            agent_highlights::project_json,
            json!({"now":"2026-12-07T13:00:00+01:00", "records":[
                {"session":{"machine_id":"m","session_id":"stop","updated_at":stamp,"turn_error":"stop"}},
                {"session":{"machine_id":"m","session_id":"fresh","state":"working","last_text":"🪴".repeat(205),
                    "queued":["private"], "view":{"phase":"next","counted":true,"rank":0}}}
            ]}),
        );
        let groups = result["groups"].as_array().unwrap();
        assert_eq!(groups.len(), 1 + usize::from(included));
        let item = &groups.last().unwrap()["items"][0];
        assert_eq!(item["reason_code"], "working");
        assert_eq!(item["summary"]["view"]["phase"], "next");
        assert_eq!(item["summary"]["last_text"], "🪴".repeat(200));
        assert_eq!(item["summary"]["current_summary"], "🪴".repeat(79) + "…");
        assert!(item["summary"].get("queued").is_none());
    }
}

#[test]
fn only_explicit_answer_can_offer_whole_distinct_options() {
    let labels = ["A", " B ", "A", "", "\u{3000}", "b", "c", "🪴"];
    for bitset in 0..1 << labels.len() {
        let options: Vec<_> = labels
            .iter()
            .enumerate()
            .filter(|(i, _)| bitset & (1 << i) != 0)
            .map(|(_, s)| *s)
            .collect();
        for rule in ["", "answer", "open_only", "future"] {
            let got = run(
                todo_push::project_json,
                json!({"owner":"", "todo":{
                "id":"t","recommend":"🪴", "asked_at":"2026-01-01T02:00:00.123400+02:00",
                "options":options,"ask":"q","lockscreen":rule,"responses":["extra"]}}),
            );
            let row = &got["todo"];
            assert_eq!(row["asked_at"], "2026-01-01T00:00:00.1234Z");
            assert!(row.get("manager").is_none() && row.get("responses").is_none());
            assert_eq!(row.get("ask").is_some(), !rule.is_empty());
            let mut expected = Vec::new();
            if rule == "answer" {
                let mut seen = BTreeSet::new();
                expected.extend(
                    options
                        .iter()
                        .copied()
                        .filter(|s| !s.trim().is_empty() && seen.insert(*s)),
                );
                expected.sort_by_key(|s| *s != "🪴");
                expected.truncate(4);
            }
            assert_eq!(got["mutable_content"], !expected.is_empty());
            if expected.is_empty() {
                assert!(row.get("options").is_none());
            } else {
                assert_eq!(row["options"], json!(expected));
            }
            if matches!(rule, "future" | "open_only") {
                assert_eq!(row["lockscreen"], "open_only");
                assert_eq!(got["category"], "TODO_DECIDE_OPEN");
            }
        }
    }
}

#[test]
fn null_signals_are_zero_values_not_a_failed_fleet() {
    let row = json!({"state":"working", "session_id":"s", "machine_id":"m", "title":null,
        "quiet":null, "pending_interactions":null, "view":{"phase":null,"rank":null,"counted":null},
        "capabilities":{"permission_modes":[null,"plan","future"]}});
    let result = run(
        agent_highlights::project_json,
        json!({"now":"2026-12-07T12:00:00Z",
        "records":[{"session":row,"pin_session":null,"muted":null,"open_ema":null}]}),
    );
    let item = &result["groups"][0]["items"][0];
    assert_eq!(item["reason_code"], "working");
    assert_eq!(item["summary"]["view"], json!({"phase":"","rank":0}));
    assert_eq!(item["summary"]["capabilities"]["permission_modes"], json!(["plan"]));
}

#[test]
fn embedded_rule_aliases_and_url_fragments_follow_the_bus_reader() {
    let input = |rule: &str, link: &str| {
        json!({"owner":"m","todo":{"id":"t","asked_at":"2026-01-01T1:01:59Z",
        "recommend":"A", "LOCKSCREEN":rule,"options":[null, "B"], "link":link}})
    };
    let open = run(todo_push::project_json, input("new", "https://example.com/?x\u{1}"));
    assert_eq!(open["category"], "TODO_DECIDE_OPEN");
    assert_eq!(open["todo"]["lockscreen"], "open_only");
    assert!(open["todo"].get("link").is_none());
    let fragment = "https://example.com/#x\u{1}";
    let answer = run(todo_push::project_json, input("answer", fragment));
    assert_eq!(answer["todo"]["link"], fragment);
    assert_eq!(answer["todo"]["options"], json!(["B"]));
    assert_eq!(answer["todo"]["asked_at"], "2026-01-01T01:01:59Z");
}

#[test]
fn push_keeps_original_host_spelling_first_colon_and_go_escaping() {
    for (link, keep) in [
        ("https://a:1:2/", false),
        ("http://:88", true),
        ("https://EXAMPLE.org:443/%20?x=%zz", true),
        ("https://%ff.example.org/", true),
        ("https://%25.example.org/", true),
        ("https://%41.example.org/", false),
        ("https://example.org/#x%zz", false),
    ] {
        let request = json!({"owner":"m", "todo":{"id":"t", "recommend":"<A>&\u{2028}\u{2029}",
            "asked_at":"2026-01-01T1:00:00,12345678999+01:00", "link":format!(" {link} ")}});
        let encoded = todo_push::project_json(&request.to_string()).unwrap();
        assert!(encoded.contains(r#""recommend":"\u003cA\u003e\u0026\u2028\u2029""#));
        let got: Value = serde_json::from_str(&encoded).unwrap();
        assert_eq!(got["todo"]["link"].as_str(), keep.then_some(link));
        assert_eq!(got["todo"]["asked_at"], "2026-01-01T00:00:00.123456789Z");
    }
    for alias in ["locKscreen", "lockſcreen", "LOCKSCREEN"] {
        let raw = json!({"owner":"m", "todo":{"id":"t", "asked_at":"2026-01-01T00:00:00Z", "recommend":"a",
            "lockscreen":null, (alias):"answer"}});
        assert!(todo_push::project_json(&raw.to_string()).is_err());
    }
}

#[test]
fn refuse_bad_clocks_tags_or_positional_objects() {
    for case in [
        r#"{"now":"2026-02-30T00:00:00Z","records":[]}"#,
        r#"{"now":"2026-01-01T00:00:00Z","records":[{"session":[]}]}"#,
        r#"{"now":"2026-01-01T00:00:00Z","records":[{"session":{},"open_ema":1e309}]}"#,
        r#"{"now":"2026-01-01T00:00:00Z","records":[{"session":{"view":{"phase":{}}}}]}"#,
    ] {
        assert!(agent_highlights::project_json(case).is_err(), "{case}");
    }
    let null_rule = json!({"owner":"m","todo":{"id":"t","asked_at":"2026-01-01T00:00:00Z","recommend":"a",
        "lockscreen":null, "ask":"not-forwarded", "options":["a"]}});
    assert_eq!(
        run(todo_push::project_json, null_rule),
        json!({
            "category":"TODO_DECIDE", "mutable_content":false,
            "todo":{"id":"t","asked_at":"2026-01-01T00:00:00Z","recommend":"a","manager":"m"}
        })
    );
    for rule in [
        r#"{"answer":null}"#,
        "true",
        "[]",
        "1",
        r#""answer","LOCKSCREEN":"open_only""#,
        r#""answer","lockscreen":"open_only""#,
    ] {
        let raw =
            r#"{"owner":"m","todo":{"id":"t","recommend":"a","asked_at":"2026-01-01T00:00:00Z","lockscreen":RULE}}"#
                .replace("RULE", rule);
        assert!(todo_push::project_json(&raw).is_err(), "{raw}");
    }
}

#[test]
fn complete_official_snapshots_and_closed_requests() {
    let manifest: Value =
        serde_json::from_str(include_str!("../../../tests/alignment_highlights_push_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    for (suite, count, project, document) in [
        (
            "speakers_align",
            23,
            speakers_align::project_json as Project,
            include_str!("../../../../../spec/fixtures/speakers-align/cases.json"),
        ),
        (
            "agent_highlights",
            4,
            agent_highlights::project_json,
            include_str!("../../../../../spec/fixtures/agent-highlights/ranking.json"),
        ),
        (
            "todo_push",
            8,
            todo_push::project_json,
            include_str!("../../../../../spec/fixtures/todo-push/todo_decide_push.json"),
        ),
    ] {
        let doc: Value = serde_json::from_str(document).unwrap();
        assert_eq!(doc["version"], 1);
        let rows = doc["cases"].as_array().unwrap();
        let names: Vec<_> = rows.iter().map(|c| c["name"].as_str().unwrap()).collect();
        assert_eq!(names.len(), count);
        assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(manifest[suite], json!(names));
        for row in rows {
            let input = if suite == "speakers_align" {
                json!({"operation":row["kind"], "input":row["input"]})
            } else {
                row["input"].clone()
            };
            let got = run(project, input);
            assert!(same(&got, &row["expected"]), "{}: {got}", row["name"]);
            assert!(project(&row.to_string()).is_err());
        }
        for bad in ["", "{", "null", "{}", "[]", "false", "{}{}"] {
            assert!(project(bad).is_err());
        }
    }
}
