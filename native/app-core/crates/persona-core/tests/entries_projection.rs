//! No expected data crosses the projection boundary. The ordered manifest is shared with the three host readers,
//! outside the directory scanned for top-level Android fixtures. `tray/cases.json` specifies only the web tray.

use std::collections::HashSet;
use std::fs;
use std::path::Path;

use persona_core::entries::{Input, project};
use serde_json::{Value, json};

fn read(file: &str) -> Value {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../../spec/fixtures/entries");
    serde_json::from_slice(&fs::read(dir.join(file)).unwrap()).unwrap()
}

fn result(input: &Value) -> Result<Value, String> {
    let snapshot: Input = serde_json::from_value(input.clone()).map_err(|e| e.to_string())?;
    Ok(serde_json::to_value(project(&snapshot)?).unwrap())
}

fn case(name: &str) -> Value {
    suite_case("cases.json", name)
}

fn suite_case(file: &str, name: &str) -> Value {
    read(file)["cases"]
        .as_array()
        .unwrap()
        .iter()
        .find(|c| c["name"] == name)
        .unwrap()
        .clone()
}

fn assert_unique(actual: &Value) {
    for lists in [Some(actual), actual.get("android")].into_iter().flatten() {
        let mut keys = HashSet::new();
        for source in [
            &lists["needs_you"],
            &lists["running"],
            &actual["shelved"],
            &actual["finished"],
        ] {
            for key in source.as_array().into_iter().flatten() {
                assert!(keys.insert(key.as_str().unwrap()), "duplicate {key} in {actual}");
            }
        }
    }
    let mut listed = HashSet::new();
    for (name, entry) in actual["tray"].as_object().unwrap() {
        let rows: Vec<_> = entry["rows"].as_array().into_iter().flatten().collect();
        let keys: HashSet<_> = rows
            .iter()
            .copied()
            .chain(entry["shelved"].as_array().into_iter().flatten())
            .map(|r| r["key"].as_str().unwrap())
            .inspect(|key| assert!(listed.insert(*key), "duplicate tray row {key}"))
            .collect();
        let mut groups = HashSet::new();
        for row in rows {
            let root = row.get("root").unwrap_or(&row["key"]).as_str().unwrap();
            assert!(keys.contains(root), "unknown root {root}");
            if row["uncounted"] != true && (name != "finished" || row["fresh"] == true) {
                groups.insert(root);
            }
        }
        assert_eq!(entry["n"], groups.len(), "{name}: {entry}");
    }
}

#[test]
fn exact_manifest_and_complete_entries() {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/entries_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 2);
    let mut names = HashSet::new();
    for (file, count) in [("cases.json", 64), ("tray/cases.json", 13)] {
        let doc = read(file);
        assert_eq!(doc["version"], 1);
        let cases = doc["cases"].as_array().unwrap();
        assert_eq!(cases.len(), count);
        assert_eq!(
            manifest[file],
            Value::Array(cases.iter().map(|c| c["name"].clone()).collect())
        );
        for c in cases {
            let name = c["name"].as_str().unwrap();
            assert!(names.insert(name.to_owned()), "duplicate case {name}");
            let actual = result(&c["input"]).unwrap_or_else(|e| panic!("{name}: {e}"));
            assert_unique(&actual);
            let got = if file == "tray/cases.json" {
                json!({ "tray": actual["tray"] })
            } else {
                actual
            };
            assert_eq!(got, c["expected"], "{file}/{name}");
        }
    }
    assert_eq!(names.len(), 77);
}

/// Exhaustive finite model, independent of the projection's status, time and bucket helpers. The tray
/// first distinguishes resumed turns from stopped ones. Only an acceptance that still stands can close
/// a stopped task. Seen controls freshness, not membership; stale background metadata cannot reopen it.
#[test]
fn bounded_acceptance_precedence_and_age_windows() {
    const REVIEW: &str = "2026-11-10T09:00:00Z";
    let clocks = [
        // now, still within the review day, inactive for at least 48 hours
        ("2026-11-11T08:59:59.999Z", true, false),
        ("2026-11-11T09:00:00Z", false, false),
        ("2026-11-11T09:00:00.001Z", false, false),
        ("2026-11-12T08:59:59.999Z", false, false),
        ("2026-11-12T09:00:00Z", false, true),
        ("2026-11-12T09:00:00.001Z", false, true),
    ];
    let receipts = [
        (None, true),
        (Some("2026-11-10T08:59:59.999Z"), true),
        (Some(REVIEW), false),
        (Some("2026-11-10T09:00:00.001Z"), false),
    ];
    let mut checked = 0;
    for (state, verdict, accepted) in [
        ("accepted", "accepted", true),
        ("accepted", "rework", false),
        ("rework", "accepted", false),
        ("rework", "rework", false),
    ] {
        for (turn, resumed) in [("idle", false), ("unread", false), ("working", true), ("waiting", true)] {
            for flags in 0..8 {
                let live = flags & 1 != 0;
                let background_working = flags & 2 != 0;
                let residual_count = flags & 4 != 0;
                let mut input = json!({
                    "main": "main", "conversation": "main", "feed": [], "plans": {}, "interactions": [],
                    "todos": [{"id":"t", "title":"Check the result", "origin":"main",
                        "created_at":"2026-11-08T06:00:00Z", "updated_at":"2026-11-10T08:00:00Z",
                        "agents":[{"machine_id":"m", "session_id":"s"}],
                        "supervision":{"state":state, "supervisor":"main", "reviews":[
                            {"verdict":"accepted", "at":"2026-11-10T07:00:00Z"},
                            {"verdict":verdict, "at":REVIEW}]}}],
                    "sessions":[{"machine_id":"m", "session_id":"s", "state":turn,
                        "updated_at":"2026-11-10T08:00:00Z"}]
                });
                if turn == "waiting" {
                    input["sessions"][0]["state"] = json!("idle");
                    input["sessions"][0]["work"] = json!({"phase":"blocked", "on":"external"});
                }
                if background_working {
                    input["sessions"][0]["background_working"] = json!(true);
                }
                if residual_count {
                    input["sessions"][0]["background_tasks_count"] = json!(2);
                }
                if live {
                    input["todos"][0]["delivery"] = json!({"state":"live", "at":"2026-11-10T08:30:00Z"});
                }
                for (seen, fresh) in receipts {
                    input["todos"][0]["seen_at"] = json!(seen);
                    for (now, in_day, inactive) in clocks {
                        input["now"] = json!(now);
                        let got = result(&input).unwrap();
                        let closed = accepted && !resumed;
                        let finished = closed && in_day;
                        let shelved = !accepted && inactive && turn == "idle" && !live && !background_working;
                        let running = !closed && !shelved;
                        for (list, visible) in [
                            ("running", running),
                            ("shelved", shelved),
                            ("finished", finished),
                            ("finished_new", finished && fresh),
                        ] {
                            let want = if visible { json!(["task:t"]) } else { json!([]) };
                            assert_eq!(got.get(list).unwrap_or(&json!([])), &want, "{list}: {input}");
                        }
                        assert_eq!(got["needs_you"], json!([]), "{input}");
                        assert_eq!(got["tray"]["running"]["n"], usize::from(running), "{input}");
                        assert_eq!(got["tray"]["finished"]["n"], usize::from(finished && fresh), "{input}");
                        let activity = &got["activity"]["task:t"];
                        assert_eq!(
                            activity.is_object(),
                            running && (background_working || residual_count),
                            "{input}"
                        );
                        if activity.is_object() {
                            assert_eq!(activity["tasks"], if residual_count { 2 } else { 0 }, "{input}");
                        }
                        assert_unique(&got);
                        checked += 1;
                    }
                }
            }
        }
    }
    assert_eq!(checked, 3_072);
}

/// The raw state settles the old interruption. Only a matching hold still parks the row. Keep an
/// older working task alongside it: a supervised interruption changes rank even when both stay open.
#[test]
fn bounded_park_interruption_and_rank() {
    let mut base = suite_case(
        "tray/cases.json",
        "a_park_state_without_a_hold_suppresses_old_interruptions",
    )["input"]
        .clone();
    for key in ["todos", "sessions"] {
        base[key].as_array_mut().unwrap().remove(1);
    }
    // Exercise the bare turn error too, without the retry metadata in the shared tray.
    base["sessions"][0].as_object_mut().unwrap().remove("work");
    let mut checked = 0;
    for supervisor in [None, Some(""), Some("main")] {
        for flags in 0..32 {
            let raw_park = flags & 1 != 0;
            let hold = flags & 2 != 0;
            let error = flags & 4 != 0;
            let working = flags & 8 != 0;
            let stale = flags & 16 != 0;
            let mut input = base.clone();
            let sup = &mut input["todos"][0]["supervision"];
            sup["state"] = json!(if raw_park { "parked" } else { "rework" });
            if let Some(id) = supervisor {
                sup["supervisor"] = json!(id);
            }
            if hold {
                sup["parked"] = json!({"reason":"Waiting for a reply"});
            }
            if !error {
                input["sessions"][0].as_object_mut().unwrap().remove("turn_error");
            }
            if working {
                input["sessions"][0]["state"] = json!("working");
            }
            if stale {
                input["now"] = json!("2026-11-12T08:00:00Z");
            }
            let interrupted = error && !working && !raw_park;
            let owner = interrupted && supervisor.unwrap_or_default().is_empty();
            let parked = raw_park && hold && !working;
            let shelved = stale && !working && !interrupted && !parked;
            let got = result(&input).unwrap();
            assert_eq!(
                got["needs_you"],
                if owner { json!(["task:own"]) } else { json!([]) },
                "{input}"
            );
            assert_eq!(
                got["shelved"],
                if shelved { json!(["task:own"]) } else { json!([]) },
                "{input}"
            );
            let running = if owner || parked || shelved {
                vec!["task:active"]
            } else if interrupted || working {
                vec!["task:own", "task:active"]
            } else {
                vec!["task:active", "task:own"]
            };
            let tray = &got["tray"];
            assert_eq!(tray["parked"]["n"], usize::from(parked), "{input}");
            assert_eq!(tray["running"]["n"], running.len(), "{input}");
            let keys: Vec<_> = tray["running"]["rows"]
                .as_array()
                .unwrap()
                .iter()
                .map(|r| &r["key"])
                .collect();
            assert_eq!(keys, running, "{input}");
            assert_unique(&got);
            checked += 1;
        }
    }
    assert_eq!(checked, 96);
}

#[test]
fn an_active_agent_overrides_a_park_unless_delivery_settled_the_turn() {
    let base = &case("residual_counts_do_not_override_shelving_or_parking")["input"];
    for state in ["idle", "unread", "working"] {
        for flags in 0..16 {
            let hold = flags & 1 != 0;
            let background = flags & 2 != 0;
            let live = flags & 4 != 0;
            let count = flags & 8 != 0;
            let mut input = base.clone();
            if !hold {
                // The state string alone is not a hold in either tray reader.
                input["todos"][1]["supervision"]
                    .as_object_mut()
                    .unwrap()
                    .remove("parked");
            }
            if live {
                input["todos"][1]["delivery"] = json!({"state":"live", "at":"2026-11-12T08:30:00Z"});
            }
            input["sessions"][1]["state"] = json!(state);
            input["sessions"][1]["background_working"] = json!(background);
            input["sessions"][1]["background_tasks_count"] = json!(u8::from(count));
            let got = result(&input).unwrap();
            let parked = hold && state != "working" && (!background || live);
            assert_eq!(got["tray"]["parked"]["n"], usize::from(parked), "{input}");
            assert_eq!(got["tray"]["running"]["n"], usize::from(!parked), "{input}");
            assert_eq!(got["shelved"], json!(["task:stale"]), "{input}");
            assert_eq!(
                got["activity"]["task:park"].is_object(),
                !parked && (count || background),
                "{input}"
            );
            assert_unique(&got);
        }
    }
}

/// Two independent dimensions: who needs attention and whether a turn is running. A manager view
/// already includes its children. Without one, a child asking wins, but child work cannot override an
/// unread reply or a parent waiting for the user's reply. A parked or accepted task tests both edges.
#[test]
fn bounded_folded_child_precedence() {
    let base = &case("folded_child_keeps_a_parked_task_in_progress_once")["input"];
    let mut checked = 0;
    for parent in ["idle", "unread", "working", "needs_you", "offline"] {
        for (view, authoritative) in [
            (Value::Null, None),
            (json!({"phase":"idle", "rank":40}), Some("idle")),
            (json!({"phase":"working", "rank":30}), Some("working")),
            (json!({"phase":"needs_you", "rank":10}), Some("needs_you")),
            (
                json!({"phase":"done", "reason":{"kind":"unseen"}, "rank":20}),
                Some("unread"),
            ),
        ] {
            for flags in 0..16 {
                let accepted = flags & 1 != 0;
                let awaits = flags & 2 != 0;
                let asking = flags & 4 != 0;
                let working = flags & 8 != 0;
                let mut input = base.clone();
                input["sessions"].as_array_mut().unwrap().truncate(1);
                let lead = &mut input["sessions"][0];
                lead["state"] = json!(parent);
                lead["view"] = view.clone();
                lead["awaits_reply"] = json!(awaits);
                lead["children"] = json!({"working": u8::from(working), "needs_you": u8::from(asking)});
                // Keep the old subagent total even with no child working. A display count is not a turn.
                if accepted {
                    input["todos"][0]["supervision"] = json!({"supervisor":"main", "state":"accepted",
                        "reviews":[{"verdict":"accepted", "at":"2026-11-10T09:00:00Z"}]});
                }
                let got = result(&input).unwrap();
                let needs = authoritative.map_or(asking || parent == "needs_you", |s| s == "needs_you");
                let can_resume = parent == "offline" || (parent == "idle" && !awaits);
                let runs =
                    !needs && authoritative.map_or(parent == "working" || (working && can_resume), |s| s == "working");
                let resting = !needs && !runs;
                assert_eq!(
                    got["needs_you"].as_array().unwrap().len(),
                    usize::from(needs),
                    "{input}"
                );
                for (list, present) in [
                    ("running", runs),
                    ("parked", resting && !accepted),
                    ("finished", resting && accepted),
                ] {
                    assert_eq!(got["tray"][list]["n"], usize::from(present), "{list}: {input}");
                }
                assert_unique(&got);
                checked += 1;
            }
        }
    }
    assert_eq!(checked, 400);
}

#[test]
fn a_summary_flag_is_not_a_wait_and_a_supervised_interruption_is_not_acceptance() {
    let base = &case("folded_child_keeps_a_parked_task_in_progress_once")["input"];
    for flags in 0..32 {
        let accepted = flags & 1 != 0;
        let child = flags & 2 != 0;
        let summary_wait = flags & 4 != 0;
        let external = flags & 8 != 0;
        let interrupted = flags & 16 != 0;
        let mut input = base.clone();
        input["sessions"].as_array_mut().unwrap().truncate(1);
        let lead = &mut input["sessions"][0];
        lead["waiting"] = json!(summary_wait);
        lead["children"]["working"] = json!(u8::from(child));
        if external {
            lead["work"] = json!({"phase":"blocked", "on":"external"});
        }
        if interrupted {
            lead["turn_error"] = json!("Turn interrupted");
            lead["turn_error_kind"] = json!("unrecoverable");
        }
        if accepted {
            input["todos"][0]["supervision"] = json!({"supervisor":"main", "state":"accepted",
                "reviews":[{"verdict":"accepted", "at":"2026-11-10T09:00:00Z"}]});
        }
        let got = result(&input).unwrap();
        let running = if interrupted { accepted } else { child || external };
        assert_eq!(got["needs_you"], json!([]), "{input}");
        assert_eq!(got["tray"]["running"]["n"], usize::from(running), "{input}");
        assert_eq!(
            got["tray"]["parked"]["n"],
            usize::from(!accepted && !running),
            "{input}"
        );
        assert_eq!(
            got["tray"]["finished"]["n"],
            usize::from(accepted && !running),
            "{input}"
        );
        assert_unique(&got);
    }
}

#[test]
fn a_blocked_replacement_only_covers_an_interruption_when_not_folded_into_work() {
    let case = suite_case("tray/cases.json", "a_working_child_is_not_a_waiting_replacement");
    for flags in 0..16 {
        let child = flags & 1 != 0;
        let blocked = flags & 2 != 0;
        let other_working = flags & 4 != 0;
        let supervised = flags & 8 != 0;
        let mut input = case["input"].clone();
        if !supervised {
            input["todos"][0].as_object_mut().unwrap().remove("supervision");
        }
        if !child {
            input["sessions"][0].as_object_mut().unwrap().remove("children");
        }
        if !blocked {
            input["sessions"][0].as_object_mut().unwrap().remove("work");
        }
        if other_working {
            input["sessions"][1]["state"] = json!("working");
        }
        let got = result(&input).unwrap();
        let interrupted = !other_working && (child || !blocked);
        let owner = interrupted && !supervised;
        assert_eq!(
            got["needs_you"],
            if owner { json!(["task:draft"]) } else { json!([]) },
            "{input}"
        );
        let running = if owner {
            json!(["task:active"])
        } else if interrupted || other_working {
            json!(["task:draft", "task:active"])
        } else {
            json!(["task:active", "task:draft"])
        };
        assert_eq!(got["running"], running, "{input}");
        assert_unique(&got);
    }
}

#[test]
fn a_fold_under_a_different_machine_keeps_the_run_pending_but_not_the_card_time() {
    let mut base = case("task_agent_question_only_in_needs_you")["input"].clone();
    let mut second = base["todos"][0].clone();
    second["id"] = json!("second");
    second["agents"][0]["session_id"] = json!("other");
    base["todos"].as_array_mut().unwrap().push(second);
    let mut later = base["interactions"][0].clone();
    later["id"] = json!("later");
    later["session_id"] = json!("other");
    later["created_at"] = json!("2026-11-10T08:59:00Z");
    base["interactions"].as_array_mut().unwrap().push(later);
    base["sessions"][0]["state"] = json!("idle");
    base["sessions"][0]["status"] = json!("idle");
    base["sessions"][0]
        .as_object_mut()
        .unwrap()
        .remove("pending_interactions");
    base["interactions"][0]["folded_under"] = base["conversation"].clone();
    for parent in ["local", "remote"] {
        for (listed, supplied) in [
            (true, None),
            (false, None),
            (false, Some("local")),
            (true, Some("remote")),
        ] {
            let mut input = base.clone();
            input["interactions"][0]["folded_under_machine_id"] = json!(parent);
            if listed {
                let row = json!({"session_id":input["conversation"], "machine_id":"local", "assistant":true,
                    "state":"idle", "updated_at":input["now"]});
                input["sessions"].as_array_mut().unwrap().push(row);
            }
            if let Some(machine) = supplied {
                input["conversation_machine"] = json!(machine);
            }
            // The manager needs a known machine to identify the conversation. A card routed to
            // another parent still leaves this task waiting, but behind the row with its own card.
            let first = supplied.or(listed.then_some("local")) == Some(parent);
            let got = result(&input).unwrap();
            let order = if first {
                json!(["task:t-ask", "task:second"])
            } else {
                json!(["task:second", "task:t-ask"])
            };
            assert_eq!(got["needs_you"], order, "{input}");
            assert_unique(&got);
        }
    }
}

#[test]
fn a_manager_dock_only_folds_into_a_listed_parent() {
    let base = &case("folded_child_keeps_a_parked_task_in_progress_once")["input"];
    for listed in [false, true] {
        for subagent in [false, true] {
            let mut input = base.clone();
            input["sessions"][1]["is_subagent"] = json!(subagent);
            if !listed {
                input["sessions"].as_array_mut().unwrap().remove(0);
            }
            // Go foldRows uses the session page, not the set of assigned Agents. A task link
            // alone does not prove the row that would carry this work was loaded.
            let got = result(&input).unwrap();
            let shown = listed || !subagent;
            assert_eq!(got["tray"]["running"]["n"], usize::from(shown), "{input}");
            if shown {
                let key = if listed { "task:draft" } else { "agent:other/helper" };
                assert_eq!(got["tray"]["running"]["rows"][0]["key"], key);
            }
            assert_unique(&got);
        }
    }
}

#[test]
fn folded_child_cards_keep_one_home_with_or_without_the_child_row() {
    let base = &case("folded_child_keeps_a_parked_task_in_progress_once")["input"];
    for flags in 0..32 {
        let bound = flags & 1 != 0;
        let held = flags & 2 != 0;
        let listed = flags & 4 != 0;
        let cross_machine = flags & 8 != 0;
        let reversed = flags & 16 != 0;
        let mut input = base.clone();
        if !bound {
            input["todos"] = json!([]);
        }
        let home = if bound { "task:draft" } else { "agent:m/lead" };
        input["sessions"][0]["children"] = json!({"total":1, "needs_you":1});
        input["sessions"][0]["running_subagents"] = json!(0);
        let child = &mut input["sessions"][1];
        child["state"] = json!("needs_you");
        if !cross_machine {
            child["machine_id"] = json!("m");
            child.as_object_mut().unwrap().remove("folded_under_machine_id");
        }
        input["interactions"] = json!([{
            "id":"card", "kind":"permission", "created_at":"2026-11-10T09:30:00Z", "delegating":held,
            "machine_id":child["machine_id"], "session_id":"helper", "folded_under":"lead",
            "folded_under_machine_id":child["folded_under_machine_id"]
        }]);
        let rows = input["sessions"].as_array_mut().unwrap();
        if !listed {
            rows.truncate(1);
        } else if reversed {
            rows.reverse();
        }
        let got = result(&input).unwrap();
        assert_eq!(
            got["needs_you"],
            if held { json!([]) } else { json!([home]) },
            "{input}"
        );
        assert_eq!(got["running"], if held { json!([home]) } else { json!([]) }, "{input}");
        assert_eq!(got["tray"]["running"]["n"], usize::from(held), "{input}");
        assert_unique(&got);
    }
}

#[test]
fn a_counted_child_view_keeps_its_request_and_needs_no_legacy_state() {
    let mut input = case("folded_child_keeps_a_parked_task_in_progress_once")["input"].clone();
    let child = &mut input["sessions"][1];
    child.as_object_mut().unwrap().remove("state");
    child.as_object_mut().unwrap().remove("status");
    assert!(result(&input).is_err());
    input["sessions"][1]["view"] = json!({"phase":"needs_you", "rank":10, "counted":true});
    let got = result(&input).unwrap();
    assert_eq!(got["needs_you"], json!(["agent:other/helper"]));
    assert_eq!(got["running"], json!(["task:draft"]));
    assert_unique(&got);
    input["sessions"][1]["view"]["counted"] = json!(false);
    assert_eq!(result(&input).unwrap()["needs_you"], json!([]));
}

#[test]
fn an_unseen_turn_changes_triage_but_does_not_close_the_task() {
    // Go tray.bucket, web todoBucket and Apple TodoTriageLogic.bucket all choose open before Finished.
    // Removing the receipt changes Check and close to finished_unseen, not the conversation's rows.
    let c = case("finished_lists_the_last_day_seen_or_not");
    let mut input = c["input"].clone();
    let t = input["todos"]
        .as_array_mut()
        .unwrap()
        .iter_mut()
        .find(|t| t["id"] == "t-read")
        .unwrap();
    assert!(t.as_object_mut().unwrap().remove("seen_at").is_some());
    assert_eq!(result(&input).unwrap(), c["expected"]);
}

#[test]
fn wrong_order_platform_review_activity_count_and_extra_fields_are_not_equal() {
    for (name, pointer, wrong) in [
        (
            "supervisor_review_with_open_pr",
            "/android/running",
            json!(["task:t-overdue-pr", "task:t-review-pr"]),
        ),
        ("supervisor_review_with_open_pr", "/web_review", json!([])),
        ("supervisor_review_with_open_pr", "/tray/review/n", json!(1)),
        (
            "workflow_summary_in_progress_keeps_phase_and_progress",
            "/activity/task:activity-task/progress",
            json!("5/6"),
        ),
        (
            "external_wait_without_background_keeps_clock",
            "/activity/task:activity-task",
            json!({}),
        ),
        (
            "finished_lists_the_last_day_seen_or_not",
            "/tray/finished/rows/0/fresh",
            json!(false),
        ),
    ] {
        let c = case(name);
        let actual = result(&c["input"]).unwrap();
        let mut expected = c["expected"].clone();
        assert_eq!(actual, expected);
        *expected.pointer_mut(pointer).unwrap() = wrong;
        assert_ne!(actual, expected, "{name}: {pointer}");
        let mut extra = c["expected"].clone();
        extra["other"] = json!([]);
        assert_ne!(actual, extra);
    }
}

#[test]
fn rejects_missing_time_wrong_types_and_ambiguous_snapshots() {
    let input = &case("shared_agent_asks_under_its_tied_task")["input"];
    for key in [
        "now",
        "main",
        "conversation",
        "sessions",
        "todos",
        "interactions",
        "feed",
        "plans",
    ] {
        let mut invalid = input.clone();
        invalid.as_object_mut().unwrap().remove(key);
        assert!(result(&invalid).is_err(), "missing {key}");
    }
    for (pointer, wrong) in [
        ("/now", json!(0)),
        ("/now", json!("2026-02-29T12:00:00Z")),
        ("/now", json!("2026-01-01T11:00:00+25:00")),
        ("/now", json!("not a date")),
        ("/conversation", json!("  ")),
        ("/todos/1/id", input["todos"][0]["id"].clone()),
        ("/todos/0/agents/0/machine_id", json!("")),
        ("/sessions/0/state", json!(1)),
        ("/sessions/0/session_id", json!("")),
        ("/sessions/0/updated_at", json!("never")),
        ("/sessions/0/todo", json!(false)),
        ("/interactions/0/created_at", json!(false)),
        ("/plans", json!([])),
        ("/feed", json!({})),
        ("/sessions", json!([input["sessions"][0], input["sessions"][0]])),
    ] {
        let mut invalid = input.clone();
        *invalid.pointer_mut(pointer).unwrap() = wrong;
        assert!(result(&invalid).is_err(), "invalid {pointer}");
    }
    let mut progress = input.clone();
    progress["todos"][0]["supervision"] = json!({"progress":{"at":"invalid"}});
    assert!(result(&progress).is_err());
    let mut parked = input.clone();
    parked["todos"][0]["supervision"] = json!({"state":"parked", "parked":true});
    assert!(result(&parked).is_err());
    for policy in [
        json!("local"),
        json!(["local", 7]),
        json!([null]),
        json!([""]),
        json!(["  "]),
    ] {
        let mut invalid = input.clone();
        invalid["excluded_cross_chat_spaces"] = policy;
        assert!(result(&invalid).is_err());
    }
    let mut injected = input.clone();
    injected["expected"] = json!({});
    assert!(result(&injected).is_err());
    assert!(serde_json::from_str::<Input>("not JSON").is_err());
}

#[test]
fn caller_time_controls_inclusive_review_shelving_and_exclusive_finished_boundaries() {
    let mut review = case("supervisor_review_in_progress")["input"].clone();
    review["now"] = json!("2026-11-10T10:00:00.999999999+01:00");
    assert_eq!(result(&review).unwrap()["needs_you"], json!([]));
    review["now"] = json!("2026-11-10T09:00:01Z");
    assert_eq!(result(&review).unwrap()["needs_you"], json!(["task:t-almost"]));
    let mut stale = case("stale_task_folded_not_counted")["input"].clone();
    stale["now"] = json!("2026-11-12T08:00:00Z");
    assert_eq!(
        result(&stale).unwrap()["shelved"],
        json!(["task:t-stopped", "task:t-stale"])
    );
    let mut finished = case("finished_tasks_in_neither")["input"].clone();
    finished["now"] = json!("2026-11-11T08:00:00Z");
    let got = result(&finished).unwrap();
    assert!(got.get("finished").is_none());
    assert_eq!(got["tray"]["finished"], json!({"n":0}));
}

#[test]
fn single_home_survives_every_binding_subset_tie_and_inventory_order() {
    let base = &case("shared_agent_asks_under_its_tied_task")["input"];
    for mask in 0..8 {
        for tie in [None, Some(0), Some(1), Some(2)] {
            for reverse in [false, true] {
                let mut input = base.clone();
                let bound = |i: usize| mask & (1 << i) != 0;
                let expected = match tie.filter(|&i| bound(i)).or_else(|| (0..3).find(|&i| bound(i))) {
                    Some(i) => json!([format!("task:{}", base["todos"][i]["id"].as_str().unwrap())]),
                    None if tie.is_none() => json!(["agent:mac/w-shared"]),
                    // The dock suppresses sessions the hub still tags as dispatched (DockAgent.shown).
                    None => json!([]),
                };
                input["sessions"][0]["todo"] = tie.map_or(Value::Null, |i| json!({"id":base["todos"][i]["id"]}));
                for i in 0..3 {
                    if !bound(i) {
                        input["todos"][i]["agents"][0]["released_at"] = json!("2026-11-10T08:40:00Z");
                    }
                }
                if reverse {
                    input["todos"].as_array_mut().unwrap().reverse();
                }
                let actual = result(&input).unwrap();
                assert_unique(&actual);
                assert_eq!(actual["needs_you"], expected);
                assert_eq!(
                    actual["running"].as_array().unwrap().len(),
                    if mask == 0 { 3 } else { 2 }
                );
            }
        }
    }
}

#[test]
fn supervisor_hold_remains_visible_but_only_open_work_counts() {
    let mut input = case("supervised_delivery_hold_with_its_supervisor")["input"].clone();
    input["now"] = json!("2026-11-12T08:40:00Z");
    let got = result(&input).unwrap();
    assert_eq!(got["supervisor_review"], json!(["task:t-held"]));
    assert_eq!(
        got["tray"]["review"],
        json!({"n":0,"rows":[{"key":"task:t-held","uncounted":true}]})
    );
    assert_unique(&got);
    let mut residual = input.clone();
    residual["sessions"][0]["background_tasks_count"] = json!(1);
    assert_eq!(result(&residual).unwrap()["tray"]["review"], got["tray"]["review"]);
    residual["sessions"][0]["background_working"] = json!(true);
    assert_eq!(result(&residual).unwrap()["tray"]["review"]["n"], 1);
    input["todos"][0]["supervision"]["state"] = json!("pending_review");
    assert_eq!(result(&input).unwrap()["tray"]["review"]["n"], 1);
}

#[test]
fn held_cards_and_duplicate_links_do_not_create_asks_or_fake_replacements() {
    let mut input = case("task_agent_question_only_in_needs_you")["input"].clone();
    input["interactions"][0]["delegating"] = json!(true);
    input["todos"][0]["supervision"] = json!({"supervisor":"main-chat"});
    let got = result(&input).unwrap();
    assert_eq!(got["needs_you"], json!([]));
    assert_eq!(got["running"], json!(["task:t-ask"]));
    input["interactions"][0]["delegating"] = json!(false);
    assert_eq!(result(&input).unwrap()["needs_you"], json!(["task:t-ask"]));

    let mut input = case("interrupted_and_failed_tasks_need_you")["input"].clone();
    let link = input["todos"][0]["agents"][0].clone();
    input["todos"][0]["agents"] = json!([link, link]);
    input["sessions"][0]["waiting"] = json!(true);
    assert_eq!(
        result(&input).unwrap()["needs_you"],
        json!(["task:t-cut", "task:t-fail"])
    );
}

/// The caller can reverse which space is local-only, allow every space, or omit policy entirely.
/// In each case Android and ordinary conversations only see their own plan.
#[test]
fn bounded_caller_plan_scope() {
    let mut base = case("a_space_keeps_its_own_pending_plan")["input"].clone();
    let private = base["plans"]["private"]["space"].clone();
    let travel = base["plans"]["travel"]["space"].clone();
    let policies = [
        (None, json!([])),
        (Some(json!([])), json!(["plan:private", "plan:travel"])),
        (Some(json!([private])), json!(["plan:travel"])),
        (Some(json!([travel])), json!(["plan:private"])),
        (Some(json!([travel, private])), json!([])),
    ];
    base.as_object_mut().unwrap().remove("excluded_cross_chat_spaces");
    for (policy, main) in policies {
        let mut input = base.clone();
        if let Some(excluded) = policy {
            input["excluded_cross_chat_spaces"] = excluded;
        }
        for (chat, local) in [
            ("main", json!([])),
            ("side", json!(["plan:travel"])),
            ("other", json!(["plan:private"])),
        ] {
            input["conversation"] = json!(chat);
            let got = result(&input).unwrap();
            assert_eq!(
                &got["needs_you"],
                if chat == "main" { &main } else { &local },
                "{input}"
            );
            assert_eq!(got.get("android").unwrap_or(&got)["needs_you"], local, "{input}");
            assert_unique(&got);
        }
    }
}

#[test]
fn plans_and_messages_are_scoped_and_ordered_between_cards_and_decisions() {
    let mut input = case("plan_and_message_wait_for_the_user")["input"].clone();
    let mixed = case("owner_decisions_stay_in_needs_you_during_a_fresh_review");
    for field in ["todos", "sessions", "interactions"] {
        input[field] = mixed["input"][field].clone();
    }
    let mut other = input["plans"]["p-open"].clone();
    other["conversation"] = json!("side-chat");
    other["id"] = json!("p-side");
    input["plans"]["p-side"] = other;
    input["feed"][1]["body"] = json!({"filed_at":"2026-11-10T08:40:00Z"});
    let got = result(&input).unwrap();
    assert_eq!(
        got["needs_you"],
        json!([
            "task:t-asks",
            "plan:p-open",
            "plan:p-side",
            "task:t-user",
            "task:t-verify",
            "message:msg-1"
        ])
    );
    assert_eq!(
        got["android"]["needs_you"],
        json!([
            "task:t-asks",
            "plan:p-open",
            "task:t-user",
            "task:t-verify",
            "message:msg-1"
        ])
    );
    input["conversation"] = json!("side-chat");
    assert_eq!(result(&input).unwrap()["needs_you"], json!(["plan:p-side"]));
}

#[test]
fn active_sibling_only_supersedes_on_work_identity() {
    let mut input = case("superseded_failed_start_in_neither")["input"].clone();
    input["todos"][1]["done_at"] = Value::Null;
    input["todos"][1]["done_by"] = Value::Null;
    assert_eq!(
        result(&input).unwrap()["needs_you"],
        json!(["task:t-fail", "task:t-retry"])
    );
    input["todos"][1]["title"] = json!("Deploy THE panel!");
    assert_eq!(result(&input).unwrap()["needs_you"], json!(["task:t-retry"]));
}
