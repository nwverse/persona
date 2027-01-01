//! Names only in the native manifest. Expected sections are the shared Web/Apple fixture's,
//! never part of the projection input. The bounded matrix also runs without a JS installation.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::sidebar_chats::{Input, project};
use serde_json::{Value, json};

const CORPUS: &str = include_str!("../../../../../spec/fixtures/sidebar-chats/cases.json");

fn run(input: &Value) -> Result<Value, String> {
    let snapshot: Input = serde_json::from_value(input.clone()).map_err(|e| e.to_string())?;
    Ok(serde_json::to_value(project(&snapshot)?).unwrap())
}

#[test]
fn exact_manifest_and_complete_ordered_sections() {
    let doc: Value = serde_json::from_str(CORPUS).unwrap();
    assert_eq!(doc["schema_version"], 1);
    assert_eq!(doc["operation"], "sidebar_chats");
    let cases = doc["cases"].as_array().unwrap();
    let names: Vec<String> = serde_json::from_str(include_str!("../../../tests/sidebar_chats_manifest.json")).unwrap();
    assert_eq!(names.len(), 39);
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), 39);
    assert_eq!(cases.len(), names.len());
    for (case, name) in cases.iter().zip(names) {
        assert_eq!(case["name"], name);
        assert!(!case["description"].as_str().unwrap().is_empty());
        let actual = run(&case["input"]).unwrap_or_else(|e| panic!("{name}: {e}"));
        assert_eq!(actual, case["expected"], "{name}");
        for key in ["directions", "pinned", "groups", "waiting", "recent"] {
            let mut wrong = case["expected"].clone();
            let list = wrong[key].as_array_mut().unwrap();
            if list.len() > 1 {
                list.swap(0, 1);
            } else {
                list.push(json!("extra"));
            }
            assert_ne!(actual, wrong, "{name}: wrong {key}");
        }
        if !actual["groups"].as_array().unwrap().is_empty() {
            let mut wrong = case["expected"].clone();
            wrong["groups"][0]["color"] = json!("wrong");
            assert_ne!(actual, wrong, "{name}: wrong color");
        }
    }
}

fn chat(id: &str, state: &str) -> Value {
    json!({"machine_id":"hub", "session_id":id, "assistant":true, "status":"idle", "state":state})
}

#[test]
fn rejects_malformed_records_even_when_a_row_would_be_hidden() {
    let row = chat("x", "idle");
    let good = json!({"assistant":{"machine_id":"hub"}, "conversations":[row]});
    assert_eq!(run(&good).unwrap()["recent"], json!(["x"]));
    let mut bad = vec![
        json!({}),
        json!(null),
        json!({"conversations":[]}),
        json!({"assistant":good["assistant"]}),
        json!([good["assistant"], [row], [], [], {}, 5]),
    ];
    for (key, value) in [
        ("assistant", json!({})),
        ("assistant", json!({"machine_id":" "})),
        ("conversations", json!({})),
        ("conversations", json!([row, row])),
        ("running", json!("x")),
        ("needs_you", json!([null])),
        ("task_chats", json!("x")),
        ("task_chats", json!([" "])),
        ("filed", json!({"d":"x"})),
        ("filed", json!({"d":[""]})),
        ("recent_limit", json!(-1)),
        ("recent_limit", json!(1.5)),
        ("recent_limit", json!("0")),
        ("expected", json!({})),
    ] {
        let mut input = good.clone();
        input[key] = value;
        bad.push(input);
    }
    for (key, value) in [
        ("leaders", json!([3])),
        ("conversation_order", json!([" "])),
        ("pinned_conversations", json!([{}])),
        ("pinned_conversations", json!([["p", "hub"]])),
        ("conversation_groups", json!([["tag", "blue"]])),
        ("conversation_groups", json!([{"tag":"tag"}])),
        ("conversation_tag_filters", json!({})),
        ("conversation_pins_orthogonal", json!(1)),
    ] {
        let mut input = good.clone();
        input["assistant"][key] = value;
        bad.push(input);
    }
    for (key, value) in [
        ("session_id", json!("")),
        ("machine_id", json!(null)),
        ("archived", json!(1)),
        ("tags", json!([false])),
        ("state", json!(4)),
        ("pending_interactions", json!(-1)),
        ("work", json!([true])),
        ("view", json!(["working", {}, false, 30])),
        ("updated_at", json!("2025-02-29T00:00:00Z")),
        ("updated_at", json!("2026-04-02T03:00:00+24:00")),
    ] {
        let mut input = good.clone();
        input["conversations"][0]["deleted"] = json!(true);
        input["conversations"][0][key] = value;
        bad.push(input);
    }
    for input in bad {
        assert!(run(&input).is_err(), "accepted: {input}");
        if let Ok(snapshot) = serde_json::from_str::<Input>(&input.to_string()) {
            assert!(project(&snapshot).is_err(), "accepted JSON: {input}");
        }
    }
}

#[test]
fn order_does_not_depend_on_input_order_or_fractional_precision() {
    let mut rows = vec![
        ("a", "2026-01-02T00:00:00.123000001Z"),
        ("B", "2026-01-02T05:45:00.123999999+05:45"),
        ("c", "2026-01-01T20:30:00.124-03:30"),
        ("d", "2026-01-01T00:00:00Z"),
    ]
    .into_iter()
    .map(|(id, t)| json!({"machine_id":"hub","session_id":id,"updated_at":t,"state":"idle"}))
    .collect::<Vec<_>>();
    rows.push(chat("0", "idle"));
    for _ in 0..rows.len() {
        rows.rotate_left(1);
        let input = json!({"assistant":{"machine_id":"hub", "conversation_order":["gone","d"]},"conversations":rows});
        assert_eq!(run(&input).unwrap()["recent"], json!(["d", "c", "B", "a", "0"]));
    }
}

#[test]
fn hub_view_and_old_status_fallback_are_distinct_from_tree_attention() {
    let input = json!({
        "assistant":{"machine_id":"hub", "leaders":["missing"], "pinned_conversations":[{"conversation_id":"gone"}]},
        "conversations":[
            {"machine_id":"hub", "session_id":"a", "status":"blocked"},
            {"machine_id":"hub", "session_id":"b", "status":"idle", "pending_interactions":1},
            {"machine_id":"hub", "session_id":"c", "state":"idle", "status":"blocked", "pending_interactions":1},
            {"machine_id":"hub", "session_id":"d", "state":"needs_you", "view":{"phase":"working", "rank":30}},
            {"machine_id":"hub", "session_id":"e", "state":"working", "view":{"phase":"done", "reason":{"kind":"asks"}, "rank":21}},
            {"machine_id":"hub", "session_id":"f", "status":"done"}
        ],
        "running":["e"], "needs_you":["c"], "filed":{"missing":["d"]}, "recent_limit":1
    });
    assert_eq!(
        run(&input).unwrap(),
        json!({"directions":[],"pinned":[],"groups":[],"waiting":["a","b","e"],"recent":["c","d","f"]})
    );
}

fn legacy_cards() -> Value {
    json!({"assistant":{"machine_id":"hub"}, "recent_limit":1, "conversations":[
        chat("a", "idle"),
        {"machine_id":"hub", "session_id":"b", "status":"idle", "state":"", "pending_interactions":1},
        {"machine_id":"hub", "session_id":"c", "status":"done", "state":"", "turn_error":"failed"},
        {"machine_id":"hub", "session_id":"d", "state":"working", "pending_interactions":1},
        {"machine_id":"hub", "session_id":"e", "state":"", "pending_interactions":1, "view":{"phase":"idle", "rank":40}}
    ]})
}

#[test]
fn legacy_blank_state_infers_cards_and_suppresses_failed_unread() {
    let mut input = legacy_cards();
    let expected = json!({"directions":[],"pinned":[],"groups":[],"waiting":["b"],"recent":["a","d"]});
    for state in [json!(""), json!(" \t\n"), Value::Null] {
        for row in &mut input["conversations"].as_array_mut().unwrap()[1..=2] {
            row["state"] = state.clone();
        }
        assert_eq!(run(&input).unwrap(), expected, "state={state}");
    }
    // Blank states also use the same old status vocabulary as an omitted state.
    for status in ["idle", "working", "blocked", "done", "offline", "future"] {
        for cards in [0, 1] {
            for failed in [false, true] {
                let row = &mut input["conversations"][1];
                *row = json!({"machine_id":"hub", "session_id":"b", "status":status, "pending_interactions":cards,
                    "turn_error":if failed { "failed" } else { "" }});
                let omitted = run(&input).unwrap();
                for state in ["", " \t"] {
                    input["conversations"][1]["state"] = json!(state);
                    assert_eq!(run(&input).unwrap(), omitted, "{input}");
                }
            }
        }
    }
}

fn legacy_tasks() -> Value {
    json!({"assistant":{"machine_id":"hub", "main":"main", "pinned_conversations":[{"conversation_id":"pin"}],
    "conversation_groups":[{"tag":"work", "color":"blue"}]}, "recent_limit":0,
    "task_chats":["empty", "missing", "blank", "explicit", "future", "pin", " tagged ", "null"],
    "conversations":[
        {"machine_id":"hub", "session_id":"empty", "origin":""},
        {"machine_id":"hub", "session_id":"missing"},
        {"machine_id":"hub", "session_id":"blank", "origin":" \t"},
        {"machine_id":"hub", "session_id":"explicit", "origin":"user"},
        {"machine_id":"hub", "session_id":"future", "origin":"new_origin"},
        {"machine_id":"hub", "session_id":"pin"},
        {"machine_id":"hub", "session_id":"tagged", "tags":["work"]},
        {"machine_id":"hub", "session_id":"null", "origin":null, "state":"needs_you"},
        {"machine_id":"hub", "session_id":"task", "origin":" task "}, chat("plain", "idle")
    ]})
}

#[test]
fn legacy_task_chats_only_fill_blank_origins_after_pins() {
    let mut input = legacy_tasks();
    let filtered = run(&input).unwrap();
    assert_eq!(
        filtered,
        json!({"directions":[],"pinned":["pin"],"groups":[{"tag":"work","color":"blue","chats":[]}],
        "waiting":[],"recent":["explicit","future","plain"]})
    );
    input["assistant"]["recent_task_chats"] = json!(true);
    let shown = run(&input).unwrap();
    assert_eq!(
        shown["recent"],
        json!(["blank", "empty", "explicit", "future", "missing", "plain", "task"])
    );
    assert_eq!(shown["waiting"], json!(["null"]));
    assert_eq!(shown["groups"][0]["chats"], json!(["tagged"]));
    input["assistant"]["recent_task_chats"] = json!(false);
    input.as_object_mut().unwrap().remove("task_chats");
    let omitted = run(&input).unwrap();
    assert_eq!(
        omitted["recent"],
        json!(["blank", "empty", "explicit", "future", "missing", "plain"])
    );
    for unset in [Value::Null, json!([])] {
        input["task_chats"] = unset;
        assert_eq!(run(&input).unwrap(), omitted);
    }
}

fn unset_options() -> Value {
    json!({
        "assistant":{
            "machine_id":"hub", "main":null, "leaders":null, "recent_task_chats":null,
            "pinned_conversations":null, "conversation_pins_orthogonal":null, "conversation_order":null,
            "conversation_groups":null, "conversation_tag_filters":null, "conversation_groups_conditional":null
        },
        "conversations":[{"machine_id":"hub","session_id":"a","state":"idle","tags":null},chat("b","idle")]
    })
}

#[test]
fn null_preferences_are_unset_and_hub_order_keeps_the_first_occurrence() {
    let mut input = unset_options();
    assert_eq!(
        run(&input).unwrap(),
        json!({"directions":[],"pinned":[],"groups":[],"waiting":[],"recent":["a","b"]})
    );
    // Noncanonical preferences: normalize like the hub before presentation, not like a last-write map.
    input["assistant"]["conversation_order"] = json!([" b ", "a", "b"]);
    assert_eq!(run(&input).unwrap()["recent"], json!(["b", "a"]));
    input["assistant"]["pinned_conversations"] = json!([{"conversation_id":" b "},{"conversation_id":"b"}]);
    assert_eq!(
        run(&input).unwrap(),
        json!({"directions":[],"pinned":["b"],"groups":[],"waiting":[],"recent":["a"]})
    );
}

fn stopped_turn() -> Value {
    json!({"assistant":{"machine_id":"hub"},"recent_limit":1,
        "conversations":[chat("a","idle"),{
            "machine_id":"hub", "session_id":"b", "state":"unread", "status":"done",
            "turn_error":"limit", "turn_error_kind":"usage_limit", "awaits_reply":true
        }]
    })
}

#[test]
fn a_stopped_turn_is_not_an_ask_and_never_consults_a_clock() {
    let mut input = stopped_turn();
    assert_eq!(
        run(&input).unwrap(),
        json!({"directions":[],"pinned":[],"groups":[],"waiting":[],"recent":["a"]})
    );
    input["conversations"][1]["work"] = json!({"resets_at":"2026-01-01T12:00:00Z"});
    assert!(run(&input).is_err());
    input["conversations"][1]["work"] = Value::Null;
    input["conversations"][1]["turn_error_resets_at"] = json!("2026-01-01T12:00:00Z");
    assert!(run(&input).is_err());
    input["running"] = json!(["b"]);
    assert_eq!(run(&input).unwrap()["recent"], json!(["a", "b"]));
}

#[test]
fn conditional_filters_keep_exact_spelling_and_duplicate_positions() {
    let mut input = json!({
        "assistant":{"machine_id":"hub", "conversation_tag_filters":[" x ","x","x"],"conversation_groups_conditional":true},
        "conversations":[{"machine_id":"hub","session_id":"s","state":"idle","tags":["x"]}]
    });
    assert_eq!(
        run(&input).unwrap()["groups"],
        json!([
            {"tag":" x ","color":"blue","chats":[]}, {"tag":"x","color":"green","chats":["s"]}, {"tag":"x","color":"amber","chats":[]}
        ])
    );
    input["assistant"]["conversation_groups"] = json!([{"tag":"x","color":"future"}]);
    assert_eq!(
        run(&input).unwrap()["groups"],
        json!([{"tag":"x","color":"future","chats":["s"]}])
    );
}

// Six ordinary rows precede the subject. A running row precedes that window and an unread
// one follows it. Vary whether the direction consumes a pin or an ordinary place, and whether
// the subject can claim any place at all. No attention fold is reached on either reference client.
const LIMITS: [Option<usize>; 7] = [None, Some(0), Some(1), Some(5), Some(6), Some(7), Some(8)];
const STATES: [(&str, bool); 7] = [
    ("idle", false),
    ("working", false),
    ("unread", false),
    ("needs_you", false),
    ("idle", true),
    ("unread", true),
    ("working", true),
];

#[derive(Clone, Copy, Debug)]
struct Scenario {
    orthogonal: bool,
    pin_direction: bool,
    pin_chat: bool,
    tagged: bool,
    filed: bool,
    running: bool,
    needs_you: bool,
    state: &'static str,
    asks: bool,
    limit: Option<usize>,
}

fn matrix() -> impl Iterator<Item = Scenario> {
    // Tree Needs You is supplied only on orthogonal hubs. Tree Running exists in both modes.
    (0..96).flat_map(|mask| {
        STATES.into_iter().flat_map(move |(state, asks)| {
            LIMITS.into_iter().map(move |limit| Scenario {
                orthogonal: mask >= 32,
                pin_direction: mask & 1 != 0,
                pin_chat: mask & 2 != 0,
                tagged: mask & 4 != 0,
                filed: mask & 8 != 0,
                running: mask & 16 != 0,
                needs_you: mask >= 64,
                state,
                asks,
                limit,
            })
        })
    })
}

impl Scenario {
    fn input(self) -> Value {
        let mut pins = vec![];
        if self.pin_chat {
            pins.push(json!({"machine_id":"hub","conversation_id":"x"}));
        }
        if self.pin_direction {
            pins.push(json!({"machine_id":"hub","conversation_id":"dir"}));
        }
        let mut subject = chat("x", self.state);
        subject["awaits_reply"] = json!(self.asks);
        if self.tagged {
            subject["tags"] = json!(["second", "first"]);
        }
        let mut input = json!({
            "assistant":{
                "machine_id":"hub", "main":"main", "leaders":["dir"], "conversation_pins_supported":true,
                "conversation_pins_orthogonal":self.orthogonal, "pinned_conversations":pins,
                "conversation_groups":[{"tag":"first","color":"blue"},{"tag":"second","color":"pink"}],
                "conversation_order":["run","a","b","c","d","e","f","x","dir","unread","wait"]
            },
            "conversations":[subject,chat("dir","idle"),chat("wait","needs_you"),chat("run","working"),
                chat("unread","unread"),chat("f","idle"),chat("e","idle"),chat("d","idle"),
                chat("c","idle"),chat("b","idle"),chat("a","idle")]
        });
        if self.filed {
            input["filed"] = json!({"dir":["x"]});
        }
        if self.needs_you {
            input["needs_you"] = json!(["x"]);
        }
        if self.running {
            input["running"] = json!(["x"]);
        }
        if let Some(limit) = self.limit {
            input["recent_limit"] = json!(limit);
        }
        input
    }

    fn check(self, sections: &Value) {
        let dir_ordinary = self.orthogonal && !self.pin_direction;
        let in_group = self.tagged && !self.pin_chat;
        let waiting = !self.pin_chat
            && !self.tagged
            && (self.needs_you || self.state == "needs_you" || (self.asks && self.state != "working"));
        let eligible = !self.pin_chat && !self.tagged && !waiting && (!self.filed || dir_ordinary);
        let free = self.running || matches!(self.state, "working" | "unread");
        let n = match self.limit {
            None => 5,
            Some(0) => 8,
            Some(n) => n,
        };
        let mut recent = vec!["run"];
        recent.extend(["a", "b", "c", "d", "e", "f"].into_iter().take(n));
        if eligible && (free || n > 6) {
            recent.push("x");
        }
        if dir_ordinary && n > 6 + usize::from(eligible && !free) {
            recent.push("dir");
        }
        recent.push("unread");
        let mut pinned = vec![];
        if self.pin_chat {
            pinned.push("x");
        }
        if self.orthogonal && self.pin_direction {
            pinned.push("dir");
        }
        assert_eq!(
            sections,
            &json!({
                "directions":if self.orthogonal { vec![] } else { vec!["dir"] }, "pinned":pinned,
                "groups":[{"tag":"first","color":"blue","chats":if in_group { vec!["x"] } else { vec![] }},
                    {"tag":"second","color":"pink","chats":[]}],
                "waiting":if waiting { vec!["x","wait"] } else { vec!["wait"] }, "recent":recent
            }),
            "{self:?}"
        );
    }
}

#[test]
fn bounded_matrix_preserves_row_ownership_and_ordinary_places() {
    let mut checked = 0;
    for case in matrix() {
        case.check(&run(&case.input()).unwrap());
        checked += 1;
    }
    assert_eq!(checked, 4704);
}

#[test]
#[ignore = "requires Node and the Web client's installed Vite dependencies; see native/app-core/README.md"]
fn differential_against_web() {
    let doc: Value = serde_json::from_str(CORPUS).unwrap();
    let mut inputs: Vec<_> = doc["cases"]
        .as_array()
        .unwrap()
        .iter()
        .map(|c| c["input"].clone())
        .collect();
    inputs.extend(matrix().map(Scenario::input));
    inputs.extend([unset_options(), stopped_turn(), legacy_cards(), legacy_tasks()]);
    let mut tasks = legacy_tasks();
    tasks["assistant"]["recent_task_chats"] = json!(true);
    inputs.push(tasks.clone());
    tasks["assistant"]["recent_task_chats"] = json!(false);
    tasks["task_chats"] = Value::Null;
    inputs.push(tasks);
    // Compare the whitespace extension separately to the real missing-state reader. Web's
    // activityOf uses truthiness ("" is false, " " is true); it does not trim arbitrary strings.
    let mut missing = legacy_cards();
    missing["conversations"][1].as_object_mut().unwrap().remove("state");
    inputs.push(missing);
    assert_eq!(inputs.len(), 39 + 4704 + 7);
    let mut child = Command::new("node")
        .env("VITEST", "true")
        .args(["--no-experimental-webstorage", "../../tests/sidebar_chats_web.mjs"])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    serde_json::to_writer(child.stdin.take().unwrap(), &inputs).unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success(), "Web projection failed: {}", output.status);
    let web: Vec<Value> = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(web.len(), inputs.len());
    let mut whitespace = legacy_cards();
    whitespace["conversations"][1]["state"] = json!(" \t\n");
    assert_eq!(
        run(&whitespace).unwrap(),
        *web.last().unwrap(),
        "blank vs omitted Web state"
    );
    for (input, expected) in inputs.iter().zip(web) {
        assert_eq!(run(input).unwrap(), expected, "Web mismatch for {input}");
    }
    println!("Web differential: {} complete snapshots matched", inputs.len());
}
