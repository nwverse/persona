//! All 32 original cases, bounded invariants and an opt-in differential against the actual readers.

#![forbid(unsafe_code)]

#[path = "timeline_wait_onboarding/receipts.rs"]
mod receipts;
#[path = "timeline_wait_onboarding/regressions.rs"]
mod regressions;

use std::collections::{BTreeMap, BTreeSet};
use std::io::{BufWriter, Write};
use std::process::{Command, Stdio};

use persona_core::{onboarding, timeline_highlights, todo_wait};
use serde_json::{Value, json};

const MANIFEST: &str = include_str!("../../../tests/timeline_wait_onboarding_manifest.json");
const TIMELINE: &str = include_str!("../../../../../spec/fixtures/timeline-highlights/cases.json");
const STARS: &str = include_str!("../../../../../spec/fixtures/timeline-highlights/star-seq-cases.json");
const WAITS: &str = include_str!("../../../../../spec/fixtures/todo-wait/todo_wait.json");
const SETUP: &str = include_str!("../../../../../spec/fixtures/onboarding/cases.json");
const VIEWS: &str = include_str!("../../../../../spec/fixtures/todo-view/todo_view.json");
const STEPS: [&str; 4] = ["computer", "claude", "model", "first_message"];
const NOW: &str = "2026-11-18T10:00:00Z";
const LATER: &str = "2026-11-19T10:00:00Z";

fn cases(key: &str, raw: &str, count: usize) -> Vec<Value> {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    let mut doc: Value = serde_json::from_str(raw).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 4);
    if key != "onboarding" {
        assert_eq!(doc["version"], 1);
    }
    let rows = doc["cases"].as_array_mut().unwrap();
    let names: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
    assert_eq!(names.len(), count);
    assert!(names.iter().all(|s| !s.is_empty()));
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
    assert_eq!(json!(names), manifest[key]);
    std::mem::take(rows)
}

fn timeline(input: &Value) -> Value {
    serde_json::from_str(&timeline_highlights::project_json(&input.to_string()).unwrap()).unwrap()
}

fn wait(input: &Value) -> Value {
    serde_json::from_str(&todo_wait::project_json(&input.to_string()).unwrap()).unwrap()
}

fn setup(input: &Value) -> Result<Value, &'static str> {
    onboarding::project_json(&input.to_string()).map(|raw| serde_json::from_str(&raw).unwrap())
}

fn setup_request(row: &Value) -> Value {
    let mut operations = row["operations"].clone();
    for op in operations.as_array_mut().unwrap() {
        op.as_object_mut().unwrap().retain(|k, _| !k.starts_with("want_"));
    }
    json!({"enabled":row["enabled"], "operations":operations})
}

fn expected_replies(row: &Value) -> Value {
    let mut states = BTreeMap::new();
    let mut replies = Vec::new();
    for op in row["operations"].as_array().unwrap() {
        if op["op"] == "restart" {
            continue;
        }
        let steps = states.entry(op["owner"].as_str().unwrap()).or_insert_with(
            || json!({"computer":"pending","claude":"pending","model":"pending","first_message":"pending"}),
        );
        if op["want_enabled"] == true
            && op["want_duplicate"] == false
            && let Some(step) = op["step"].as_str()
        {
            steps[step] = json!(if op["op"] == "complete" { "completed" } else { "skipped" });
        }
        if let Some(step) = op["want_step"].as_str() {
            assert_eq!(steps[step], op["want_step_status"]);
        }
        let mut reply = json!({"steps": steps});
        for key in ["enabled", "next", "status", "duplicate", "writes", "receipt"] {
            if let Some(value) = op.get(format!("want_{key}")) {
                reply[key] = value.clone();
            }
        }
        replies.push(reply);
    }
    Value::Array(replies)
}

#[test]
fn complete_ordered_fixtures() {
    for row in cases("timeline_highlights", TIMELINE, 7)
        .into_iter()
        .chain(cases("star_seq", STARS, 3))
    {
        assert_eq!(timeline(&row["input"]), row["expected"], "{}", row["name"]);
    }
    let mut kinds = BTreeSet::new();
    for row in cases("todo_wait", WAITS, 14) {
        let actual = wait(&row["input"]);
        assert_eq!(&actual, row["expected"].get("wait").unwrap(), "{}", row["name"]);
        if let Some(kind) = actual["kind"].as_str() {
            kinds.insert(kind.to_owned());
        }
    }
    assert_eq!(kinds.len(), 9);
    let mut totals = (0, 0);
    for row in cases("onboarding", SETUP, 8) {
        let request = setup_request(&row);
        let actual = setup(&request).unwrap();
        assert_eq!(actual, expected_replies(&row), "{}", row["name"]);
        totals.0 += request["operations"].as_array().unwrap().len();
        totals.1 += actual.as_array().unwrap().len();
    }
    assert_eq!(totals, (34, 31));
}

fn turn_matrix() -> Vec<Value> {
    let mut rows = Vec::new();
    for (source, origin) in [
        ("", ""),
        ("supervision", "supervision"),
        ("patrol", "scheduled"),
        ("scheduled_task", "scheduled"),
        ("followup", "scheduled"),
        ("conversation", "relay"),
        ("side_conversation", "relay"),
        ("extension", "extension"),
        ("notice", "system"),
        ("meeting", "system"),
    ] {
        for bits in 0..32 {
            let has = |bit| bits & bit != 0;
            let mut turn = json!({"id":"u#0","seq":1,"role":"user","kind":"text","text":"Choice"});
            if !source.is_empty() {
                turn["source"] = json!({"kind":source});
            }
            let tool = if has(8) {
                "mcp__persona__ask_user"
            } else {
                "AskUserQuestion"
            };
            let mut input = json!({"items":[turn,
                {"id":"t","seq":2,"role":"assistant","kind":"tool_use","tool_name":tool,"tool_use_id":"q"},
                {"id":"r","seq":3,"role":"user","kind":"tool_result","tool_use_id":"q","is_error":!has(4),"text":"The user answered: yes"},
                {"id":"s","seq":4,"role":"assistant","kind":"tool_use","tool_name":"mcp__persona__supervision_finish","tool_use_id":"s"},
                {"id":"f","seq":5,"role":"user","kind":"tool_result","tool_use_id":"s","text":if has(16) {r#"{"visibility":"silent"}"#} else {"{}"}}
            ]});
            if has(1) {
                input["pending_tool_use_ids"] = json!(["q", "q", ""]);
            }
            if has(2) {
                input["starred_item_ids"] = json!(["r", "u#0"]);
            }
            let mut expected = json!({"id":"u#0","seq":1});
            let mut marks = Vec::new();
            if has(1) {
                marks.push("needs_you");
            }
            if has(2) {
                marks.push("starred");
            }
            if has(4) {
                marks.push("decision");
            }
            if !marks.is_empty() {
                expected["marks"] = json!(marks);
            }
            if !origin.is_empty() {
                expected["origin"] = json!(origin);
            }
            let include = match origin {
                "" => true,
                "supervision" => has(4) && has(8) || !has(16) && (has(1) || has(2)),
                _ => !marks.is_empty(),
            };
            let want = if include { json!([expected]) } else { json!([]) };
            assert_eq!(timeline(&input)["inputs"], want, "{source} {bits}");
            rows.push(input);
        }
    }
    rows
}

fn answer_matrix() -> Vec<Value> {
    let mut rows = Vec::new();
    for tool in [
        "AskUserQuestion",
        "ExitPlanMode",
        "mcp__persona__ask_user",
        "mcp__other__ask_user",
        "task_plan",
    ] {
        for body in [
            "",
            "The user answered: yes",
            "The designated supervisor answered",
            "Nobody answered by the deadline",
            "The question no longer holds this turn",
            "The assistant answered your questions",
            "was canceled",
            "withdrawn",
            r#"{"answered_by":"assistant"}"#,
            r#"{"pending":true}"#,
            r#"{"by":"default"}"#,
            r#"{"dismiss":true}"#,
            r#"{"status":" EXPIRED "}"#,
            r#"{"action":"cancel"}"#,
            r#"{"cancelled":true}"#,
            r#"{"remembered":true}"#,
            r#"{"reason":"replied_in_chat"}"#,
            r#"{"auto_started":true}"#,
            r#"{"defaulted":true}"#,
            r#"{"answers":{"q":"yes"}}"#,
        ] {
            for header in [
                "",
                "Created At: 2026-01-01T00:00:00Z\r\nCompleted At: 2026-01-01T00:00:01Z\r\nOutput:\r\n",
            ] {
                let input = json!({"items":[
                    {"id":"i#0","seq":1,"role":"user","kind":"image"},
                    {"id":"i#1","seq":1,"role":"user","kind":"text","text":"Check"},
                    {"id":"t","seq":2,"role":"assistant","kind":"tool_use","tool_name":tool,"tool_use_id":"q"},
                    {"id":"r","seq":3,"role":"user","kind":"tool_result","tool_use_id":"q","text":format!("{header}{body}")},
                    {"id":"wake","seq":4,"role":"system","kind":"notice","wake":true},
                    {"id":"tail","seq":5,"role":"assistant","kind":"text"}],"starred_item_ids":["tail"]});
                let yes = !matches!(tool, "mcp__other__ask_user" | "task_plan")
                    && (body.starts_with("The user") || body.contains("\"answers\""));
                let expected = if yes {
                    json!({"id":"i#0","seq":1,"marks":["decision"]})
                } else {
                    json!({"id":"i#0","seq":1})
                };
                assert_eq!(timeline(&input)["inputs"], json!([expected]), "{tool} {body}");
                if body.is_empty() && !header.is_empty() {
                    let mut legacy = input.clone();
                    legacy["receipt_reader"] = json!("harmony");
                    assert_eq!(
                        timeline(&legacy)["inputs"][0].get("marks").is_some(),
                        matches!(tool, "AskUserQuestion" | "ExitPlanMode")
                    );
                }
                rows.push(input);
            }
        }
    }
    rows
}

fn star_matrix() -> Vec<Value> {
    let mut rows = Vec::new();
    for first in 1..=4 {
        for gap in 0..=3 {
            for seq in 0..=12 {
                for (item, proof) in [
                    ("reply", ""),
                    ("u", ""),
                    ("line7#0", ""),
                    ("line7#0", "a"),
                    ("segment:Two:line7#0", "b"),
                ] {
                    let inputs =
                        json!([{"id":"u","seq":first},{"id":"v","seq":first+gap},{"id":"w","seq":first+gap+3}]);
                    let mut star = json!({"item_id":item});
                    if seq != 0 {
                        star["seq"] = json!(seq);
                    }
                    if !proof.is_empty() {
                        let prefix = if item.starts_with("segment:") {
                            "segment:Two:"
                        } else {
                            ""
                        };
                        star["source_fingerprint"] = json!(format!("{prefix}{}", proof.repeat(32)));
                    }
                    let input = json!({"inputs":inputs,"stars":[star,star]});
                    let mut expected = inputs.clone();
                    let at = match item {
                        "u" => Some(0),
                        "line7#0" if proof.is_empty() => None,
                        _ => [first, first + gap, first + gap + 3].iter().rposition(|&s| s <= seq),
                    };
                    if let Some(i) = at {
                        expected[i]["marks"] = json!(["starred"]);
                    }
                    assert_eq!(timeline(&input)["inputs"], expected, "{input}");
                    rows.push(input);
                }
            }
        }
    }
    rows
}

fn entry_edges() -> Vec<Value> {
    let mut rows = vec![
        json!({"items":[{"id":"line1#0","seq":1,"role":"user","kind":"text","text":"Hi"}],"starred_item_ids":["line1#0"]}),
        json!({"inputs":[{"id":"a","seq":1,"marks":["starred"],"origin":"conversation"},
            {"id":"b","seq":2,"marks":["needs_you"],"origin":"scheduled_task"}],"stars":[]}),
    ];
    assert_eq!(timeline(&rows[0])["inputs"][0]["marks"], json!(["starred"]));
    assert_eq!(timeline(&rows[1])["inputs"][0]["origin"], "relay");
    for (tool, decision) in [
        ("mcp__persona_hub__AskUserQuestion", true),
        ("mcp__persona_hub__ExitPlanMode", true),
        ("mcp__persona__AskUserQuestion", true),
        ("mcp_persona_AskUserQuestion", false),
        ("mcp(persona/ExitPlanMode)", false),
        ("mcp__other__notify_user", false),
        ("mcp__other__ask_user", false),
    ] {
        let row = json!({"items":[{"id":"u","seq":1,"role":"user","kind":"text","text":"Hi"},
            {"id":"t","seq":2,"role":"assistant","kind":"tool_use","tool_name":tool,"tool_use_id":"q"},
            {"id":"r","seq":3,"role":"user","kind":"tool_result","tool_use_id":"q","text":"The user answered: yes"}]});
        assert_eq!(timeline(&row)["inputs"][0].get("marks").is_some(), decision, "{tool}");
        rows.push(row);
    }
    rows
}

#[test]
fn deterministic_turns_and_half_open_intervals() {
    assert_eq!(entry_edges().len(), 9);
    assert_eq!(turn_matrix().len(), 320);
    assert_eq!(answer_matrix().len(), 200);
    assert_eq!(star_matrix().len(), 1040);
}

#[test]
fn canonical_priority_and_provenance_survive_sanitization() {
    let known = ["needs_you", "starred", "decision", "conclusion"];
    for mask in 0..16 {
        let want: Vec<_> = known
            .iter()
            .enumerate()
            .filter_map(|(i, s)| (mask & (1 << i) != 0).then_some(*s))
            .collect();
        for shift in 0..4 {
            let mut marks = want.clone();
            marks.extend(&want);
            marks.extend(["error", "", "delivered", "interrupted"]);
            marks.rotate_left(shift);
            let mut input = json!({"inputs":[{"id":"u","seq":1,"marks":marks,"changed_files":3}],"stars":[]});
            let mut row = json!({"id":"u","seq":1});
            if !want.is_empty() {
                row["marks"] = json!(want);
            }
            assert_eq!(timeline(&input), json!({"inputs":[row]}));

            marks.extend(["future", "alpha", "future", " ", "alpha", "changed_files"]);
            input["inputs"][0]["marks"] = json!(marks);
            let mut with_future = want.clone();
            with_future.extend(["future", "alpha", " ", "changed_files"]);
            row["marks"] = json!(with_future);
            assert_eq!(timeline(&input), json!({"inputs":[row]}));
        }
    }
    for fp in [
        "",
        " ",
        "abc",
        &"z".repeat(32),
        &"f".repeat(31),
        &"f".repeat(33),
        &format!("segment:two:{}", "f".repeat(32)),
    ] {
        let row = json!({"id":"segment:Two:line7#0","seq":7});
        let input = json!({"inputs":[row],"stars":[{"item_id":row["id"],"source_fingerprint":fp,"seq":7}]});
        assert_eq!(timeline(&input)["inputs"], json!([row]));
    }
    let cold = json!({"inputs":[{"id":"u","seq":1},{"id":"line7#0","seq":7},{"id":"v","seq":10,"origin":"scheduled_task","marks":["error"]}],
        "stars":[{"item_id":"line7#0","source_fingerprint":"f".repeat(32)}, {"item_id":"2#0","role":"user","conversation":"agent","seq":2}]});
    assert_eq!(
        timeline(&cold),
        json!({"inputs":[{"id":"u","seq":1},{"id":"line7#0","seq":7}]})
    );
}

const DISPOSITIONS: [&str; 2] = ["complete", "skip"];

fn setup_matrix() -> Vec<Value> {
    let mut rows = Vec::new();
    for count in 0..=4 {
        for mask in 0..(1 << count) {
            let start = json!({"op":"start","owner":"o","device":"a","receipt":"start"});
            let resume = json!({"op":"resume","owner":"o","device":"b"});
            let mut events = vec![start.clone()];
            let mut expected = ["pending"; 4];
            for (i, step) in STEPS.iter().take(count).enumerate() {
                let choice = (mask >> i) & 1;
                let op = json!({"op":DISPOSITIONS[choice],"owner":"o","device":"a","receipt":step,"step":step});
                let mut fresh = op.clone();
                fresh["device"] = json!("b");
                fresh["receipt"] = json!("unused");
                events.extend([op.clone(), json!({"op":"restart"}), op, fresh]);
                expected[i] = ["completed", "skipped"][choice];
            }
            events.extend([json!({"op":"restart"}), start, resume]);
            let request = json!({"enabled":true,"operations":events});
            let result = setup(&request).unwrap();
            let replies = result.as_array().unwrap();
            assert_eq!(replies.len(), 3 + count * 3);
            for (i, reply) in replies.iter().enumerate() {
                let done = i.div_ceil(3).min(count);
                assert_eq!(reply["writes"], done + 1);
                assert_eq!(reply["next"], STEPS.get(done).copied().unwrap_or(""));
                assert_eq!(reply["status"], if done == 4 { "complete" } else { "in_progress" });
                assert_eq!(
                    reply["duplicate"],
                    i != 0 && i + 1 < replies.len() && (i % 3 != 1 || i == count * 3 + 1)
                );
                if i + 1 == replies.len() {
                    assert!(reply.get("receipt").is_none());
                } else if i == 0 || i == count * 3 + 1 {
                    assert_eq!(reply["receipt"], "start");
                } else {
                    assert_eq!(reply["receipt"], STEPS[done - 1]);
                }
                for (j, step) in STEPS.iter().enumerate() {
                    assert_eq!(reply["steps"][step], if j < done { expected[j] } else { "pending" });
                }
            }
            rows.push(request);
            for step in STEPS {
                for op in DISPOSITIONS {
                    for receipt in [step, "start", "next"] {
                        let mut trace = events.clone();
                        trace.push(json!({"op":op,"owner":"o","device":"a","receipt":receipt,"step":step}));
                        let request = json!({"enabled":true,"operations":trace});
                        let index = STEPS.iter().position(|&s| s == step).unwrap();
                        let retry = index < count && DISPOSITIONS[(mask >> index) & 1] == op;
                        let allowed = receipt != "start" && (retry || index == count);
                        let result = setup(&request);
                        assert_eq!(result.is_ok(), allowed, "{request}");
                        if let Ok(replies) = result {
                            let last = replies.as_array().unwrap().last().unwrap();
                            assert_eq!(last["writes"], count + 1 + usize::from(!retry));
                            assert_eq!(last["duplicate"], retry);
                            assert_eq!(last["receipt"], if retry { step } else { receipt });
                        }
                        rows.push(request);
                    }
                }
            }
        }
    }
    rows
}

#[test]
fn every_reachable_setup_prefix_and_retry() {
    assert_eq!(setup_matrix().len(), 775);
}

#[test]
fn refused_steps_disabled_calls_and_corrupt_snapshots_cannot_write() {
    use onboarding::{Operation, Progress};
    let op = |event| serde_json::from_value::<Operation>(event).unwrap();
    let mut p = Progress::default();
    let start = op(json!({"op":"start","owner":"a","device":"d","receipt":"s"}));
    let first = op(json!({"op":"complete","owner":"a","device":"d","receipt":"c","step":"computer"}));
    let empty = p.snapshot().unwrap();
    assert!(p.apply(true, &first).is_err());
    assert_eq!(empty, p.snapshot().unwrap());
    p.apply(true, &start).unwrap();
    p.apply(true, &first).unwrap();
    let stored = p.snapshot().unwrap();
    let mut restored = Progress::restore(&stored).unwrap();
    for event in [
        json!({"op":"start","owner":"a","device":"b","receipt":"s"}),
        json!({"op":"complete","owner":"a","device":"b","receipt":"c","step":"computer"}),
        json!({"op":"skip","owner":"a","device":"d","receipt":"q","step":"computer"}),
        json!({"op":"complete","owner":"a","device":"d","receipt":"c","step":"claude"}),
        json!({"op":"complete","owner":"a","device":"d","receipt":"q","step":"model"}),
    ] {
        let event = op(event);
        assert!(restored.apply(true, &event).is_err());
        let hidden = serde_json::to_value(restored.apply(false, &event).unwrap()).unwrap();
        assert_eq!(hidden["status"], "not_started");
        assert_eq!(hidden["writes"], 2);
        assert_eq!(restored.snapshot().unwrap(), stored);
    }
    let log: Value = serde_json::from_slice(&stored).unwrap();
    let owner = &log["owners"][0];
    let first = &owner[1][0];
    for bad in [
        json!({"version":2,"owners":[]}),
        json!({"version":1,"owners":[owner,owner]}),
        json!({"version":1,"owners":[["a",[]]]}),
        json!({"version":1,"owners":[["",[first]]]}),
        json!({"version":1,"owners":[["a",[first,first]]]}),
        json!({"version":1,"owners":[["a",[owner[1][1]]]]}),
        json!({"version":1,"owners":[["a",[["d","s","start",null]]]]}),
        json!({"version":1,"owners":[["a",[first,{"device":"d","receipt":"c","action":"skip","step":"model"}]]]}),
    ] {
        assert!(Progress::restore(&serde_json::to_vec(&bad).unwrap()).is_err(), "{bad}");
    }
    let resume = restored.apply(true, &op(json!({"op":"resume","owner":"a"}))).unwrap();
    assert_eq!(serde_json::to_value(resume).unwrap()["next"], "claude");
}

fn parked(kind: &str) -> Value {
    json!({"state":"parked","reviews":[{"at":NOW,"verdict":"parked"}],
        "parked":{"waiting_on":kind,"reason":" Waiting ","until":LATER}})
}

fn wait_matrix() -> Vec<Value> {
    let mut rows = Vec::new();
    for (on, fallback) in [
        ("someone_else", "person_reply"),
        ("external_event", "external_event"),
        ("owner_priority", "parked"),
        ("date", "date"),
        ("todo_handoff", "todo_handoff"),
    ] {
        for proof in ["person_reply", "merge_review", "external_event", "date", "future"] {
            for handoff in [true, false] {
                for contact in [true, false] {
                    let mut sv = parked(on);
                    let park = &mut sv["parked"];
                    park["evidence"] = json!({"kind":proof,"target":" Service ","wake":" signal "});
                    if contact {
                        park["evidence"]["contact"] = json!({"channel":" chat ","sent_at":"2026-11-18T09:45:00.123456789+01:00","url":" https://example.com/chat ","status":"sent"});
                    }
                    if handoff {
                        park["handoff"] = json!({"todo_id":"other","check":" ready ","title":" Linked "});
                    }
                    let input = json!({"now":NOW,"todo":{"id":"t","title":"Test","supervision":sv}});
                    let got = wait(&input);
                    let kind = if handoff || on == "todo_handoff" {
                        "todo_handoff"
                    } else if proof == "future" {
                        fallback
                    } else {
                        proof
                    };
                    assert_eq!(got["kind"], kind);
                    assert_eq!(
                        got["since"],
                        if contact && !handoff {
                            "2026-11-18T08:45:00.123456789Z"
                        } else {
                            NOW
                        }
                    );
                    assert_eq!(got.get("wake_at").is_some(), kind == "date");
                    assert_eq!(got["until"], LATER);
                    assert_eq!(got.get("contact").is_some(), contact && !handoff);
                    assert_eq!(got["waiting_on"], if handoff { "Linked" } else { "Service" });
                    rows.push(input);
                }
            }
        }
    }
    for url in [
        "https://example.com/o/p/pull/15/",
        "https://example.com/o/p/-/merge_requests/7?q=1",
    ] {
        for review in ["changes_requested", "review_required", "required", "approved"] {
            for checks in ["pending", "failure", "failing", "passing"] {
                for conflicts in [true, false] {
                    for (at, draft, visible) in [
                        (NOW, false, true),
                        (NOW, true, false),
                        (LATER, false, false),
                        ("2026-11-18T09:45:00Z", false, false),
                        ("2026-11-18T09:45:00.000000001Z", false, true),
                    ] {
                        let input = json!({"now":NOW,"todo":{"id":"t","title":"T","pr_url":url,"pr_status":{"url":url,"state":"open","draft":draft,"review":review,"checked_at":at,"checks":checks,"conflicts":conflicts}}});
                        let got = wait(&input);
                        assert_eq!(got.is_object(), visible);
                        if visible {
                            let mut blockers = Vec::new();
                            if conflicts {
                                blockers.push("conflicts");
                            }
                            if review != "approved" {
                                blockers.push(if review == "changes_requested" {
                                    "changes_requested"
                                } else {
                                    "review_required"
                                });
                            }
                            if checks != "passing" {
                                blockers.push(if checks == "pending" {
                                    "checks_pending"
                                } else {
                                    "checks_failing"
                                });
                            }
                            assert_eq!(
                                got.get("pr_blockers").cloned(),
                                (!blockers.is_empty()).then(|| json!(blockers))
                            );
                            assert_eq!(got["waiting_on"], if url.ends_with('/') { "PR #15" } else { "MR !7" });
                        }
                        rows.push(input);
                    }
                }
            }
        }
    }
    for parent in ["idle", "waiting", "working", "done"] {
        for a in ["idle", "waiting", "working", "done"] {
            for b in ["idle", "waiting", "working", "done"] {
                for reverse in [false, true] {
                    let mut sessions = Vec::new();
                    let mut task = |id: &str, state: &str| {
                        let mut row = json!({"id":id,"title":id,"created_at":NOW});
                        if id != "p" {
                            row["part_of"] = json!("p");
                        }
                        match state {
                            "done" => row["done_at"] = json!(NOW),
                            "waiting" => row["supervision"] = parked("date"),
                            "working" => {
                                row["agents"] = json!([{"machine_id":"m","session_id":id}]);
                                sessions
                                    .push(json!({"machine_id":"m","session_id":id,"state":"working","updated_at":NOW}));
                            }
                            _ => (),
                        }
                        row
                    };
                    let todo = task("p", parent);
                    let mut steps = [task("a", a), task("b", b)];
                    if reverse {
                        steps.reverse();
                    }
                    let input = json!({"now":NOW,"todo":todo,"steps":steps,"sessions":sessions});
                    let got = wait(&input);
                    let waiting =
                        parent != "done" && ![parent, a, b].contains(&"working") && [parent, a, b].contains(&"waiting");
                    assert_eq!(got.is_object(), waiting, "{input}");
                    let step = (waiting && parent != "waiting").then_some(if a == "waiting" { "a" } else { "b" });
                    assert_eq!(got["step"].as_str(), step);
                    rows.push(input);
                }
            }
        }
    }
    for state in ["idle", "working", "needs_you", "unread"] {
        for on in ["agent", "external", "user"] {
            for named in [false, true] {
                for reset in [
                    None,
                    Some("2026-11-18T09:50:00Z"),
                    Some("2026-11-18T09:50:00.000000001Z"),
                    Some(LATER),
                ] {
                    let mut s = json!({"machine_id":"m","session_id":"s","state":state,"updated_at":NOW,"work":{"phase":"blocked","on":on,"wait":if named {"follow up"} else {""},"line":"fallback","turn_at":"2026-11-18T09:58:00Z"}});
                    if let Some(at) = reset {
                        s["turn_error"] = json!("limited");
                        s["turn_error_kind"] = json!("usage_limit");
                        s["turn_error_resets_at"] = json!(at);
                    }
                    let input = json!({"now":NOW,"todo":{"id":"t","title":"T","agents":[{"machine_id":"m","session_id":"s","title":"Worker"}]},"sessions":[{"machine_id":"x","session_id":"s","state":"working"},s]});
                    let got = wait(&input);
                    let kind = match (state, reset, on) {
                        ("idle" | "unread", Some(at), _) if at != "2026-11-18T09:50:00Z" => Some("usage_limit"),
                        ("idle", None, "agent") => Some("agent"),
                        ("idle", None, "external") if named => Some("external_event"),
                        _ => None,
                    };
                    assert_eq!(got["kind"].as_str(), kind, "{input}");
                    rows.push(input);
                }
            }
        }
    }
    rows
}

fn wait_edges() -> Vec<Value> {
    let mut rows = Vec::new();
    // A runtime report is not a filed phase. It gates wait_state, not the independently
    // recorded park, or a step pulling its otherwise idle parent into Waiting.
    for phase in [
        "preparing",
        "working",
        "reviewing",
        "needs_you",
        "ready",
        "todo",
        "someday",
        "done",
        "future",
        "waiting",
    ] {
        let mut input = json!({"now":NOW,"todo":{"id":"p","title":"Parent","phase":phase,"wait_state":{
            "waiting_on":"date","wait_target":{"kind":"time","ref":"Window"},"reason":"wait","until":LATER}}});
        assert_eq!(wait(&input).is_object(), phase == "waiting");
        rows.push(input.clone());
        input["todo"]["supervision"] = parked("someone_else");
        assert_eq!(wait(&input)["kind"], "person_reply");
        rows.push(input.clone());
        input["todo"].as_object_mut().unwrap().remove("supervision");
        input["steps"] = json!([{"id":"a","part_of":"p","title":"Step","supervision":parked("date")}]);
        assert_eq!(wait(&input).get("step").is_some(), phase != "waiting");
        rows.push(input);
    }
    for (failed, old) in [
        ("2026-11-16T10:00:00.000000001Z", false),
        ("2026-11-16T10:00:00Z", true),
        ("2026-11-16T09:59:00Z", true),
    ] {
        for stored in [false, true] {
            let mut task = json!({"id":"a","title":"Failed start","start_error":"failed","updated_at":failed,"waiting_kind":"external","waiting_on":"Job"});
            if stored {
                task["done_at"] = json!(failed);
                task["updated_at"] = json!(NOW);
            }
            let input = json!({"now":NOW,"todo":task});
            assert_eq!(wait(&input).is_object(), old);
            rows.push(input);
            task["part_of"] = json!("p");
            let parent =
                json!({"now":NOW,"todo":{"id":"p","title":"Parent","supervision":parked("date")},"steps":[task]});
            assert_eq!(wait(&parent).is_object(), old);
            rows.push(parent);
        }
    }
    let mut watch = cases("todo_wait", WAITS, 14).pop().unwrap()["input"].take();
    watch["todo"]["supervision"]["reviews"] = json!([]);
    for time in [None, Some(NOW)] {
        if let Some(at) = time {
            watch["todo"]["supervision"]["parked"]["evidence"]["watch"]["park_at"] = json!(at);
        }
        let got = wait(&watch);
        assert_eq!(got["kind"], "external_event");
        assert_eq!(got["watch"]["park_at"], time.unwrap_or("0001-01-01T00:00:00Z"));
        assert!(got.get("since").is_none());
        rows.push(watch.clone());
    }
    for state in ["idle", "unread"] {
        for status in ["not_done", "blocked", "done"] {
            for deferred in [false, true] {
                let input = json!({"now":NOW,"todo":{"id":"t","title":"Task","agents":[{"machine_id":"m","session_id":"s"}]},
                    "sessions":[{"machine_id":"m","session_id":"s","state":state,"turn_error":"503","updated_at":NOW,
                        "work":{"phase":"blocked","on":"agent","wait":"Dependency","deferred":deferred,"closeout":{"status":status}}}]});
                assert_eq!(
                    wait(&input).is_object(),
                    state == "idle" && deferred && status != "done"
                );
                rows.push(input);
            }
        }
    }
    for supervisor in ["", "lead"] {
        for kind in ["park", "runtime", "none"] {
            for retry in [false, true] {
                let mut task = json!({"id":"p","title":"Parent","agents":[{"machine_id":"m","session_id":"s"}]});
                if kind == "park" {
                    task["supervision"] = parked("external_event");
                }
                if kind == "runtime" {
                    task["phase"] = json!("waiting");
                    task["wait_state"] = json!({"waiting_on":"dependency","reason":"Not yet","wait_target":{"kind":"todo","ref":"child","summary":"Step"}});
                }
                task["supervision"]["supervisor"] = json!(supervisor);
                let mut session = json!({"machine_id":"m","session_id":"s","state":"idle","turn_error":"503","turn_error_kind":"transient","state_since":NOW});
                if retry {
                    session["work"] = json!({"phase":"blocked","on":"transient","wake_at":LATER});
                }
                let input = json!({"now":NOW,"todo":task,"sessions":[session]});
                assert_eq!(
                    wait(&input).is_object(),
                    !supervisor.is_empty() && kind != "none" && !retry,
                    "{input}"
                );
                rows.push(input);
            }
        }
    }
    for linked in [
        "2026-11-18T08:59:59Z",
        "2026-11-18T09:00:00Z",
        "2026-11-18T09:00:00.000000001Z",
    ] {
        let input = json!({"now":NOW,"todo":{"id":"p","title":"Parent","supervision":parked("date"),"agents":[
            {"machine_id":"m","session_id":"fresh","linked_at":linked},{"machine_id":"m","session_id":"failed"}]},
            "sessions":[{"machine_id":"m","session_id":"failed","turn_error":"503","state":"idle","state_since":"2026-11-18T09:00:00Z"},
                {"machine_id":"m","session_id":"fresh","state":"idle","state_since":"2026-11-18T08:30:00Z"}]});
        assert_eq!(wait(&input).is_object(), linked.ends_with(".000000001Z"));
        rows.push(input);
    }
    rows
}

#[test]
fn precedence_step_ranking_and_half_open_time_bounds() {
    assert_eq!(wait_matrix().len(), 644);
    assert_eq!(wait_edges().len(), 71);
}

/// Original inputs plus deterministic matrices. The extra view corpus exercises the absence
/// of waits on neighboring phases; the Go adapter sees the entire original view input.
#[test]
#[ignore = "requires Go and Node 24; see native/app-core/README.md"]
fn differential_against_go_and_harmony() {
    let mut turns: Vec<_> = cases("timeline_highlights", TIMELINE, 7)
        .into_iter()
        .chain(cases("star_seq", STARS, 3))
        .map(|mut row| row["input"].take())
        .collect();
    turns.extend(entry_edges());
    turns.extend(turn_matrix());
    turns.extend(answer_matrix());
    turns.extend(star_matrix());
    let receipts = receipts::matrix();
    let mut waits: Vec<_> = cases("todo_wait", WAITS, 14)
        .into_iter()
        .map(|mut r| r["input"].take())
        .collect();
    waits.extend(wait_matrix());
    waits.extend(wait_edges());
    let views: Value = serde_json::from_str(VIEWS).unwrap();
    let views = views["cases"].as_array().unwrap();
    assert_eq!(views.len(), 73);
    waits.extend(views.iter().map(|row| row["input"].clone()));
    let native: Vec<_> = waits
        .iter()
        .map(|row| {
            let mut facts = row.clone();
            facts
                .as_object_mut()
                .unwrap()
                .retain(|name, _| matches!(name.as_str(), "todo" | "steps" | "sessions" | "now"));
            wait(&facts)
        })
        .collect();
    let mut traces: Vec<_> = cases("onboarding", SETUP, 8).iter().map(setup_request).collect();
    traces.extend(setup_matrix());
    let history = regressions::history();
    let reply_steps = regressions::reply_steps();
    let overlays = regressions::overlays();
    let concerns = regressions::concerns();
    let mut child = Command::new("node")
        .arg("../../tests/timeline_wait_onboarding_differential.mjs")
        .env("TZ", "UTC")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    let mut pipe = BufWriter::new(child.stdin.take().unwrap());
    serde_json::to_writer(
        &mut pipe,
        &json!({"timeline":turns.iter().chain(receipts.iter().map(|r| &r.input)).collect::<Vec<_>>(),
            "waits":waits,"nativeWaits":native,"traces":traces,
            "history": history.iter().map(|r| &r.input).collect::<Vec<_>>(),
            "replySteps": reply_steps.iter().map(|r| &r.input).collect::<Vec<_>>(),
            "overlays": overlays.iter().map(|r| &r.input).collect::<Vec<_>>(),
            "concerns": concerns.iter().map(|r| &r.input).collect::<Vec<_>>() }),
    )
    .unwrap();
    pipe.flush().unwrap();
    drop(pipe);
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success(), "reference process: {}", output.status);
    let go: Value = serde_json::from_slice(&output.stdout).unwrap();
    regressions::check(&go, &history, &reply_steps, &overlays, &concerns);
    let total = turns.len() + receipts.len();
    assert_eq!(go["timeline"].as_array().unwrap().len(), total);
    assert_eq!(go["harmony"].as_array().unwrap().len(), total);
    assert_eq!(go["display"].as_array().unwrap().len(), total);
    receipts::compare(&go, turns.len(), &receipts);
    let mut header_differences = 0;
    for (i, row) in turns.iter().enumerate() {
        let mut request = row.clone();
        request["origin_format"] = json!("wire");
        let hub = timeline(&request);
        assert_eq!(hub, go["timeline"][i], "Go wire {i}: {row}");
        if row.get("items").is_some() {
            request["receipt_reader"] = json!("harmony");
        }
        let legacy = timeline(&request);
        assert_eq!(legacy, go["harmony"][i], "HarmonyOS wire {i}: {row}");
        request["origin_format"] = json!("display");
        assert_eq!(timeline(&request), go["display"][i], "HarmonyOS display {i}: {row}");
        if legacy != hub {
            assert!(row["items"][3]["text"].as_str().unwrap().ends_with("Output:\r\n"));
            header_differences += 1;
        }
    }
    assert_eq!(header_differences, 2, "only the empty wrapped question and plan differ");
    assert_eq!(json!(native), go["waits"]);
    assert_eq!(go["traces"].as_array().unwrap().len(), traces.len());
    let mut refused = 0;
    for (i, row) in traces.iter().enumerate() {
        let actual = setup(row);
        if actual.is_err() {
            refused += 1;
        }
        assert_eq!(actual.unwrap_or(Value::Null), go["traces"][i], "setup {i}: {row}");
    }
    assert!(refused > 0 && refused < traces.len());
    println!(
        "Go: {} timelines, {} waits ({} non-null), {} setup traces ({} refused); HarmonyOS: {} timelines and both wait readers in three locales. Zero differences.",
        turns.len(),
        waits.len(),
        native.iter().filter(|w| !w.is_null()).count(),
        traces.len(),
        refused,
        turns.len()
    );
}

#[test]
fn fail_closed_at_the_foreign_boundary() {
    for raw in ["", "null", "[]", "{}", "[{}]", "true", "{}{}", r#"{"expected":{}}"#] {
        assert!(timeline_highlights::project_json(raw).is_err());
        assert!(todo_wait::project_json(raw).is_err());
        assert!(onboarding::project_json(raw).is_err());
    }
    for bad in [
        r#"{"items":[],"items":[]}"#,
        r#"{"items":[],"stars":null}"#,
        r#"{"items":[],"expected":{}}"#,
        r#"{"inputs":[{"id":"a","seq":5},{"id":"b","seq":4}],"stars":[]}"#,
        r#"{"inputs":[{"id":"a","seq":1},{"id":"a","seq":2}],"stars":[]}"#,
        r#"{"inputs":[{"id":"u","seq":0}],"stars":[]}"#,
        r#"{"inputs":[{"id":"u","seq":2147483647}],"stars":[]}"#,
        r#"{"inputs":[{"id":"u","seq":1,"marks":[{"decision":null}]}],"stars":[]}"#,
        r#"{"items":[{"id":"u","seq":1,"role":{"user":null},"kind":"text"}]}"#,
        r#"{"inputs":[],"stars":[{"item_id":"a","machine_id":"","session_id":""}]}"#,
        r#"{"inputs":[],"stars":[{"item_id":"a","machine_id":"m/n","session_id":"s"}]}"#,
        r#"{"inputs":[],"stars":[{"item_id":"a","machine_id":"m","session_id":" "}]}"#,
        r#"{"inputs":[],"stars":[{"item_id":"a","seq":2147483647}]}"#,
        r#"{"items":[],"receipt_reader":{"hub":null}}"#,
        r#"{"items":[],"origin_format":{"display":null}}"#,
        r#"{"inputs":[],"stars":[{"item_id":"a","machine_id":"m","session_id":"x"},{"item_id":"a","machine_id":"m","session_id":"y"}]}"#,
    ] {
        assert!(timeline_highlights::project_json(bad).is_err(), "{bad}");
    }
    for bad in [
        json!({"now":NOW,"todo":["id","title"]}),
        json!({"now":NOW,"todo":{"id":"t","title":"T","kind":{"concern":null}}}),
        json!({"now":"2025-02-29T08:00:00Z","todo":{"id":"t","title":"T"}}),
        json!({"now":NOW,"todo":{"id":"t","title":"T","supervision":{"state":{"parked":null}}}}),
        json!({"now":NOW,"todo":{"id":"t","title":"T","supervision":{"state":"parked","parked":{"until":"tomorrow"}}}}),
        json!({"now":NOW,"todo":{"id":"t","title":"T"},"sessions":vec![json!({"machine_id":"m","session_id":"s"});2]}),
        json!({"now":NOW,"todo":{"id":"t","title":"T"},"wait":{}}),
    ] {
        assert!(todo_wait::project_json(&bad.to_string()).is_err(), "{bad}");
    }
    for op in [
        json!({"op":"reset"}),
        json!({"op":"restart","owner":"x"}),
        json!({"op":"resume","owner":"x","want_writes":1}),
        json!({"op":"start","owner":"o","device":"d","receipt":"a","step":"computer"}),
        json!({"op":"start","owner":"o","device":"d","receipt":"é".repeat(65)}),
        json!({"op":"complete","owner":"o","device":"d","receipt":"a","step":{"computer":null}}),
        json!({"op":"skip","owner":"o","device":"d","receipt":"a","step":"unknown"}),
        json!({"op":"resume","owner":" a"}),
        json!({"op":"resume","owner":"a\nb"}),
        json!({"op":"resume","owner":"x".repeat(257)}),
    ] {
        assert!(setup(&json!({"enabled":false,"operations":[op]})).is_err(), "{op}");
    }
    assert!(setup(&json!({"enabled":true,"operations":vec![json!({"op":"restart"});257]})).is_err());
}
