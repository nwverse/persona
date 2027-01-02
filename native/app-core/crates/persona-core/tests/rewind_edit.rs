//! The ordered shared corpus and bounded combinations of access, activity, ownership and branch state.

use std::collections::BTreeSet;
use std::io::Write;
use std::process::{Command, Stdio};

use persona_core::rewind_edit::project_json;
use serde_json::{Value, json};

fn project(request: &Value) -> Value {
    let raw = project_json(&request.to_string()).unwrap_or_else(|e| panic!("{e}: {request}"));
    serde_json::from_str(&raw).unwrap()
}

fn run(operation: &str, input: &Value) -> Value {
    project(&json!({"operation":operation, "input":input}))
}

fn corpus() -> Vec<(String, Value, Value)> {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/rewind_edit_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    let mut rows = Vec::new();
    for (op, count) in [("eligibility", 36), ("rewind_points", 26), ("branch_view", 8)] {
        let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../../../spec/fixtures/rewind-edit")
            .join(format!("{op}.json"));
        let doc: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
        assert_eq!(doc["version"], 1);
        let cases = doc["cases"].as_array().unwrap();
        let mut names: Vec<_> = cases.iter().map(|row| row["name"].as_str().unwrap()).collect();
        assert_eq!(names.len(), count);
        assert!(names.iter().all(|n| !n.trim().is_empty()));
        assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(manifest[op], json!(names));
        names.swap(0, 1);
        assert_ne!(manifest[op], json!(names));
        for case in cases {
            let request = json!({"operation":op, "input":case["input"]});
            rows.push((
                case["name"].as_str().unwrap().to_owned(),
                request,
                case["expected"].clone(),
            ));
        }
    }
    rows
}

#[test]
fn all_36_edits_26_points_and_8_branch_views() {
    let rows = corpus();
    assert_eq!(rows.len(), 70);
    for (name, request, expected) in rows {
        let result = project(&request);
        assert_eq!(result, expected, "{name}");
        let mut wrong = expected;
        let flag = if request["operation"] == "branch_view" {
            "composer_read_only"
        } else {
            "can_rewind"
        };
        wrong[flag] = json!(!wrong[flag].as_bool().unwrap());
        assert_ne!(result, wrong, "{name}");
    }
}

fn owner() -> Value {
    json!({"viewer_role":"full", "session":{"session_id":"s","assistant":true,"state":"idle",
           "capabilities":{"send":true,"rewind":true,"rewind_code":true,"edit_in_place":true}},
           "item":{"id":"i#0","kind":"text","role":"user","text":"owner"}})
}

fn activity_matrix(mut check: impl FnMut(&Value)) {
    for assistant in [false, true] {
        for state in ["idle", "offline", "working", "needs_you", "unread", "future"] {
            for flags in 0..64 {
                let mut input = owner();
                let s = &mut input["session"];
                s["assistant"] = json!(assistant);
                s["state"] = json!(state);
                s["pending_interactions"] = json!(flags & 1);
                for (bit, key) in [
                    "switching",
                    "starting",
                    "local_sending",
                    "has_queued_messages",
                    "has_pending_input",
                ]
                .iter()
                .enumerate()
                {
                    s[key] = json!(flags & (2 << bit) != 0);
                }
                for any in [false, true] {
                    input["session"]["capabilities"]["rewind_any_point"] = json!(any);
                    check(&input);
                }
            }
        }
    }
}

#[test]
fn waiting_blocks_edit_but_only_a_running_turn_requires_stopping() {
    let mut count = 0;
    activity_matrix(|input| {
        let s = &input["session"];
        let assistant = s["assistant"] == true;
        let starting = s["starting"] == true;
        let switching = s["switching"] == true;
        let needs_you = s["state"] == "needs_you" || s["pending_interactions"] == 1;
        let running = needs_you || starting || s["state"] == "working";
        let reasons = [
            (!assistant && (starting || s["state"] == "offline"), "offline"),
            (switching, "switching"),
            (needs_you, "needs_you"),
            (running || s["local_sending"] == true, "working"),
            (
                s["has_queued_messages"] == true || s["has_pending_input"] == true,
                "queued",
            ),
        ];
        let reason = reasons.iter().find(|r| r.0).map(|r| r.1);
        let edit = run("eligibility", input);
        assert_eq!(edit["block_reason"], json!(reason), "{input}");
        assert_eq!(edit["can_edit_in_place"], reason.is_none());
        assert_eq!(edit["can_rewind"], reason.is_none());
        assert_eq!(edit["can_rewind_code"], reason.is_none() && !assistant);
        assert_eq!(edit["confirm_notice"].is_null(), reason.is_some());
        assert_eq!(edit["show_edit_action"], true);
        assert_eq!(edit["action_label"], "edit");
        let any = s["capabilities"]["rewind_any_point"] == true;
        let point = run("rewind_points", input);
        let allowed = if any { !switching } else { reason.is_none() };
        assert_eq!(point["can_rewind"], allowed, "{input}");
        assert_eq!(point["block_reason"].is_null(), allowed);
        assert_eq!(point["needs_stop"], any && allowed && running);
        assert_eq!(point["restores_text"], allowed);
        assert!(point["alternative"].is_null());
        count += 1;
    });
    assert_eq!(count, 1536);
}

fn access_matrix(mut check: impl FnMut(&Value)) {
    for viewer in ["full", "answer_only", "read_only", "future"] {
        for flags in 0..256 {
            let mut input = owner();
            input["viewer_role"] = json!(viewer);
            let s = &mut input["session"];
            s["state"] = json!("working");
            s["archived"] = json!(flags & 1 != 0);
            s["read_only"] = json!(flags & 2 != 0);
            s["guest"] = json!(flags & 4 != 0);
            s["capabilities"]["send"] = json!(flags & 8 == 0);
            s["capabilities"]["rewind_any_point"] = json!(flags & 16 != 0);
            s["can_fork"] = json!(flags & 32 != 0);
            input["item"]["retired_segment"] = json!(flags & 64 != 0);
            input["item"]["before_compact"] = json!(flags & 128 != 0);
            check(&input);
        }
    }
}

#[test]
fn access_precedes_boundaries_and_only_compaction_can_offer_a_branch() {
    let mut offers = 0;
    access_matrix(|input| {
        let s = &input["session"];
        let edit = run("eligibility", input);
        let point = run("rewind_points", input);
        let reason = &edit["block_reason"];
        let denied = input["viewer_role"] != "full" || s["read_only"] == true || s["capabilities"]["send"] == false;
        if s["archived"] == true {
            assert_eq!(reason, "archived");
        } else if denied {
            assert_eq!(reason, "read_only");
        } else if s["guest"] == true {
            assert_eq!(reason, "guest");
        } else if input["item"]["retired_segment"] == true {
            assert_eq!(reason, "retired_segment");
        } else if input["item"]["before_compact"] == true {
            assert_eq!(reason, "before_compact");
        } else {
            assert_eq!(reason, "working");
        }
        assert_eq!(edit["show_edit_action"], !denied && s["archived"] == false);
        assert_eq!(edit["can_rewind"], false);
        let branch = reason == "before_compact" && s["can_fork"] == true;
        assert_eq!(point["alternative"], json!(branch.then_some("branch")));
        offers += usize::from(branch);
        if reason != "working" || s["capabilities"]["rewind_any_point"] == false {
            assert_eq!(&point["block_reason"], reason);
            for key in ["can_rewind", "needs_stop", "restores_text"] {
                assert_eq!(point[key], false, "{input}");
            }
        }
    });
    assert_eq!(offers, 2);
}

#[test]
fn ownership_image_and_legacy_boundaries() {
    for (field, value) in [
        ("role", json!("assistant")),
        ("role", json!("future")),
        ("kind", json!("future")),
        ("from", json!("other")),
        ("source_kind", json!("future")),
        ("injected", json!(true)),
        ("withdrawn", json!(true)),
        ("queued", json!(true)),
        ("wake", json!(true)),
    ] {
        let mut input = owner();
        input["item"][field] = value;
        assert_eq!(run("eligibility", &input)["block_reason"], "non_user_item");
        assert_eq!(run("rewind_points", &input)["block_reason"], "not_yours");
        input["session"]["capabilities"]["rewind_any_point"] = json!(true);
        let point = run("rewind_points", &input);
        assert_eq!(point["can_rewind"], true);
        assert_eq!(point["restores_text"], false);
    }
    for assistant in [false, true] {
        for modern in [false, true] {
            for only in [false, true] {
                let mut input = owner();
                input["session"]["assistant"] = json!(assistant);
                input["session"]["capabilities"]["edit_in_place"] = json!(modern);
                input["item"]["has_images"] = json!(true);
                if only {
                    input["item"]["image_only"] = json!(true);
                    input["item"]["kind"] = json!("image");
                }
                let e = run("eligibility", &input);
                assert_eq!(e["show_edit_action"], !only);
                assert_eq!(e["can_edit_in_place"], modern && !only);
                assert_eq!(e["can_rewind"], modern || !only);
                assert_eq!(e["can_rewind_code"], !assistant && (modern || !only));
                assert_eq!(e["confirm_notice"].is_null(), only && !modern);
                let point = run("rewind_points", &input);
                assert_eq!(point["can_rewind"], e["can_rewind"]);
                assert_eq!(point["restores_text"], !only);
                if only && !modern {
                    assert_eq!(point["block_reason"], "unsupported");
                }
            }
        }
    }
    let mut input = owner();
    input["session"]["capabilities"] = json!({"rewind_any_point":true,"send":true});
    input["session"]["assistant"] = json!(false);
    // A legacy terminal heuristic may authorize a regular edit but never an any-point cut.
    assert_eq!(run("eligibility", &input)["can_rewind_code"], true);
    assert_eq!(run("rewind_points", &input)["block_reason"], "unsupported");
    input["session"]["agent"] = json!("future");
    assert_eq!(run("eligibility", &input)["block_reason"], "unsupported");
    input["session"]["driver"] = json!({"behaviors":{"rewind":true}});
    assert_eq!(run("eligibility", &input)["can_rewind"], true);
    input["session"]["capabilities"]["rewind"] = json!(false);
    assert_eq!(run("eligibility", &input)["block_reason"], "unsupported");
    input["session"]["capabilities"] = json!({"rewind":true});
    assert_eq!(run("eligibility", &input)["block_reason"], "read_only");
    input["session"]["capabilities"] = json!({"send":true,"rewind":true,"rewind_any_point":null,"edit_in_place":null});
    input["item"]["has_images"] = json!(true);
    assert_eq!(run("eligibility", &input)["block_reason"], "images_unsupported");
    input["item"]["role"] = json!("assistant");
    assert_eq!(run("rewind_points", &input)["block_reason"], "not_yours");
    input["item"] = owner()["item"].clone();
    input["session"]["capabilities"] = json!({"send":true,"rewind":true,"rewind_any_point":true});
    input["item"]["text"] = json!("\u{feff}\t \n");
    assert_eq!(run("rewind_points", &input)["restores_text"], false);
    input["session"]["session_id"] = json!("s@child");
    for op in ["eligibility", "rewind_points"] {
        assert_eq!(run(op, &input)["block_reason"], "unsupported");
    }
}

// Outside the shared corpus, Web and Apple check guest access before ownership,
// but still hide the text action for pictures without words.
#[test]
fn guest_targets_cannot_rewind_even_when_edit_as_new_is_available() {
    let mut input = owner();
    input["session"]["guest"] = json!(true);
    for (item, action) in [
        (
            json!({"id":"a","role":"assistant","kind":"text","text":"reply"}),
            "edit_as_new",
        ),
        (json!({"id":"u","role":"user","kind":"image","image_only":true}), "none"),
    ] {
        input["item"] = item;
        assert_eq!(
            run("eligibility", &input),
            json!({
                "show_edit_action":action != "none", "action_label":action, "can_edit_in_place":false,
                "can_rewind":false, "can_rewind_code":false, "block_reason":"guest", "confirm_notice":null
            })
        );
        for any in [false, true] {
            input["session"]["capabilities"]["rewind_any_point"] = json!(any);
            assert_eq!(
                run("rewind_points", &input),
                json!({
                    "can_rewind":false, "needs_stop":false, "block_reason":"guest", "alternative":null, "restores_text":false
                })
            );
        }
    }
}

fn branch_matrix(mut check: impl FnMut(&Value)) {
    for n in 0..=5 {
        let active: Vec<_> = (0..n).map(|i| json!({"id":format!("row-{i}")})).collect();
        let feed: Vec<_> = (0..n)
            .map(|i| json!({"id":format!("card-{i}"),"after_item_id":format!("row-{i}")}))
            .collect();
        for keep in 0..=n {
            for loaded in [false, true] {
                let anchor = if keep > 0 {
                    format!("row-{}", keep - 1)
                } else {
                    String::new()
                };
                let payload = json!({"branch_id":"b","group_id":"g","anchor_item_id":anchor,
                    "read_only":false,"version_index":1,"total":2,"return_version_index":2,
                    "items":[{"id":"past"}],"feed":[{"id":"old-card"}]});
                check(&json!({"active_items":active,"active_feed":feed,
                    "tail_branches":[{"branch_id":"b","group_id":"g"},{"branch_id":"a","group_id":"other"}],
                    "branch_payloads":if loaded {json!({"b":payload})} else {json!({})},
                    "selected_branch":{"group_id":"g","branch_id":"b"}}));
            }
        }
    }
}

#[test]
fn only_loaded_history_locks_the_composer_and_replaces_the_suffix() {
    let mut history = 0;
    branch_matrix(|input| {
        let view = run("branch_view", input);
        let loaded = input["branch_payloads"].get("b").is_some();
        assert_eq!(view["viewing_history"], loaded);
        assert_eq!(view["composer_read_only"], loaded);
        assert_eq!(view["banner"].is_null(), !loaded);
        let mut items: Vec<_> = input["active_items"]
            .as_array()
            .unwrap()
            .iter()
            .map(|r| &r["id"])
            .collect();
        let mut feed: Vec<_> = input["active_feed"]
            .as_array()
            .unwrap()
            .iter()
            .map(|c| &c["id"])
            .collect();
        if loaded {
            history += 1;
            let branch = &input["branch_payloads"]["b"];
            while items.last().is_some_and(|id| **id != branch["anchor_item_id"]) {
                items.pop();
                feed.pop();
            }
            items.push(&branch["items"][0]["id"]);
            feed.push(&branch["feed"][0]["id"]);
            assert!(view["tail_disclosure"].is_null());
        } else {
            assert_eq!(view["tail_disclosure"], json!({"count":2,"branch_ids":["b","a"]}));
        }
        assert_eq!(view["visible_item_ids"], json!(items));
        assert_eq!(view["visible_feed_ids"], json!(feed));
    });
    assert_eq!(history, 21);
}

fn version_matrix(mut check: impl FnMut(&Value)) {
    for total in 2..=6 {
        let mut versions: Vec<_> = (1..total)
            .map(|i| json!({"branch_id":format!("b{i}"),"version_index":i}))
            .collect();
        versions.push(json!({"current":true,"item_id":"new","version_index":total}));
        for i in 1..total {
            let id = format!("b{i}");
            let group = json!({"group_id":"g","anchor_item_id":"anchor","total":total,"current_index":total,"versions":versions});
            let prefix = json!({"group_id":"p","anchor_item_id":"","total":2,"current_index":2,
                "versions":[{"branch_id":"old-p","version_index":1},{"current":true,"version_index":2}]});
            check(
                &json!({"active_items":[{"id":"anchor","branch_group":prefix},{"id":"new","branch_group":group}],
                "active_feed":[],"tail_branches":[],"selected_branch":{"group_id":"g","branch_id":id},
                "branch_payloads":{(id.clone()):{"branch_id":id,"group_id":"g","anchor_item_id":"anchor","version_index":i,
                "replaced_item_id":"old","items":[{"id":"old","role":"user","kind":"text"}],"feed":[]}}}),
            );
        }
    }
}

fn legacy_history_matrix(mut check: impl FnMut(&Value)) {
    for stamp in [json!(null), json!(""), json!("missing time")] {
        for loaded in [false, true] {
            let group = json!({"group_id":"g","anchor_item_id":"anchor","current_index":2,"total":2,
                "versions":[{"branch_id":"b","version_index":1},{"version_index":2,"current":true,"item_id":"new"}]});
            let selection = json!({"group_id":"g","branch_id":"b"});
            check(&json!({
                "active_items":[{"id":"anchor","ts":stamp},{"id":"new","branch_group":group}],
                "active_feed":[{"id":"known","after_item_id":"anchor","at":stamp},{"id":"floating","at":stamp}],
                "selected_branch":if loaded {selection} else {Value::Null},"tail_branches":[],
                "branch_payloads":{"b":{"branch_id":"b","group_id":"g","version_index":1,"replaced_item_id":"old",
                    "items":[{"id":"old","ts":stamp,"role":"user","kind":"text"}],"feed":[{"id":"past","at":stamp}]}}
            }));
        }
    }
}

#[test]
fn legacy_time_hints_do_not_overrule_an_explicit_card_or_group_anchor() {
    legacy_history_matrix(|input| {
        let view = run("branch_view", input);
        if input["selected_branch"].is_null() {
            assert_eq!(view["visible_feed_ids"], json!(["known", "floating"]));
        } else {
            assert_eq!(view["visible_item_ids"], json!(["anchor", "old"]));
            assert_eq!(view["visible_feed_ids"], json!(["known", "past"]));
            assert_eq!(view["composer_read_only"], true);
            let mut first = input.clone();
            first["active_items"][1]["branch_group"]["anchor_item_id"] = json!("");
            first["branch_payloads"]["b"]["anchor_item_id"] = json!("anchor");
            let view = run("branch_view", &first);
            assert_eq!(view["visible_item_ids"], json!(["old"]));
            assert_eq!(view["visible_feed_ids"], json!(["past"]));
            let mut tail = input.clone();
            tail["active_items"][1].as_object_mut().unwrap().remove("branch_group");
            tail["tail_branches"] = json!([{"branch_id":"b","group_id":"g","anchor_item_id":"anchor"}]);
            assert_eq!(run("branch_view", &tail)["visible_item_ids"], json!(["anchor", "old"]));
            tail["tail_branches"] = json!([]);
            tail["branch_payloads"]["b"]["superseded_by_item_id"] = json!("new");
            assert_eq!(run("branch_view", &tail)["visible_item_ids"], json!(["anchor", "old"]));
        }
    });
}

#[test]
fn switching_versions_preserves_outer_controls_and_uses_the_visible_row() {
    let mut views = 0;
    version_matrix(|input| {
        let view = run("branch_view", input);
        let total = input["active_items"][1]["branch_group"]["total"].as_u64().unwrap();
        let selected = input["selected_branch"]["branch_id"].as_str().unwrap();
        let index = input["branch_payloads"][selected]["version_index"].as_u64().unwrap();
        assert_eq!(view["visible_item_ids"], json!(["anchor", "old"]));
        assert_eq!(
            view["banner"],
            json!({"version_index":index,"total":total,"return_version_index":total})
        );
        assert_eq!(
            view["switchers"],
            json!({
                "anchor":{"group_id":"p","current_index":2,"total":2,"can_prev":true,"can_next":false},
                "old":{"group_id":"g","current_index":index,"total":total,"can_prev":index>1,"can_next":true}
            })
        );
        views += 1;
    });
    assert_eq!(views, 15);
}

#[test]
fn group_relative_versions_folded_anchors_and_unanchored_feed() {
    let mut input = json!({
        "active_items":[{"id":"fold","fold":{"through_id":"a#2"},"ts":"2027-01-01T00:01:00Z"},
            {"id":"extra"}, {"id":"new","branch_group":{"group_id":"g","anchor_item_id":"a#2","current_index":3,"total":3,
                "versions":[{"branch_id":"one","version_index":1},{"branch_id":"b","version_index":2},{"current":true,"version_index":3}]}}],
        "active_feed":[{"id":"before","at":"2027-01-01T01:01:00+01:00"}, {"id":"late","at":"2027-01-01T00:02:00Z"},
            {"id":"other","after_item_id":"new","at":"2026-12-31T23:59:59Z"}],
        "tail_branches":[], "selected_branch":{"group_id":"g","branch_id":"b"},
        "branch_payloads":{"b":{"branch_id":"b","group_id":"old","anchor_item_id":"","version_index":1,
            "replaced_item_id":"original#0","items":[{"id":"original#1"}],"feed":null}}
    });
    let view = run("branch_view", &input);
    assert_eq!(
        view["banner"],
        json!({"version_index":2,"total":3,"return_version_index":3})
    );
    assert_eq!(view["visible_item_ids"], json!(["fold", "original#1"]));
    assert_eq!(view["visible_feed_ids"], json!(["before"]));
    assert_eq!(
        view["switchers"],
        json!({"original#1":{
        "current_index":2,"total":3,"group_id":"g","can_next":true,"can_prev":true}})
    );
    input["branch_payloads"]["b"]["feed"] = json!([{"id":"before"},{"id":"other"},{"id":"other"}]);
    assert_eq!(
        run("branch_view", &input)["visible_feed_ids"],
        json!(["before", "other"])
    );
    input["active_items"] = json!([]);
    let standalone = run("branch_view", &input);
    assert_eq!(standalone["composer_read_only"], true);
    assert_eq!(standalone["banner"], Value::Null);
    assert_eq!(standalone["switchers"], json!({}));
}

#[test]
fn active_feed_cannot_attach_to_the_loaded_suffix() {
    let mut input = json!({"active_items":[{"id":"cut"},{"id":"later"}],
        "active_feed":[{"id":"keep","after_item_id":"cut"},{"id":"exclude","after_item_id":"old"}],
        "tail_branches":[],"selected_branch":{"branch_id":"b","group_id":"g"},
        "branch_payloads":{"b":{"branch_id":"b","anchor_item_id":"cut","version_index":1,
            "items":[{"id":"old"}],"feed":[{"id":"keep"},{"id":"snapshot"}]}}});
    let view = run("branch_view", &input);
    assert_eq!(view["visible_item_ids"], json!(["cut", "old"]));
    assert_eq!(view["visible_feed_ids"], json!(["keep", "snapshot"]));
    input["branch_payloads"]["b"]["items"][0]["id"] = json!("cut");
    let request = json!({"operation":"branch_view","input":input});
    assert!(project_json(&request.to_string()).is_err());
}

#[test]
fn malformed_branch_identities_and_indices_do_not_project() {
    let mut check = 0;
    version_matrix(|input| {
        for (path, value) in [
            ("/active_items/0/id", json!("new")),
            ("/active_items/1/branch_group/group_id", json!("")),
            ("/active_items/1/branch_group/current_index", json!(7)),
            ("/active_items/1/branch_group/versions/1/version_index", json!(1)),
            ("/active_items/1/branch_group/versions/0/version_index", json!(0)),
            ("/selected_branch/branch_id", json!("")),
            ("/tail_branches", json!([{"branch_id":"a"},{"branch_id":"a"}])),
            ("/active_feed", json!([["c"]])),
        ] {
            let mut changed = input.clone();
            if path == "/active_items/0/id" {
                changed["selected_branch"] = Value::Null;
            }
            *changed.pointer_mut(path).unwrap() = value;
            let request = json!({"operation":"branch_view", "input":changed});
            assert!(project_json(&request.to_string()).is_err(), "{path}: {request}");
            check += 1;
        }
    });
    assert_eq!(check, 120);
}

#[test]
fn reject_positional_records_malformed_words_duplicate_fields_and_ambiguous_payloads() {
    let mut input = owner();
    input["session"]["future_field"] = json!({"extra":true});
    input["item"]["other"] = json!("extra");
    assert_eq!(run("eligibility", &input)["can_edit_in_place"], true);
    let good = json!({"operation":"eligibility", "input":input});
    let mut bad = vec![
        json!(["eligibility", input]),
        json!({"operation":{"eligibility":null},"input":input}),
        json!({"operation":"unknown","input":input}),
        json!({"operation":"branch_view","input":input}),
        json!({"operation":"eligibility","input":input,"expected":{}}),
        json!({"operation":"eligibility","input":["full", input["session"], input["item"]]}),
    ];
    for (path, value) in [
        ("/input/viewer_role", json!({"full":null})),
        ("/input/session", json!(["s", true])),
        ("/input/session/capabilities", json!([true, true])),
        ("/input/session/capabilities/send", json!("true")),
        ("/input/session/state", json!(["idle"])),
        ("/input/session/session_id", json!("  ")),
        ("/input/item", json!([])),
        ("/input/item/role", json!({"user":null})),
        ("/input/item/kind", json!({"text":null})),
        ("/input/item/id", json!("")),
    ] {
        let mut request = good.clone();
        *request.pointer_mut(path).unwrap() = value;
        bad.push(request);
    }
    for request in bad {
        assert_eq!(
            project_json(&request.to_string()),
            Err("rewind_edit: invalid input"),
            "{request}"
        );
    }
    let ok = good.to_string();
    let payload = r#"{"branch_id":"b","anchor_item_id":"","version_index":1}"#;
    for raw in [
        ok.replace("\"full\"", "\"read_only\",\"viewer_role\":\"full\""),
        ok.replace("\"send\":true", "\"send\":false,\"send\":true"),
        format!(
            r#"{{"operation":"branch_view","input":{{"active_items":[],"active_feed":[],"tail_branches":[],"branch_payloads":{{"b":{payload},"b":{payload}}}}}}}"#
        ),
        format!(
            r#"{{"operation":"branch_view","input":{{"active_items":[],"active_feed":[],"tail_branches":[],"branch_payloads":{{"a":{payload}}}}}}}"#
        ),
    ] {
        assert!(project_json(&raw).is_err(), "{raw}");
    }
}

#[test]
#[ignore = "local differential with Node.js 24 and installed Web dependencies"]
fn differential_against_web_and_harmony() {
    let mut requests: Vec<_> = corpus().into_iter().map(|(_, request, _)| request).collect();
    let mut decisions = |input: &Value| {
        for operation in ["eligibility", "rewind_points"] {
            requests.push(json!({"operation":operation,"input":input}));
        }
    };
    activity_matrix(&mut decisions);
    access_matrix(&mut decisions);
    branch_matrix(|input| requests.push(json!({"operation":"branch_view","input":input})));
    version_matrix(|input| requests.push(json!({"operation":"branch_view","input":input})));
    legacy_history_matrix(|input| requests.push(json!({"operation":"branch_view","input":input})));
    assert_eq!(requests.len(), 70 + 2 * (1536 + 1024) + 42 + 15 + 6);
    // Hand only the inputs to the optional Kotlin differential, not any reader's results.
    if let Some(path) = std::env::var_os("PERSONA_REWIND_TRACE") {
        let mut trace = std::fs::File::create_new(path).unwrap();
        serde_json::to_writer(&mut trace, &requests).unwrap();
    }
    let mut child = Command::new("node")
        .arg("../../tests/rewind_edit_differential.mjs")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    child
        .stdin
        .take()
        .unwrap()
        .write_all(&serde_json::to_vec(&requests).unwrap())
        .unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success());
    let readers: Value = serde_json::from_slice(&output.stdout).unwrap();
    for name in ["web", "harmony"] {
        assert_eq!(readers[name].as_array().unwrap().len(), requests.len());
    }
    for (i, request) in requests.iter().enumerate() {
        let actual = project(request);
        for name in ["web", "harmony"] {
            assert_eq!(actual, readers[name][i], "{name} #{i}: {request}");
        }
    }
    println!(
        "Web and HarmonyOS: 70 fixtures + {} bounded projections each, zero differences",
        requests.len() - 70
    );
}
