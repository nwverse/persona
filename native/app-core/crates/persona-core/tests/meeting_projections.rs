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

// The contracts compare JSON numbers by value (e.g. 2.0 vs 2), never with a tolerance
// or by coercing strings and booleans. Other fields, including Markdown, must be exact.
fn same_json(a: &Value, b: &Value) -> bool {
    match (a, b) {
        (Value::Number(x), Value::Number(y)) => x.as_f64() == y.as_f64(),
        (Value::Array(x), Value::Array(y)) => x.len() == y.len() && x.iter().zip(y).all(|(v, w)| same_json(v, w)),
        (Value::Object(x), Value::Object(y)) => {
            x.len() == y.len() && x.iter().all(|(k, v)| y.get(k).is_some_and(|w| same_json(v, w)))
        }
        _ => a == b,
    }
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
            assert!(same_json(&got, &row["expected"]), "{suite}/{}: {got}", row["name"]);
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
fn invalid_stored_rosters_are_not_edit_refusals() {
    let mut input = json!({"kind":"edit", "input":{"next":4, "stats":{}, "people":[], "ops":[{"op":"clear"}]}});
    for people in [
        json!([{"id":"s1"},{"id":"s1"}]),
        json!([{"id":"s4"}]),
        json!([{"id":"s1","merged_into":"s1"}]),
        json!([{"id":"s1","merged_into":"s2"}]),
        json!([{"id":"s1","merged_into":"s2"},{"id":"s2","merged_into":"s3"},{"id":"s3"}]),
        json!([{"id":"s1"},{"id":"s2","merged_into":"s1","me":true}]),
        json!([{"id":"s1"},{"id":"s2","merged_into":"s1","minor":true}]),
        json!([{"id":"s1"},{"id":"s2","merged_into":"s1","name":"A"}]),
    ] {
        input["input"]["people"] = people;
        assert!(speakers_names::project_json(&input.to_string()).is_err());
    }
    input["input"]["people"] = json!([]);
    input["input"]["next"] = json!(0);
    let empty = project(speakers_names::project_json, &input);
    input["input"]["next"] = json!(1);
    assert_eq!(project(speakers_names::project_json, &input), empty);
    for bad in [json!([-1, 0]), json!([0, -1]), json!([false, 0])] {
        input["input"]["stats"]["s1"] = bad;
        assert!(speakers_names::project_json(&input.to_string()).is_err());
    }
}

#[test]
fn whitespace_only_labels_keep_the_view_but_suppress_both_markdown_results() {
    let input = json!({"minutes":{"title":"Review","when":"Now","start":"2026-01-01T00:00:00Z","language":"en",
        "overview":{"groups":[{"title":"","topics":[{"title":"T","bullets":[{"text":"Plan","at":60}]}]}]}}});
    let absent = project(minutes_overview::project_json, &input);
    assert!(absent["markdown"].is_string());
    for path in ["/headline", "/groups/0/topics/0/bullets/0/who"] {
        for value in ["", " ", "\t", "\u{00a0}", "\u{3000}", "\u{feff}", " A "] {
            let mut request = input.clone();
            let card = &mut request["minutes"]["overview"];
            if path == "/headline" {
                card["headline"] = json!(value);
            } else {
                card["groups"][0]["topics"][0]["bullets"][0]["who"] = json!(value);
            }
            let result = project(minutes_overview::project_json, &request);
            assert_eq!(result["layout"], "overview");
            let markdown = &result["markdown"];
            assert_eq!(*markdown, project(minutes_debates::project_json, &request)["markdown"]);
            if value == " A " {
                assert_eq!(result["overview"].pointer(path), Some(&json!(value)));
                assert!(markdown.as_str().unwrap().contains(value));
            } else {
                assert_eq!(result["overview"], absent["overview"]);
                if value.is_empty() {
                    assert_eq!(*markdown, absent["markdown"]);
                } else {
                    assert_eq!(*markdown, Value::Null, "{path}: {value:?}");
                }
            }
        }
    }
}

#[test]
fn debate_labels_only_withhold_markdown_when_the_writer_would_render_different_text() {
    let input = json!({"minutes":{"title":"Review","when":"Now","start":"2026-01-01T00:00:00Z","language":"en",
        "debates":[{"question":"Q","topic":"T","status":"settled","at":1,
            "positions":[{"stance":"A","who":"X","at":1},{"stance":"B","at":2},{"stance":"C","at":3}],
            "outcome":{"text":"Done","at":4}}]}});
    for path in [
        "/question",
        "/positions/0/stance",
        "/positions/0/who",
        "/outcome/text",
        "/topic",
    ] {
        for value in [
            "",
            " ",
            "\t",
            "\u{3000}",
            "\u{feff}",
            "\u{85}",
            " A ",
            "\u{feff}A\u{85}",
        ] {
            let mut request = input.clone();
            *request["minutes"]["debates"][0].pointer_mut(path).unwrap() = json!(value);
            let result = project(minutes_debates::project_json, &request);
            let md = &result["markdown"];
            assert_eq!(*md, project(minutes_overview::project_json, &request)["markdown"]);
            let differs = matches!(value, "\u{feff}" | "\u{85}") && path != "/topic";
            assert_eq!(md.is_null(), differs, "{path}: {value:?}");
            let blank = matches!(value, "" | " " | "\t" | "\u{3000}" | "\u{feff}");
            let debate = &result["debates"][0];
            match path {
                "/question" => assert_eq!(debate.is_null(), blank),
                "/positions/0/stance" => assert_eq!(debate["positions"][0]["stance"] == "B", blank),
                "/outcome/text" => assert_eq!(debate["outcome"].is_null(), blank),
                _ => assert_eq!(debate.pointer(path).unwrap().is_null(), blank),
            }
        }
    }
    // Both readers drop the entire debate; a label in it cannot affect the export.
    let mut dropped = input;
    dropped["minutes"]["debates"][0]["positions"] = json!([{"stance":"A","who":"\u{feff}","at":1}]);
    let result = project(minutes_debates::project_json, &dropped);
    assert_eq!(result["debates"], json!([]));
    assert_eq!(result["markdown"], "# Review\n\n- When: Now");
}

#[test]
fn retained_positions_keep_client_attribution_without_inferring_names_or_merges() {
    let input = json!({"minutes":{"debates":[{"question":"Q","positions":[
        {"stance":"A","at":1,"speaker":"s1","speaker_unsure":false,"who":"Fallback","also":[
            null, [], false, 1, {"speaker":"s01","speaker_unsure":true}, {"at":-1}, {"at":true},
            {"speaker":"s3","at":0,"speaker_unsure":false,"said_by":"s2"},
            {"speaker":"s4","speaker_unsure":true,"at":"2"},
            {"at":2.5,"speaker":"bad","speaker_unsure":true}, {"speaker":"s3","speaker_unsure":1}
        ]},
        {"stance":"B","speaker":"s2","speaker_unsure":true,"also":"bad"},
        {"stance":"C","speaker":"s0","speaker_unsure":true,"also":[{"speaker":"s-2","at":-1}]}
    ]}]}});
    let result = project(minutes_debates::project_json, &input);
    let positions = &result["debates"][0]["positions"];
    assert_eq!(
        positions,
        &json!([
            {"stance":"A","at":1,"who":"Fallback","speaker":"s1","also":[
                {"speaker":"s3","at":0}, {"speaker":"s4","speaker_unsure":true}, {"at":2.5}, {"speaker":"s3"}
            ]},
            {"stance":"B","at":null,"who":null,"speaker":"s2","speaker_unsure":true},
            {"stance":"C","at":null,"who":null}
        ])
    );
    let labels = project(
        speakers_names::project_json,
        &json!({"kind":"display","input":{
            "people":[{"id":"s1","name":"Lead"},{"id":"s3","merged_into":"s5"},{"id":"s5","name":"Peer"}],
            "position":positions[0]
        }}),
    );
    assert_eq!(
        labels["displays"],
        json!([{"kind":"name","value":"Lead"},{"kind":"name","value":"Peer"}])
    );
}

#[test]
fn only_sure_speakers_in_kept_positions_need_a_roster_for_markdown() {
    let mut input = json!({"minutes":{"title":"Review","when":"Now","start":"2026-01-01T00:00:00Z",
        "debates":[{"question":"Q","positions":[{"stance":"A","at":1},{"stance":"B","at":2,"who":"Fallback"}]}]}});
    for card in [false, true] {
        if card {
            input["minutes"]["overview"] =
                json!({"groups":[{"title":"","topics":[{"title":"T","bullets":[{"text":"Plan","at":3}]}]}]});
        }
        for language in ["en", "zh-Hans", "ja"] {
            input["minutes"]["language"] = json!(language);
            let baseline = project(minutes_debates::project_json, &input);
            assert!(baseline["markdown"].as_str().unwrap().contains("Fallback"));
            for (extra, needs_roster) in [
                (json!({"speaker":"s3"}), true),
                (json!({"speaker":"s123456789"}), true),
                (json!({"speaker":"s1234567890"}), false),
                (json!({"also":[{"speaker":"s4"}]}), false),
                (json!({"also":[{"at":1},{"at":2},{"at":3,"speaker":"s4"}]}), false),
                (
                    json!({"also":[{"speaker":"s4"},{"at":0},{"at":2,"speaker":"s3"}]}),
                    true,
                ),
                (json!({"speaker":"s3","speaker_unsure":"true"}), true),
                (json!({"also":[{"at":5,"speaker":"s4"}]}), true),
                (
                    json!({"speaker":"s3","speaker_unsure":true,"also":[{"at":0,"speaker":"s4"}]}),
                    true,
                ),
                (
                    json!({"speaker":"s3","speaker_unsure":true,"also":[{"speaker":"s4","speaker_unsure":true}]}),
                    false,
                ),
                (
                    json!({"speaker":"s01","also":[{"at":0},{"at":3,"speaker":"S2"}]}),
                    false,
                ),
            ] {
                let mut request = input.clone();
                let positions = request["minutes"]["debates"][0]["positions"].as_array_mut().unwrap();
                positions[1]
                    .as_object_mut()
                    .unwrap()
                    .extend(extra.as_object().unwrap().clone());
                positions.push(json!({"stance":" ","speaker":"s9"}));
                request["minutes"]["debates"]
                    .as_array_mut()
                    .unwrap()
                    .push(json!({"question":"Dropped","positions":[{"stance":"A","speaker":"s9"}]}));
                let view = project(minutes_debates::project_json, &request);
                let overview = project(minutes_overview::project_json, &request);
                assert_eq!(view["debates"].as_array().unwrap().len(), 1);
                assert_eq!(view["debates"][0]["positions"].as_array().unwrap().len(), 2);
                assert_eq!(overview["layout"], if card { "overview" } else { "legacy" });
                assert_eq!(view["markdown"], overview["markdown"]);
                if needs_roster {
                    assert_eq!(view["markdown"], Value::Null, "{extra}");
                } else {
                    assert_eq!(view["markdown"], baseline["markdown"], "{extra}");
                }
            }
        }
    }
}

#[test]
fn attributed_fallback_escapes_stars_once_even_in_legacy_minutes() {
    let mut input = json!({"minutes":{"title":"Review","when":"Now","start":"2026-01-01T00:00:00Z","language":"en",
        "debates":[{"question":"Q","positions":[{"stance":"A","at":1,"who":"Team*"},{"stance":"B","at":2}]}]}});
    for (extra, expected) in [
        (json!({}), " (Team*)"),
        (json!({"speaker":"s1234567890","speaker_unsure":true}), " (Team*)"),
        (json!({"also":[{"speaker":"s2","speaker_unsure":true}]}), " (Team*)"),
        (json!({"speaker":"s2","speaker_unsure":true}), r" (Team\*)"),
        (json!({"also":[{"at":0}]}), r" (Team\*)"),
        (
            json!({"also":[{"at":1,"speaker":"s2","speaker_unsure":true}]}),
            r" (Team\*)",
        ),
    ] {
        let mut request = input.clone();
        request["minutes"]["debates"][0]["positions"][0]
            .as_object_mut()
            .unwrap()
            .extend(extra.as_object().unwrap().clone());
        let result = project(minutes_debates::project_json, &request);
        assert!(result["markdown"].as_str().unwrap().contains(expected));
        assert_eq!(result["debates"][0]["positions"][0]["who"], "Team*");
    }
    input["minutes"]["overview"] =
        json!({"groups":[{"title":"","topics":[{"title":"T","bullets":[{"text":"Plan","at":3}]}]}]});
    input["minutes"]["debates"][0]["positions"][0]["also"] = json!([{"at":0}]);
    let card = project(minutes_overview::project_json, &input);
    assert!(card["markdown"].as_str().unwrap().contains(r" (Team\*)"));
}

#[test]
fn writer_uses_the_whole_document_mode_but_preserves_legacy_point_labels() {
    let request = json!({"minutes":{"title":"Review*","when":"Now","start":"2026-01-01T00:00:00Z","language":"en",
    "points":[{"text":"Point*","who":"Team*","at":0}],
    "debates":[{"question":"Q*","status":"open","positions":[
        {"stance":"A*","at":1,"who":"First*","also":[{"speaker":"s8"}]},
        {"stance":"B*","at":2,"who":"Second*","also":[{"at":0},{"at":1},{"at":2,"speaker":"s9"}]}
    ]}]}});
    let view = project(minutes_debates::project_json, &request);
    let positions = &view["debates"][0]["positions"];
    assert_eq!(positions[0]["also"], json!([{"speaker":"s8"}]));
    assert_eq!(positions[1]["also"][2]["speaker"], "s9");
    assert_eq!(
        view["markdown"],
        project(minutes_overview::project_json, &request)["markdown"]
    );
    assert_eq!(
        view["markdown"],
        concat!(
            "# Review\\*\n\n- When: Now\n\n## Key points\n\n- [00:00:00] Point\\* (Team*)\n",
            "\n## Disagreements\n\n### Q\\*（still disagreed）\n- [00:00:01] A\\* (First\\*)\n- [00:00:02] B\\* (Second\\*)"
        )
    );
}

#[test]
fn lossy_cards_keep_the_client_view_but_never_fabricate_markdown() {
    let input = json!({"minutes":{"title":"Sync","when":"now","start":"2026-01-01T00:00:00Z","language":"en",
        "overview":{"headline":"Ready","conclusions":[{"text":"C","at":0}],"groups":[{"title":"","topics":[
            {"title":"T","icon":"progress","bullets":[{"text":"A","at":30,"strong":["A"],"decision":true,"who":"B"}]}]}]}}});
    assert!(project(minutes_overview::project_json, &input)["markdown"].is_string());
    for (path, wrong) in [
        ("/headline", json!(7)),
        ("/conclusions", json!("bad")),
        ("/groups/0/title", json!(5)),
        ("/groups/0/topics/0/icon", json!({"design":null})),
        ("/groups/0/topics/0/bullets/0/strong", json!("A")),
        ("/groups/0/topics/0/bullets/0/strong", json!([1, "A"])),
        ("/groups/0/topics/0/bullets/0/who", json!(5)),
        ("/groups/0/topics/0/bullets/0/decision", json!("true")),
        ("/groups/0/topics/0/bullets/0/at", json!(-1)),
    ] {
        let mut request = input.clone();
        *request["minutes"]["overview"].pointer_mut(path).unwrap() = wrong;
        let result = project(minutes_overview::project_json, &request);
        assert_eq!(result["layout"], "overview");
        assert_eq!(
            result["overview"]["groups"][0]["topics"][0]["bullets"][0]["segments"][0]["text"],
            "A"
        );
        assert_eq!(result["markdown"], Value::Null, "{path}");
        assert_eq!(
            project(minutes_debates::project_json, &request)["markdown"],
            Value::Null
        );
    }
    let mut blank_heading = input.clone();
    let mut group = input["minutes"]["overview"]["groups"][0].clone();
    group["title"] = json!("  ");
    blank_heading["minutes"]["overview"]["groups"][0]["title"] = json!("First");
    blank_heading["minutes"]["overview"]["groups"]
        .as_array_mut()
        .unwrap()
        .push(group);
    let result = project(minutes_overview::project_json, &blank_heading);
    assert_eq!(result["overview"]["groups"][1]["title"], "");
    assert_eq!(result["markdown"], Value::Null);
    for at in [Value::Null, json!("0"), json!(-1), json!(true)] {
        let mut request = input.clone();
        request["minutes"]["debates"] = json!([{"question":"Q", "at":0, "positions":[
            {"stance":"A","at":at}, {"stance":"B","at":2}]}]);
        let result = project(minutes_debates::project_json, &request);
        assert_eq!(result["debates"][0]["positions"][0]["at"], Value::Null);
        assert_eq!(result["markdown"], Value::Null);
    }
    assert!(same_json(&json!({"a":[2.0,312]}), &json!({"a":[2,312.0]})));
    for wrong in [json!(true), json!("2"), json!(2.0000000001)] {
        assert!(!same_json(&json!(2), &wrong));
    }
}

#[test]
fn material_ids_are_optional_positive_whole_numbers_on_both_line_types() {
    for (value, expected) in [
        (json!(1), Some(1)),
        (json!(2.0), Some(2)),
        (json!(9_000_001), Some(9_000_001)),
        (json!(true), None),
        (json!(false), None),
        (json!("2"), None),
        (json!(-1), None),
        (json!(0), None),
        (json!(2.5), None),
        (json!([]), None),
        (json!({}), None),
        (Value::Null, None),
    ] {
        let line = json!({"text":"A","at":1,"photo":3,"artifact":value});
        let request = json!({"minutes":{"overview":{"conclusions":[line],"groups":[{"topics":[
            {"title":"T","bullets":[line]}]}]}}});
        let card = project(minutes_overview::project_json, &request);
        let overview = &card["overview"];
        for cite in [
            &overview["conclusions"][0],
            &overview["groups"][0]["topics"][0]["bullets"][0],
        ] {
            assert_eq!(cite["photo"], 3);
            assert_eq!(cite.get("artifact").cloned(), expected.map(Value::from), "{value}");
        }
    }
}

#[test]
fn material_citations_and_references_keep_writer_order_and_exact_escaping() {
    let mut input = json!({"minutes":{"title":"Demo","when":"Now","language":"en","start":"2026-01-01T00:00:00Z",
        "points":[{"text":"Look *","at":0,"photo":3,"artifact":2}],
        "decisions":[{"text":"Use it","at":1,"artifact":7}],
        "actions":[{"what":"Check","at":2,"artifact":2}],"open":[{"text":"Which?","at":3,"artifact":8}],
        "references":[{"n":2,"title":"Old"},{"n":7,"url":"https://example.com/q[x]*"},
            {"n":2,"title":"Spec [x]*","url":"https://example.com/d[a]*","sharer":"A*","unreadable_reason":"X*"},
            {"n":2},{"n":8,"title":"Note [B]*"}],"partial":true,"materials_truncated":true}});
    let legacy = concat!(
        "# Demo\n\n- When: Now\n\n## Key points\n\n- [00:00:00] Look * (photo 3) (material 2: Spec [x]*)\n",
        "\n## Decisions\n\n- [00:00:01] Use it (material 7)\n",
        "\n## Action items\n\n- [00:00:02] Check (material 2: Spec [x]*)\n",
        "\n## Open questions\n\n- [00:00:03] Which? (material 8: Note [B]*)\n",
        "\n## Referenced material\n\n- [M2] Old\n- [M7] [https://example.com/q\\[x\\]*](https://example.com/q[x]*)\n",
        "- [M2] [Spec \\[x\\]*](https://example.com/d[a]*) (A*) — content unavailable: X*\n",
        "- [M2]  (material 2)\n- [M8] Note [B]*\n",
        "\n> The transcript was too long: its end is not in these minutes.\n",
        "\n> Shared materials were trimmed to fit these minutes; open the referenced materials for full text."
    );
    let summary = concat!(
        "# Demo\n\n- When: Now\n\n## Core conclusions\n\n- [00:00:00] One (material 2: Spec [x]\\*)\n",
        "\n## T\n\n- [00:00:01] Decided: **Yes** (B) (photo 3) (material 42)\n",
        "\n## Action items\n\n- [00:00:02] Check (material 2: Spec [x]\\*)\n",
        "\n## Open questions\n\n- [00:00:03] Which? (material 8: Note [B]\\*)\n",
        "\n## Referenced material\n\n- [M2] Old\n- [M7] [https://example.com/q\\[x\\]\\*](https://example.com/q[x]*)\n",
        "- [M2] [Spec \\[x\\]\\*](https://example.com/d[a]*) (A\\*) — content unavailable: X\\*\n",
        "- [M2]  (material 2)\n- [M8] Note [B]\\*\n",
        "\n> The transcript was too long: its end is not in these minutes.\n",
        "\n> Shared materials were trimmed to fit these minutes; open the referenced materials for full text.\n",
        "\n*AI-generated from the recording. Check anything important.*"
    );
    for read in [minutes_overview::project_json as Reader, minutes_debates::project_json] {
        assert_eq!(project(read, &input)["markdown"], legacy);
    }
    input["minutes"]["overview"] = json!({"conclusions":[{"text":"One","at":0,"artifact":2.0}],
        "groups":[{"title":"","topics":[{"title":"T","bullets":[
            {"text":"Yes","strong":["Yes"],"at":1,"decision":true,"who":"B","photo":3,"artifact":42}]}]}]});
    for read in [minutes_overview::project_json as Reader, minutes_debates::project_json] {
        assert_eq!(project(read, &input)["markdown"], summary);
    }
}

#[test]
fn material_warning_is_independent_of_the_reference_section_and_transcript_cut() {
    // i18n-ignore: exact retained writer vocabulary in the three document languages.
    for (lang, heading, citation, warning) in [
        (
            "en",
            "Referenced material",
            " (material 1: A)",
            "Shared materials were trimmed to fit these minutes; open the referenced materials for full text.",
        ),
        (
            "zh-Hans",
            "引用材料",
            "（材料 1：A）",
            "分享材料内容较长，纪要仅纳入了前段正文；完整内容请查看引用材料。",
        ),
        (
            "ja",
            "参照資料",
            "（資料 1：A）",
            "共有資料が長いため一部のみを議事録に反映しました。全文は参照資料を確認してください。",
        ),
    ] {
        for partial in [true, false] {
            for with_refs in [true, false] {
                let mut request = json!({"minutes":{"title":"Demo","when":"Now","language":lang,"start":"2026-01-01T00:00:00Z",
                    "points":[{"text":"Point","at":0,"artifact":1}], "partial":partial}});
                if with_refs {
                    request["minutes"]["references"] = json!([{"n":1,"title":"A"}]);
                }
                let before = project(minutes_overview::project_json, &request);
                let md = before["markdown"].as_str().unwrap();
                assert_eq!(md.contains(&format!("## {heading}\n\n- [M1] A")), with_refs);
                assert_eq!(md.contains(&format!("Point{citation}")), with_refs);
                request["minutes"]["materials_truncated"] = json!(true);
                assert_eq!(
                    project(minutes_debates::project_json, &request)["markdown"],
                    format!("{md}\n\n> {warning}")
                );
            }
        }
    }
}

#[test]
fn malformed_material_lists_and_excessive_title_expansion_do_not_return_partial_markdown() {
    let mut input = json!({"minutes":{"title":"Demo","when":"Now","language":"en","start":"2026-01-01T00:00:00Z"}});
    for bad in [
        json!({}),
        json!([false]),
        json!([{"n":true}]),
        json!([{"n":1,"title":7}]),
    ] {
        input["minutes"]["references"] = bad;
        assert_eq!(project(minutes_overview::project_json, &input)["markdown"], Value::Null);
    }
    input["minutes"]["references"] = json!([{"n":2,"title":"A".repeat(128 * 1024)}]);
    input["minutes"]["points"] = json!(vec![json!({"text":"p", "artifact":2, "at":1}); 130]);
    assert!(input.to_string().len() < REPLAY_LIMIT);
    assert_eq!(project(minutes_debates::project_json, &input)["markdown"], Value::Null);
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
            if strong.as_array().unwrap().iter().any(|entry| !entry.is_string()) {
                assert_eq!(view["markdown"], Value::Null);
                assert_eq!(parts.iter().filter(|s| s["bold"] == true).count(), 2);
                continue;
            }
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
