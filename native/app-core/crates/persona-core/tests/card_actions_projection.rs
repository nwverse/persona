//! Compare whole cards, including omitted fields. Only the request crosses the projection boundary.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::card_actions::{Input, project, project_json};
use persona_core::card_actions_wire::{PendingCard, PendingCardActionKey as Key, PendingCardClass as Class};
use serde_json::{Value, json};

const CASES: &str = include_str!("../../../../../spec/fixtures/card-actions/cases.json");
const EXTRA: &str = include_str!("../../../../../spec/fixtures/card-actions/leader-and-review.json");
const MANIFEST: &str = include_str!("../../../tests/card_actions_manifest.json");
const NOW: &str = "2026-12-01T09:00:00.000000001Z";
const EARLIER: &str = "2026-12-01T09:00:00Z";

fn run(input: &Value) -> Value {
    let raw = project_json(&input.to_string()).unwrap_or_else(|e| panic!("{e}: {input}"));
    serde_json::from_str(&raw).unwrap()
}

fn manifest_matches(rows: &[Value], names: &[String]) -> bool {
    rows.len() == 33
        && names.iter().all(|n| !n.is_empty())
        && names.iter().collect::<BTreeSet<_>>().len() == 33
        && rows
            .iter()
            .map(|row| row["name"].as_str().unwrap())
            .eq(names.iter().map(String::as_str))
}

fn fixtures() -> Vec<Value> {
    let mut cases = Vec::new();
    for (file, count) in [(CASES, 33), (EXTRA, 4)] {
        let doc: Value = serde_json::from_str(file).unwrap();
        assert_eq!(doc["schema_version"], 1);
        let rows = doc["cases"].as_array().unwrap();
        assert_eq!(rows.len(), count);
        cases.extend_from_slice(rows);
    }
    cases
}

#[test]
fn exact_manifest_and_complete_ordered_cards() {
    let rows = fixtures();
    let mut names: Vec<String> = serde_json::from_str(MANIFEST).unwrap();
    assert!(manifest_matches(&rows[..33], &names));
    names.swap(0, 1);
    assert!(!manifest_matches(&rows[..33], &names));
    let mut shapes = [0; 4];
    for (i, row) in rows.iter().enumerate() {
        let name = &row["name"];
        let input = row.get("input").unwrap();
        if i < 33 {
            let index = ["decision", "interaction", "reply_draft", "write_back"]
                .iter()
                .position(|k| input["shape"] == *k)
                .unwrap();
            shapes[index] += 1;
        }
        let expected = row.get("expected").unwrap();
        let actual = run(input);
        assert_eq!(&actual, expected, "{name}");
        let typed: Input = serde_json::from_value(input.clone()).unwrap();
        assert_eq!(serde_json::to_value(project(&typed)).unwrap(), actual, "{name}");
        let mut wrong = expected.clone();
        if let Some(actions) = wrong["actions"].as_array_mut().filter(|a| a.len() > 1) {
            actions.swap(0, 1);
        } else {
            wrong["card_class"] = json!("wrong");
        }
        assert_ne!(actual, wrong, "{name}");
    }
    assert_eq!(shapes, [10, 21, 1, 1]);
    println!("card-actions: 33/33 and 4/4 direction and review cases");
}

#[test]
fn closed_card_wire_keeps_unknown_values_and_does_not_trust_precomputed_cards() {
    let raw = json!({"card_class":"future","actions":[{"key":"new_key"}]});
    let card: PendingCard = serde_json::from_value(raw.clone()).unwrap();
    assert_eq!(card.card_class, Some(Class::Unknown("future".into())));
    assert_eq!(card.actions.as_ref().unwrap()[0].key, Key::Unknown("new_key".into()));
    assert_eq!(serde_json::to_value(card).unwrap(), raw);
    assert_eq!(
        Class::ALL,
        &[Class::Answer, Class::Approve, Class::ConfirmSend, Class::Tell]
    );
    assert_eq!(Key::ALL.len(), 7);
    let ix = json!({"shape":"interaction","interaction":{"kind":"plan","card":raw}});
    assert_eq!(
        run(&ix),
        json!({"card_class":"approve","actions":[{"key":"hand_back"}]})
    );
    let absent = json!({"shape":"decision","facts":{"card":raw},"expired":false});
    assert_eq!(run(&absent), json!({}));
}

#[test]
fn malformed_requests_are_not_absent_cards() {
    for bad in [
        json!(null),
        json!([]),
        json!({}),
        json!(["reply_draft"]),
        json!({"shape":"future"}),
        json!({"shape":"reply_draft","expected":{}}),
        json!({"shape":"write_back","interaction":{}}),
        json!({"shape":"decision","facts":{}}),
        json!({"shape":"decision","facts":[],"expired":false}),
        json!({"shape":"decision","facts":{"ask":{"options":[["label"]]}},"expired":false}),
        json!({"shape":"decision","facts":{"done_at":"invalid"},"expired":false}),
        json!({"shape":"decision","facts":{"supervision":{"reviews":[{"at":"bad"}]}},"expired":false}),
        json!({"shape":"decision","facts":{},"direction_leaders":[2],"expired":false}),
        json!({"shape":"interaction","interaction":{}}),
        json!({"shape":"interaction","interaction":{"kind":false}}),
        json!({"shape":"interaction","interaction":{"kind":{"question":null}}}),
        json!({"shape":"interaction","interaction":{"kind":0}}),
        json!({"shape":"interaction","interaction":{"kind":"question","tool_name":{"ask_user":null}}}),
        json!({"shape":"decision","expired":false,"facts":{"ask":{"outcome":{"decide":null}}}}),
        json!({"shape":"decision","expired":false,"facts":{"ask":{"delivery":{"blocked":null}}}}),
        json!({"shape":"decision","expired":false,"facts":{"supervision":{"state":{"needs_user":null}}}}),
        json!({"shape":{"reply_draft":null}}),
        json!({"shape":2}),
        json!({"shape":"interaction","interaction":{"kind":"screen","dialog":["a","b"]}}),
        json!({"shape":"interaction","interaction":{"kind":"plan","requires_review":"true"}}),
    ] {
        assert_eq!(
            project_json(&bad.to_string()),
            Err("card_actions: invalid input"),
            "{bad}"
        );
    }
    for bad in [
        "",
        "not JSON",
        r#"{"shape":"decision","shape":"write_back"}"#,
        r#"{"shape":"interaction","interaction":{"kind":"permission","kind":"question"}}"#,
    ] {
        assert_eq!(project_json(bad), Err("card_actions: invalid input"));
    }
}

// The same generated inputs drive the offline invariants and the optional live Go comparison.
fn decision_cases(mut check: impl FnMut(Value, Value)) {
    for flags in 0..64 {
        let decision = flags & 1 == 0;
        let blocked = flags & 2 != 0;
        let expired = flags & 4 != 0;
        let done = flags & 8 != 0;
        let verdict = if flags & 16 != 0 { "" } else { " " };
        let current = flags & 32 != 0;
        for state in ["needs_user", "pending_review", "future"] {
            for (labels, has_choice) in [
                (vec![], false),
                (vec!["A", "\u{2003}"], false),
                (vec![" ", "A", "A"], true),
            ] {
                let options: Vec<_> = labels.iter().map(|label| json!({"label":label})).collect();
                for (round, dismissed) in [
                    (Value::Null, false),
                    (json!({}), false),
                    (json!({"review_at":EARLIER,"dismissal_id":"d"}), false),
                    (json!({"review_at":NOW,"dismissal_id":"d"}), true),
                ] {
                    let input = json!({"shape":"decision","expired":expired,"direction_leaders":[if current {"dir"} else {"other"}],
                        "facts":{"direction_id":"dir","done_at":done.then_some(NOW),"decision_review":round,
                        "ask":{"outcome":if decision {"decide"} else {"future"}, "verdict":verdict,
                            "delivery":if blocked {"blocked"} else {"future"},"options":options},
                        "supervision":{"state":state,"reviews":[{"at":EARLIER},{"at":NOW}]}}});
                    let mut dismiss = json!({"key":"dismiss"});
                    if round.is_null() && !(decision && blocked) {
                        dismiss["disabled"] = json!(true);
                    }
                    let mut actions = vec![json!({"key":"later"}), dismiss];
                    let mut expected = json!({});
                    if decision {
                        expected["card_class"] = json!("answer");
                    }
                    if decision && has_choice && !blocked && !expired {
                        if !done && !verdict.is_empty() && state == "needs_user" && !dismissed {
                            actions.push(json!({"key":"ask_in_main"}));
                            if current {
                                actions.push(json!({"key":"ask_in_direction","target":"dir"}));
                            }
                        }
                        actions.push(json!({"key":"write_other"}));
                    }
                    expected["actions"] = json!(actions);
                    check(input, expected);
                }
            }
        }
    }
}

fn ownership_cases(mut check: impl FnMut(Value, Value)) {
    let base = fixtures()[0]["input"].clone();
    for (direction, supervisor, origin, candidate) in [
        (" d ", "s", "o", "d"),
        ("", " s ", "o", "s"),
        ("\u{2003}", "\t", " o ", "o"),
        ("", "", "", ""),
        ("gone", "s", "o", "gone"),
        ("", "gone", "o", "gone"),
    ] {
        for leaders in [
            Value::Null,
            json!([]),
            json!(["d", "s", "o"]),
            json!(["s", "o"]),
            json!(["o"]),
            json!([" D ", "gone", "gone"]),
        ] {
            let mut input = base.clone();
            input["facts"]["direction_id"] = json!(direction);
            input["facts"]["supervision"]["supervisor"] = json!(supervisor);
            input["facts"]["origin"] = json!(origin);
            let mut expected = json!({"card_class":"answer","actions":[{"key":"later"},{"key":"dismiss"},{"key":"ask_in_main"},{"key":"write_other"}]});
            if leaders.is_null() {
                check(input.clone(), expected.clone()); // omitted: no leader predicate
            }
            if let Some(ids) = leaders.as_array()
                && ids.contains(&json!(candidate))
            {
                expected["actions"]
                    .as_array_mut()
                    .unwrap()
                    .insert(3, json!({"key":"ask_in_direction","target":candidate}));
            }
            input["direction_leaders"] = leaders; // explicit null is also a nil slice in Go
            check(input, expected);
        }
    }
    for (reviews, dismissed) in [
        (json!(null), true),
        (json!([]), true),
        (json!([{}]), true),
        (json!([{"at":"0001-01-01T00:00:00Z"}]), true),
        (json!([{"at":NOW},{"at":EARLIER}]), true),
        (json!([{"at":EARLIER},{"at":NOW}]), false),
    ] {
        let mut input = base.clone();
        input["facts"]["supervision"]["reviews"] = reviews;
        input["facts"]["decision_review"] = json!({"review_at":EARLIER,"dismissal_id":"d"});
        let mut actions = vec![json!({"key":"later"}), json!({"key":"dismiss"})];
        if !dismissed {
            actions.push(json!({"key":"ask_in_main"}));
        }
        actions.push(json!({"key":"write_other"}));
        check(input, json!({"card_class":"answer","actions":actions}));
    }
}

fn interaction_cases(mut check: impl FnMut(Value, Value)) {
    for kind in ["question", "permission", "plan", "screen", "elicitation", "future"] {
        for tool in [
            "ask_user",
            "persona_tool_loop",
            "persona_session_review",
            "command_input",
            "secret_run",
            "secret_handoff",
            "other",
            "",
        ] {
            for flags in 0..64 {
                let cancel = flags & 1 != 0;
                let hand_back = flags & 2 == 0;
                let delegated = flags & 4 != 0;
                let terminal = flags & 8 != 0;
                let elsewhere = flags & 16 != 0;
                let review = flags & 32 != 0;
                let input = json!({"shape":"interaction","interaction":{"kind":kind,"tool_name":tool,
                    "can_cancel":cancel,"no_hand_back":!hand_back,"delegating":delegated,"terminal_only":terminal,
                    "answer_in":if elsewhere {"other"} else {""},"requires_review":review}});
                if kind == "future" {
                    check(input, json!({}));
                    continue;
                }
                let class = match (kind, tool) {
                    ("permission", "command_input") => "answer",
                    ("permission" | "plan", _) => "approve",
                    _ => "answer",
                };
                let mut expected = json!({"card_class":class});
                if review {
                    expected["requires_review"] = json!(true);
                }
                let keys: &[&str] = match (kind, tool) {
                    _ if terminal && elsewhere => &[],
                    ("question", "persona_session_review") | ("permission", "secret_run" | "secret_handoff") => &[],
                    ("question", "persona_tool_loop") => &["skip"],
                    ("question", "ask_user") => &["skip", "write_other"],
                    ("question", _) => &["skip", "hand_back", "write_other"],
                    _ if delegated => &[],
                    _ => &["hand_back"],
                };
                let actions: Vec<_> = keys
                    .iter()
                    .filter(|&&key| match key {
                        "skip" => cancel,
                        "hand_back" => hand_back,
                        _ => true,
                    })
                    .map(|key| json!({"key": key}))
                    .collect();
                if !actions.is_empty() {
                    expected["actions"] = json!(actions);
                }
                check(input, expected);
            }
        }
    }
}

fn dialog_cases(mut check: impl FnMut(Value, Value)) {
    for heading in ["Bash command", "PowerShell command"] {
        for (suffix, whole) in [
            ("", true),
            ("\nx", true),
            ("!", true),
            ("\u{e9}", true),
            ("_", false),
            ("7", false),
            ("s", false),
            ("A", false),
        ] {
            for prefix in ["", "\n"] {
                for command in ["", " "] {
                    let dialog = json!({"detail":format!("{prefix}{heading}{suffix}"),"command":command});
                    let class = if !command.is_empty() || (whole && prefix.is_empty()) {
                        "approve"
                    } else {
                        "answer"
                    };
                    check(
                        json!({"shape":"interaction","interaction":{"kind":"screen","dialog":dialog}}),
                        json!({"card_class":class,"actions":[{"key":"hand_back"}]}),
                    );
                }
            }
        }
    }
}

fn matrix(mut check: impl FnMut(Value, Value)) {
    decision_cases(&mut check);
    ownership_cases(&mut check);
    interaction_cases(&mut check);
    dialog_cases(check);
}

const MATRIX: usize = 2304 + 48 + 3072 + 64;

#[test]
fn bounded_action_order_eligibility_and_targets() {
    let mut checked = 0;
    let mut observed = BTreeSet::new();
    matrix(|input, expected| {
        let actual = run(&input);
        assert_eq!(actual, expected, "{input}");
        if let Some(actions) = actual["actions"].as_array() {
            assert!(!actions.is_empty());
            let mut keys = BTreeSet::new();
            for action in actions {
                let key = action["key"].as_str().unwrap();
                observed.insert(key.to_owned());
                assert!(keys.insert(key));
                assert_eq!(action.get("target").is_some(), key == "ask_in_direction");
                if let Some(disabled) = action.get("disabled") {
                    assert_eq!(key, "dismiss");
                    assert_eq!(disabled, true);
                }
            }
        }
        checked += 1;
    });
    assert_eq!(checked, MATRIX);
    assert_eq!(observed, Key::ALL.iter().map(|k| k.as_str().to_owned()).collect());
    println!("card-actions matrix: {checked}/{MATRIX}");
}

#[test]
#[ignore = "requires Python 3 and the server Go toolchain; see native/app-core/README.md"]
fn differential_against_go() {
    let mut inputs: Vec<_> = fixtures().into_iter().map(|mut row| row["input"].take()).collect();
    matrix(|input, _| inputs.push(input));
    assert_eq!(inputs.len(), 33 + 4 + MATRIX);
    let mut child = Command::new("python3")
        .args(["-I", "../../tests/card_actions_differential.py"])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    serde_json::to_writer(child.stdin.take().unwrap(), &inputs).unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success(), "Go reference failed: {}", output.status);
    let cards: Vec<Value> = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(cards.len(), inputs.len());
    for (input, card) in inputs.iter().zip(&cards) {
        assert_eq!(run(input), *card, "{input}");
    }
    println!("Go card-actions: {}/{} complete results", cards.len(), inputs.len());
}
