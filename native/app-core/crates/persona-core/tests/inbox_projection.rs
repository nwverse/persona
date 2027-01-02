//! Pin the six operations independently of the implementation. The two `old_hub_without_status`
//! cases have different inputs and assertions, so identity is (file, name), not just name.

use std::collections::BTreeSet;
use std::fs;
use std::path::Path;

use persona_core::inbox::{Input, project, project_json};
use serde_json::{Value, json};

const SECTIONS: [&str; 5] = ["action", "working", "fyi", "noise", "done"];
const CHOICES: [&str; 6] = ["action", "working", "fyi", "noise", "done", "all"];

fn read(file: &str) -> Value {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../../spec/fixtures/inbox");
    serde_json::from_slice(&fs::read(dir.join(file)).unwrap()).unwrap()
}

fn run(request: &Value) -> Value {
    let input: Input = serde_json::from_value(request.clone()).unwrap();
    serde_json::to_value(project(&input).unwrap()).unwrap()
}

#[test]
fn exact_manifest_and_complete_results() {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/inbox_manifest.json")).unwrap();
    let files = manifest["files"].as_object().unwrap();
    assert_eq!(files.len(), 10);
    let mut checked = BTreeSet::new();
    for (file, op, count) in [
        ("item_state.json", "inbox_item_state", 2),
        ("hub_order.json", "hub_inbox_order", 3),
        ("sections.json", "inbox_list", 6),
        ("filters.json", "inbox_list", 9),
        ("agents.json", "inbox_list", 6),
        ("ties.json", "inbox_list", 2),
        ("status.json", "inbox_list", 3),
        ("bar.json", "inbox_bar", 23),
        ("bar_landing.json", "inbox_bar_landing", 7),
        ("bar_search.json", "inbox_bar_search", 4),
    ] {
        let doc = read(file);
        assert_eq!(doc["schema_version"], 1, "{file}");
        assert_eq!(doc["operation"], op, "{file}");
        assert_eq!(files[file]["operation"], op, "{file}");
        let cases = doc["cases"].as_array().unwrap();
        assert_eq!(cases.len(), count, "{file}");
        assert_eq!(
            files[file]["cases"],
            Value::Array(cases.iter().map(|c| c["name"].clone()).collect()),
            "{file}"
        );
        for c in cases {
            let name = c["name"].as_str().unwrap();
            assert!(!name.is_empty() && checked.insert((file, name.to_owned())));
            let mut request = json!({"operation":op,"input":c["input"]});
            if op == "inbox_list" {
                request["section_titles"] = manifest["section_titles"].clone();
            }
            let raw = project_json(&request.to_string()).unwrap_or_else(|e| panic!("{file}/{name}: {e}"));
            let actual: Value = serde_json::from_str(&raw).unwrap();
            assert_eq!(actual, c["expected"], "{file}/{name}");
            assert_eq!(run(&request), actual, "{file}/{name}: typed API");
            let mut wrong = c["expected"].clone();
            let field = c["expected"].as_object().unwrap().keys().next().unwrap();
            wrong.as_object_mut().unwrap().remove(field);
            assert_ne!(actual, wrong, "{file}/{name}: missing field");
        }
        println!("inbox/{file}: {count}/{count} complete results");
    }
    assert_eq!(checked.len(), 65);
}

fn item(id: &str) -> Value {
    json!({"id":id, "kind":"dm", "account":"a", "title":"Match", "preview":""})
}

fn card(id: &str) -> Value {
    json!({"id":id, "machine_id":"m", "session_id":"s/one", "kind":"question", "title":"Approve?"})
}

fn list(items: Value) -> Value {
    json!({
        "operation":"inbox_list",
        "section_titles":{"action":"A", "working":"W", "fyi":"F", "noise":"N", "done":"D"},
        "input":{
            "items":items, "interactions":[], "sessions":[], "mutes":{"spaces":[],"sessions":[],"allowed":[]},
            "settings":{"source":"", "kind":"", "query":"", "expanded":[]}
        }
    })
}

fn bar(items: &Value, chosen: &str, source: &str, kind: &str, query: &str, days: u32) -> Value {
    json!({"operation":"inbox_bar", "input":{
        "items":items, "interactions":[], "sessions":[], "mutes":{"spaces":[],"sessions":[],"allowed":[]},
        "settings":{"source":source, "kind":kind, "query":query, "chosen":chosen}, "done_days_total":days
    }})
}

fn search(chosen: &str, saved: Option<&str>, query: &str, steps: Value) -> Value {
    json!({"operation":"inbox_bar_search", "input":{
        "start":{"chosen":chosen, "saved":saved, "query":query}, "steps":steps
    }})
}

fn reject(request: &Value) {
    let error = project_json(&request.to_string()).unwrap_err();
    assert!(matches!(error, "inbox: invalid input" | "inbox: invalid snapshot"));
}

#[test]
fn invalid_snapshots_never_become_an_empty_inbox() {
    for text in [
        "",
        "not JSON",
        "[]",
        "{}",
        "null",
        r#"["hub_inbox_order",{"items":[]}]"#,
        r#"{"operation":"hub_inbox_order","input":{"items":[],"items":[]}}"#,
    ] {
        assert!(project_json(text).is_err(), "{text}");
    }
    let mut request = list(json!([item("one")]));
    request["input"]["sessions"] = json!([{"machine_id":"m", "session_id":"s/one"}]);
    request["input"]["interactions"] = json!([card("one")]);
    request["input"]["settings"]["source"] = json!("hides-everything");
    assert_eq!(run(&request)["groups"], json!([]));
    for path in ["", "/input", "/input/settings", "/input/mutes", "/section_titles"] {
        let obj = request.pointer(path).unwrap().as_object().unwrap();
        for field in obj.keys() {
            let mut bad = request.clone();
            bad.pointer_mut(path).unwrap().as_object_mut().unwrap().remove(field);
            reject(&bad);
        }
        let mut bad = request.clone();
        bad.pointer_mut(path).unwrap()["expected"] = json!({});
        reject(&bad);
    }
    for (path, bad) in [
        ("/operation", json!("inbox_now")),
        ("/operation", json!("inbox_bar")),
        ("/section_titles/done", json!("")),
        ("/input/items", json!({})),
        (
            "/input/items/0",
            json!(["id", "a", "dm", "", null, "", null, null, null, null, null]),
        ),
        ("/input/items/0/id", json!(" ")),
        ("/input/items/0/account", json!(5)),
        ("/input/settings/expanded", json!(["all"])),
        ("/input/settings/kind", json!("other")),
        ("/input/settings/kind", json!({"dm":null})),
        ("/input/settings/query", json!(false)),
        ("/input/sessions/0/machine_id", json!("m/two")),
        ("/input/interactions/0/id", json!("")),
        ("/input/interactions/0/session_id", json!("")),
        ("/input/interactions/0/title", json!(1)),
        ("/input/mutes", json!([[], [], []])),
        ("/input/mutes/spaces", json!(["/name"])),
        ("/input/mutes/allowed", json!(["m/"])),
        ("/input/mutes/sessions", json!(["missing-separator"])),
    ] {
        let mut broken = request.clone();
        *broken.pointer_mut(path).unwrap() = bad;
        reject(&broken);
    }
    for field in ["items", "interactions", "sessions"] {
        let mut bad = request.clone();
        let rows = bad["input"][field].as_array_mut().unwrap();
        rows.push(rows[0].clone());
        reject(&bad);
    }
    for (field, key) in [
        ("items", "updated_at"),
        ("items", "done_at"),
        ("interactions", "created_at"),
    ] {
        for invalid in [
            json!(1),
            json!(""),
            json!("2026-02-29T00:00:00Z"),
            json!("2026-01-01T00:00:00+24:00"),
        ] {
            let mut bad = request.clone();
            bad["input"][field][0][key] = invalid;
            reject(&bad);
        }
    }
    for bad in [json!(-1), json!(0.5), json!("5")] {
        let mut request = bar(&json!([]), "all", "", "", "", 0);
        request["input"]["done_days_total"] = bad;
        reject(&request);
    }
    reject(&bar(&json!([]), "unknown", "", "", "", 0));
    for (field, value) in [
        ("expanded", json!([])),
        ("folder", json!("new")),
        ("expected", json!({})),
    ] {
        let mut bad = bar(&json!([]), "action", "", "", "", 0);
        bad["input"]["settings"][field] = value;
        reject(&bad);
    }
    reject(&json!({"operation":"inbox_bar_landing", "input":{"item":item("")}}));
    reject(&json!({"operation":"inbox_item_state", "input":{"items":[],"sessions":[{}]}}));
    reject(&json!({"operation":"hub_inbox_order", "input":{"items":[item("a"),item("a")]}}));
    for step in [
        json!({}),
        json!({"query":"q", "pick":"done"}),
        json!({"pick":"bad"}),
        json!({"enter":null}),
        json!({"query":1}),
        json!({"type":"enter"}),
        json!(["pick", "done"]),
    ] {
        reject(&search("all", None, "", json!([{"query":"q"}, step])));
    }
    reject(&search("all", Some("bad"), "", json!([])));
    reject(&search("bad", None, "", json!([])));
    for field in ["chosen", "saved", "query"] {
        let mut bad = search("action", None, "", json!([]));
        bad["input"]["start"].as_object_mut().unwrap().remove(field);
        reject(&bad);
    }
}

#[test]
fn tie_slots_are_not_a_global_sort_and_subseconds_are_not_strings() {
    let at = "2026-01-01T00:00:00.000000001Z";
    let same = "2025-12-31T17:00:00.000000001-07:00";
    let next = "2026-01-01T05:30:00.000000002+05:30";
    let timed = |id: &str, time: &str| {
        let mut row = item(id);
        row["updated_at"] = json!(time);
        row
    };
    let items = json!([timed("z", at), item("v"), timed("m", next), timed("a", same), item("b")]);
    let hub = run(&json!({"operation":"hub_inbox_order", "input":{"items":items}}));
    assert_eq!(hub, json!({"ids":["m","a","z","b","v"]}));
    let mut request = list(items);
    let data = &mut request["input"];
    for (id, time) in [("z", at), ("m", next), ("a", same)] {
        let mut done = item(&format!("done-{id}"));
        done["done_at"] = json!(time);
        data["items"].as_array_mut().unwrap().push(done);
        let mut interaction = card(id);
        interaction["created_at"] = json!(time);
        data["interactions"].as_array_mut().unwrap().push(interaction);
    }
    let groups = &run(&request)["groups"];
    let ids = |group: &Value| -> Vec<_> {
        group["rows"]
            .as_array()
            .unwrap()
            .iter()
            .map(|r| r["id"].as_str().unwrap().to_owned())
            .collect()
    };
    assert_eq!(ids(&groups[0]), ["a", "z", "m", "a", "v", "m", "z", "b"]);
    assert_eq!(groups[0]["rows"][0]["type"], "interaction");
    assert_eq!(groups[0]["rows"][3]["type"], "item");
    assert_eq!(ids(&groups[1]), ["done-m", "done-a", "done-z"]);
    let ties = read("ties.json");
    assert_ne!(ties["cases"][0]["expected"], ties["cases"][0]["ios_expected"]);
    assert_eq!(ties["cases"][0]["expected"], ties["cases"][1]["expected"]);
}

#[test]
fn searches_only_the_four_item_fields_and_three_card_fields() {
    let mut request = list(json!([]));
    let data = &mut request["input"];
    data["settings"]["query"] = json!("mÜn");
    for field in [
        "title", "sender", "preview", "summary", "where", "context", "reason", "source", "account",
    ] {
        let mut row = item(field);
        row[field] = json!("München");
        data["items"].as_array_mut().unwrap().push(row);
    }
    for field in ["title", "summary", "session_title", "kind"] {
        let mut row = card(field);
        row[field] = json!("MÜNCHEN");
        data["interactions"].as_array_mut().unwrap().push(row);
    }
    let actual = run(&request);
    assert_eq!(actual["action_count"], 9);
    assert_eq!(
        actual["groups"][0]["rows"],
        json!([
            {"type":"interaction","id":"session_title"}, {"type":"interaction","id":"summary"}, {"type":"interaction","id":"title"},
            {"type":"item","id":"title"}, {"type":"item","id":"sender"}, {"type":"item","id":"preview"}, {"type":"item","id":"summary"}
        ])
    );
}

#[test]
fn case_insensitive_substrings_do_not_depend_on_word_boundaries_or_expand_letters() {
    for (text, query, matches) in [
        ("ΟΣ", "οσ", true),
        ("ΟΣΑ", "ος", true),
        ("İd", "id", true),
        ("ID", "ıd", true),
        ("Straße", "STRASSE", false),
        ("ﬃ", "fi", false),
    ] {
        let mut request = list(json!([item("i")]));
        request["input"]["items"][0]["title"] = json!(text);
        request["input"]["interactions"] = json!([card("c")]);
        request["input"]["interactions"][0]["summary"] = json!(text);
        request["input"]["settings"]["query"] = json!(query);
        let actual = run(&request);
        if matches {
            assert_eq!(actual["groups"][0]["count"], 2, "{text}: {query}");
        } else {
            assert_eq!(actual["groups"], json!([]), "{text}: {query}");
        }
    }
}

#[test]
fn section_priority_across_112_states() {
    let mut checked = 0;
    for (tier, triage) in [
        (None, "action"),
        (Some(""), "action"),
        (Some("future"), "action"),
        (Some("working"), "action"),
        (Some("action"), "action"),
        (Some("fyi"), "fyi"),
        (Some("noise"), "noise"),
    ] {
        for status in [
            None,
            Some(""),
            Some("future"),
            Some("done"),
            Some("action"),
            Some("working"),
            Some("fyi"),
            Some("noise"),
        ] {
            for done in [false, true] {
                let mut row = item("id");
                row["tier"] = json!(tier);
                row["status"] = json!(status);
                row["done_at"] = json!(done.then_some("2025-12-31T10:00:00-02:00"));
                let section = if done {
                    "done"
                } else {
                    status.filter(|s| SECTIONS[..4].contains(s)).unwrap_or(triage)
                };
                let state = run(&json!({"operation":"inbox_item_state", "input":{"items":[row],"sessions":[]}}));
                assert_eq!(
                    state["items"][0],
                    json!({"id":"id", "triage":triage, "is_done":done, "is_triaged":!tier.unwrap_or_default().is_empty()})
                );
                let landing = run(&json!({"operation":"inbox_bar_landing", "input":{"item":row}}));
                assert_eq!(landing, json!({"choice":section}));
                let mut request = list(json!([row]));
                let actual = run(&request);
                let group = &actual["groups"][0];
                assert_eq!(group["id"], section);
                assert_eq!(group["title"], request["section_titles"][section]);
                assert_eq!(group["folded"], section != "working");
                assert_eq!(
                    group["visible_rows"].as_array().unwrap().len(),
                    usize::from(section == "working")
                );
                assert_eq!(actual["action_count"], usize::from(section == "action"));
                request["input"]["settings"]["source"] = json!("other");
                let hidden = run(&request);
                assert_eq!(hidden["action_count"], actual["action_count"]);
                assert_eq!(hidden["groups"], json!([]));
                checked += 1;
            }
        }
    }
    assert_eq!(checked, 112);
}

#[test]
fn mute_precedence_across_32_states() {
    let mut checked = 0;
    for (sessions, same_space) in [
        (
            json!([{"machine_id":"m","session_id":"s/one","space_name":"team","space_id":"other"}]),
            true,
        ),
        (
            json!([{"machine_id":"other","session_id":"s/one","space_name":"team"}]),
            false,
        ),
        (
            json!([{"machine_id":"m","session_id":"s/one","space_id":"team"}]),
            false,
        ),
        (json!([]), false),
    ] {
        for mask in 0..8 {
            let mut request = list(json!([]));
            let input = &mut request["input"];
            input["sessions"] = sessions.clone();
            input["interactions"] = json!([card("one")]);
            for (bit, field, key) in [
                (4, "sessions", "m/s/one"),
                (2, "allowed", "m/s/one"),
                (1, "spaces", "m/team"),
            ] {
                if mask & bit != 0 {
                    input["mutes"][field] = json!([key]);
                }
            }
            // Session alone, session + allowed, and all three must all suppress the card.
            let visible = match mask {
                4..=7 => false,
                1 => !same_space,
                _ => true,
            };
            let result = run(&request);
            assert_eq!(
                result["groups"].as_array().unwrap().len(),
                usize::from(visible),
                "{mask}: {sessions}"
            );
            assert_eq!(result["action_count"], 0);
            let mut counts = bar(&json!([]), "action", "", "agent", "", 0);
            for key in ["sessions", "interactions", "mutes"] {
                counts["input"][key] = request["input"][key].clone();
            }
            assert_eq!(run(&counts)["bar"][0]["count"], usize::from(visible));
            checked += 1;
        }
    }
    assert_eq!(checked, 32);
}

#[test]
fn bar_choices_and_empty_priority_across_3072_states() {
    let mut checked = 0;
    for mask in 0..32 {
        let mut items = Vec::new();
        let mut loaded = BTreeSet::new();
        for (bit, &section) in SECTIONS.iter().enumerate() {
            if mask & (1 << bit) == 0 {
                continue;
            }
            loaded.insert(section);
            let mut row = item(section);
            if section == "done" {
                row["done_at"] = json!("2026-01-02T01:00:00Z");
            } else {
                row["status"] = json!(section);
            }
            items.push(row);
        }
        let items = Value::Array(items);
        for chosen in CHOICES {
            for source in ["", "a"] {
                for kind in ["", "dm"] {
                    for query in ["", "MATCH"] {
                        for days in [0, 9] {
                            let request = bar(&items, chosen, source, kind, query, days);
                            let actual = run(&request);
                            let filtered = !source.is_empty() || !kind.is_empty();
                            let has_days = days > 0 && !filtered && query.is_empty();
                            let mut visible = loaded.clone();
                            if has_days {
                                visible.insert("done");
                            }
                            let tones = [
                                Some("needs"),
                                Some("neutral"),
                                Some("neutral"),
                                Some("neutral"),
                                None,
                                None,
                            ];
                            let expected_bar: Vec<_> = CHOICES.into_iter().zip(tones).filter(|(id,_)| {
                                *id == chosen || matches!(*id, "action" | "all") || visible.contains(id)
                            }).map(|(id,tone)| {
                                json!({"id":id,"tone":tone,"count":tone.map(|_| usize::from(loaded.contains(id)))})
                            }).collect();
                            let shown: Vec<_> = SECTIONS
                                .into_iter()
                                .filter(|id| {
                                    if chosen == "all" {
                                        loaded.contains(id)
                                    } else {
                                        *id == chosen && visible.contains(id)
                                    }
                                })
                                .collect();
                            let nothing = match (filtered, query.is_empty()) {
                                (true, _) => "filtered",
                                (false, false) => "no_match",
                                _ => "caught_up",
                            };
                            let empty = match (chosen, mask & 15 != 0, shown.is_empty()) {
                                ("done", _, true) if nothing == "caught_up" => Some("section"),
                                ("done", _, true) | ("all", false, _) => Some(nothing),
                                ("done", _, false) | ("all", true, _) | (_, _, false) => None,
                                (_, true, true) => Some("section"),
                                (_, false, true) => Some(nothing),
                            };
                            assert_eq!(
                                actual,
                                json!({"bar":expected_bar, "shown_sections":shown, "empty":empty}),
                                "{request}"
                            );
                            checked += 1;
                        }
                    }
                }
            }
        }
    }
    assert_eq!(checked, 3072);
}

#[test]
fn search_preserves_the_pre_search_pick_across_8400_two_step_traces() {
    let mut events = vec![
        json!({"query":""}),
        json!({"query":"next"}),
        json!({"enter":""}),
        json!({"enter":"kept"}),
    ];
    events.extend(CHOICES.map(|id| json!({"pick":id})));
    let mut checked = 0;
    for chosen in CHOICES {
        for saved in std::iter::once(None).chain(CHOICES.map(Some)) {
            for query in ["", "original"] {
                for first in &events {
                    for second in &events {
                        let request = search(chosen, saved, query, json!([first, second]));
                        let (mut pick, mut hold, mut active) = (chosen, saved, !query.is_empty());
                        let mut expected = Vec::new();
                        for step in [first, second] {
                            (pick, hold, active) =
                                match (step.get("enter"), step.get("pick"), active, step["query"] == "") {
                                    (Some(q), _, _, _) if q == "" => ("action", None, false),
                                    (Some(_), _, _, _) => ("all", Some("action"), true),
                                    (_, Some(id), _, _) => (id.as_str().unwrap(), hold, active),
                                    (_, _, false, false) => ("all", Some(pick), true),
                                    (_, _, true, true) => (hold.unwrap_or("action"), None, false),
                                    _ => (pick, hold, active),
                                };
                            expected.push(json!({"chosen":pick,"saved":hold}));
                        }
                        assert_eq!(run(&request), json!({"after":expected}), "{request}");
                        checked += 1;
                    }
                }
            }
        }
    }
    assert_eq!(checked, 8400);
}
