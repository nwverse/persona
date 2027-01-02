//! All consumers read the same name-only order lock. Only the operation and its inputs cross
//! the boundary. In particular neither the undo flag nor the presence of Markdown is an input.

use persona_core::{REPLAY_LIMIT, minutes_debates, minutes_overview, speakers_names};
use serde_json::{Value, json};
use std::collections::BTreeSet;

type Reader = fn(&str) -> Result<String, &'static str>;
const SUITES: [(&str, usize, Reader); 3] = [
    ("speakers_names", 20, speakers_names::project_json),
    ("minutes_overview", 15, minutes_overview::project_json),
    ("minutes_debates", 15, minutes_debates::project_json),
];

fn project(read: Reader, input: &Value) -> Value {
    serde_json::from_str(&read(&input.to_string()).unwrap()).unwrap()
}

fn edit(input: &Value) -> Value {
    project(speakers_names::project_json, &json!({"kind":"edit", "input":input}))
}

fn check_undo(input: &Value, result: &Value) {
    let mut reverse = input.clone();
    for field in ["people", "edits"] {
        reverse[field] = result[field].clone();
    }
    reverse["ops"] = result["undo"].clone();
    assert!(!reverse["ops"].as_array().unwrap().is_empty());
    assert_eq!(edit(&reverse)["people"], input["people"]);
    assert_eq!(result["verify_undo_roundtrip"], true);
}

#[test]
fn fifty_complete_results_in_manifest_order() {
    let manifest: Value =
        serde_json::from_str(include_str!("../../../tests/meeting_projections_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), SUITES.len());
    let mut markdown = 0;
    for (suite, count, read) in SUITES {
        let path = format!("../../../../spec/fixtures/{}/cases.json", suite.replace('_', "-"));
        let doc: Value = serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap();
        assert_eq!(doc["version"], 1);
        let rows = doc["cases"].as_array().unwrap();
        let names: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
        assert_eq!(names.len(), count);
        assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(manifest[suite], json!(names));
        for row in rows {
            let input = if suite == "speakers_names" {
                json!({"kind":row["kind"], "input":row["input"]})
            } else {
                row["input"].clone()
            };
            let got = project(read, &input);
            assert_eq!(got, row["expected"], "{suite}/{}", row["name"]);
            if got["verify_undo_roundtrip"] == true {
                check_undo(&row["input"], &got);
            }
            if suite != "speakers_names" {
                let other = if suite == "minutes_overview" {
                    minutes_debates::project_json
                } else {
                    minutes_overview::project_json
                };
                assert_eq!(got["markdown"], project(other, &input)["markdown"]);
                markdown += usize::from(got["markdown"].is_string());
            }
            assert!(read(&row.to_string()).is_err());
        }
    }
    assert_eq!(markdown, 25);
}

#[test]
fn rejected_envelopes_are_not_empty_results() {
    for (kind, _, read) in SUITES {
        for invalid in [
            "",
            "null",
            "[]",
            "{}",
            "{",
            "{\"minutes\":[]}",
            "{\"minutes\":null}",
            "{\"minutes\":{},\"minutes\":{}}",
            "{\"minutes\":{},\"expected\":{}}",
            "{\"kind\":\"other\",\"input\":{}}",
            "{\"kind\":\"edit\",\"input\":[]}",
            "{\"kind\":\"display\",\"input\":{}}",
        ] {
            assert!(read(invalid).is_err(), "{kind}: {invalid}");
        }
        let input = if kind == "speakers_names" {
            r#"{"kind":"display","input":{"people":[],"position":{}}}"#
        } else {
            r#"{"minutes":{}}"#
        };
        let at_limit = input.to_owned() + &" ".repeat(REPLAY_LIMIT - input.len());
        assert!(read(&at_limit).is_ok());
        assert!(read(&(at_limit + " ")).is_err());
    }
}

#[test]
fn cycles_never_assign_a_different_identity_and_expansion_is_bounded() {
    let cycle = json!({"kind":"display", "input":{
        "people":[{"id":"s1","merged_into":"s2"},{"id":"s2","merged_into":"s1"},{"id":"s3","merged_into":"s1"}],
        "position":{"speaker":"s3","also":[{"speaker":"s1"},{"speaker":"s2"},{"speaker":"s3"}]}}});
    assert_eq!(
        project(speakers_names::project_json, &cycle),
        json!({"displays":[
        {"kind":"numbered","number":3},{"kind":"numbered","number":1},{"kind":"numbered","number":2}]})
    );
    let people: Vec<_> = (1..=300).map(|i| json!({"id":format!("s{i}")})).collect();
    let ops: Vec<_> = (1..300)
        .map(|i| json!({"op":"merge", "from":format!("s{i}"), "into":format!("s{}",i+1)}))
        .collect();
    let batch = json!({"kind":"edit","input":{"people":people,"stats":{},"next":301,"ops":ops}});
    let raw = batch.to_string();
    assert!(raw.len() < REPLAY_LIMIT);
    assert!(speakers_names::project_json(&raw).is_err());
}

#[test]
fn only_sure_canonical_supporters_displace_the_main_who() {
    for unsure in [false, true] {
        for who in ["A", "a", "", " B "] {
            for supporter_unsure in [false, true] {
                let request = json!({"kind":"display","input":{
                    "people":[{"id":"s1","name":"A"},{"id":"s2","merged_into":"s1"},{"id":"s3","merged_into":"s2"}],
                    "position":{"speaker":"s3","speaker_unsure":unsure,"who":who,"also":[
                        {"speaker":"s4"},{"speaker":"s2","speaker_unsure":supporter_unsure},{"speaker":"s4"}]}}});
                let mut labels = Vec::new();
                let named = json!({"kind":"name","value":"A"});
                if !unsure {
                    labels.push(named.clone());
                } else if !who.is_empty() && (who != "A" || supporter_unsure) {
                    labels.push(json!({"kind":"who","value":who.trim()}));
                }
                labels.push(json!({"kind":"numbered","number":4}));
                if unsure && !supporter_unsure {
                    labels.push(named);
                }
                assert_eq!(
                    project(speakers_names::project_json, &request)["displays"],
                    json!(labels)
                );
            }
        }
    }
}

#[test]
fn combined_seconds_ties_owner_transfer_and_inverse_batches() {
    for (seconds, wins) in [
        (19.0, false),
        (20.0, false),
        (20.0 + 5e-10, false),
        (20.0 + 2e-9, true),
        (80.0, true),
    ] {
        for owner in ["s1", "s2", "s3", ""] {
            for me in [true, false] {
                let mut input = json!({"next":6,"people":[{"id":"s1","name":"A"},{"id":"s2","name":"B"},
                    {"id":"s3","name":"C"},{"id":"s4","merged_into":"s2"},{"id":"s5","merged_into":"s1"}],
                    "stats":{"s1":[25,2],"s2":[seconds,3],"s3":[90,2],"s4":[10,1],"s5":[5,4]},
                    "edits":{"merge":4,"name":2},"ops":[{"op":"name","id":"s3","name":"D","me":owner=="s3"},
                    {"op":"name","id":"s2","name":"  A  ","me":me}]});
                for person in input["people"].as_array_mut().unwrap() {
                    if person["id"] == owner {
                        person["me"] = json!(true);
                    }
                }
                let got = edit(&input);
                let target = if wins { "s2" } else { "s1" };
                assert_eq!(got["edits"], json!({"merge":4,"name":4}));
                for p in got["people"].as_array().unwrap() {
                    if p["id"] == target {
                        assert_eq!(p["name"], "A");
                        assert_eq!(p["me"] == true, me || matches!(owner, "s1" | "s2"));
                    } else if p["id"] != "s3" {
                        assert_eq!(p, &json!({"id":p["id"],"merged_into":target}));
                    }
                }
                check_undo(&input, &got);
            }
        }
    }
}

#[test]
fn edit_rejections_are_atomic_and_parse_the_whole_batch_first() {
    let mut input = json!({"next":3,"people":[{"id":"s1"},{"id":"s2","merged_into":"s1"}],
        "stats":{"s1":[20,1]},"ops":[]});
    for (ops, kind, code) in [
        (json!([]), "invalid", "ops.empty"),
        (json!([{"op":"future"}]), "invalid", "op.unknown"),
        (json!([{"op":"unmerge","id":" "}]), "invalid", "speaker.empty"),
        (json!([{"op":"name","id":"s01"}]), "invalid", "speaker.format"),
        (
            json!([{"op":"merge","from":"s1","into":"s2"}]),
            "invalid",
            "merge.same_speaker",
        ),
        (json!([{"op":"name","id":"s2"}]), "refused", "speaker.merged"),
        (
            json!([{"op":"merge","from":"s2","into":"s1"}]),
            "refused",
            "speaker.already_merged",
        ),
        (json!([{"op":"unmerge","id":"s1"}]), "refused", "speaker.not_merged"),
        (
            json!([{"op":"clear"},{"op":"name","id":"s1"}]),
            "missing",
            "speaker.not_found",
        ),
        (
            json!([{"op":"unmerge","id":"s1"},{"op":"name","id":"s1","name":"\r"}]),
            "invalid",
            "name.multiline",
        ),
        (
            json!([{"op":"name","id":"s1","name":"🌱".repeat(101)}]),
            "invalid",
            "name.too_long",
        ),
    ] {
        input["ops"] = ops;
        assert_eq!(
            edit(&input),
            json!({"error":kind,"error_code":format!("recordingspeakers.{code}")})
        );
    }
    input["ops"] = json!([{"op":"name","id":"s1","name":format!("\u{3000}{} ", "🌱".repeat(100))}]);
    check_undo(&input, &edit(&input));
    input["ops"].as_array_mut().unwrap().push(json!({"op":"clear"}));
    assert_eq!(
        edit(&input),
        json!({"people":[],"edits":{"name":1,"clear":1},"undo":[],"verify_undo_roundtrip":false})
    );
}

#[test]
fn runs_reconstruct_input_without_normalization_or_empty_neighbors() {
    let icons = [
        "progress",
        "schedule",
        "release",
        "performance",
        "metrics",
        "tooling",
        "quality",
        "design",
        "people",
        "customer",
        "budget",
        "risk",
        "general",
    ];
    for icon in icons.into_iter().chain(["Progress", "other"]) {
        for strong in [
            json!(["é", "🌈", "*", "-5%", " ", "x"]),
            json!([null, false, "", "x", "x", "x"]),
            json!(["-5%", "🌈", "x"]),
            json!(["e\u{301}", "🌈", "*", "NEVER", "-5%"]),
        ] {
            let text = "e\u{301}🌈*-5% x-x";
            let request = json!({"minutes":{"start":"2026-12-31T23:59:59.75-03:30","title":"*","when":"now","language":"en",
                "overview":{"groups":[{"topics":[{"title":"T","icon":icon,"bullets":[{"text":text,"strong":strong,"at":0.25}]}]}]}}});
            let view = project(minutes_overview::project_json, &request);
            let topic = &view["overview"]["groups"][0]["topics"][0];
            assert_eq!(topic["icon"], if icons.contains(&icon) { icon } else { "general" });
            let parts = topic["bullets"][0]["segments"].as_array().unwrap();
            assert!(parts.iter().all(|p| !p["text"].as_str().unwrap().is_empty()));
            assert!(parts.windows(2).all(|p| p[0]["bold"] != p[1]["bold"]));
            assert_eq!(
                parts.iter().map(|p| p["text"].as_str().unwrap()).collect::<String>(),
                text
            );
            let md = view["markdown"].as_str().unwrap();
            assert!(md.contains("[00:00:00] ") && md.contains("\\*"));
            if strong[0] == "é" {
                assert_eq!(parts[0], json!({"text":"e\u{301}", "bold":false}));
                assert_eq!(parts[1], json!({"text":"🌈*-5% x", "bold":true}));
                assert!(md.contains("**🌈****\\*****-5%**"));
            }
        }
    }
}

#[test]
fn only_settled_in_bounds_whole_numbers_link_and_empty_blocks_change_no_bytes() {
    for n in 0..=4 {
        for status in ["settled", "open", "future"] {
            for decision in [
                json!(true),
                json!(null),
                json!(-1),
                json!(0.25),
                json!(0.0),
                json!(1),
                json!(2.0),
                json!(4),
            ] {
                let mut input = json!({"minutes":{"title":"T", "when":"now", "start":"2026-01-01T11:11:11Z", "language":"ja",
                    "decisions":vec![json!({"text":"D","at":0});n], "debates":[{"question":"Q","status":status,
                        "positions":[{"stance":"A","at":0},false,{"stance":"B","at":20}],
                        "outcome":{"text":"Done","at":30,"decision":decision}}]}});
                let view = project(minutes_debates::project_json, &input);
                let debate = &view["debates"][0];
                assert_eq!(debate["status"].is_null(), status == "future");
                assert_eq!(debate["outcome"].is_object(), status == "settled");
                assert_eq!(
                    debate["outcome"]["decision"].is_number(),
                    status == "settled" && (0..n).any(|i| decision.as_f64() == Some(i as f64))
                );
                input["minutes"]["debates"][0]["positions"][0]["stance"] = json!("\t");
                let dropped = project(minutes_debates::project_json, &input);
                input["minutes"].as_object_mut().unwrap().remove("debates");
                assert_eq!(dropped, project(minutes_debates::project_json, &input));
                assert!(dropped["markdown"].is_string());
            }
        }
    }
}
