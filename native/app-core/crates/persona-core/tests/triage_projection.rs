//! The fixtures pin examples. The bounded models below vary signals that can occur together and
//! check the winning rule, conservation of individual tasks and the shape and order of whole rows.

use std::collections::BTreeSet;

use persona_core::state::utc_timestamp;
use persona_core::triage::{Input, project};
use serde_json::{Value, json};

const NOW: &str = "2026-11-10T12:00:00.000Z";
const RECENT: &str = "2026-11-10T11:00:00.000Z";
const EARLIER: &str = "2026-11-10T10:00:00.000Z";
const STALE: &str = "2026-11-08T12:00:00.000Z";
const PR: &str = "https://example.com/app/pull/41";

fn run(request: &Value) -> Result<Value, String> {
    let input: Input = serde_json::from_value(request.clone()).map_err(|e| e.to_string())?;
    serde_json::to_value(project(&input)?).map_err(|e| e.to_string())
}

fn request(operation: &str, input: &Value) -> Value {
    json!({"operation":operation, "input":input})
}

fn matrix(operation: &str, input: Value) -> Value {
    let req = request(operation, &input);
    // The same inputs can be piped to the Go and Web implementations without sharing any answers.
    if std::env::var_os("PERSONA_TRIAGE_TRACE").is_some() {
        println!("triage-input: {req}");
    }
    run(&req).unwrap_or_else(|err| panic!("{err}: {req}"))
}

fn todo(id: &str, at: &str) -> Value {
    json!({"id":id, "title":id, "created_at":at, "updated_at":at, "origin":"main", "agents":[]})
}

fn agent() -> Value {
    json!({"machine_id":"m", "session_id":"s", "linked_at":STALE})
}

fn session(state: &str, at: &str) -> Value {
    json!({"machine_id":"m", "session_id":"s", "state":state, "status":"idle", "updated_at":at})
}

fn list(todos: Value, sessions: Value, include_quiet: bool) -> Value {
    json!({"now":NOW, "sessions":sessions, "todos":todos, "include_quiet":include_quiet})
}

fn check_groups(got: &Value, ids: &[&str], counts: [usize; 4]) {
    let mut members = Vec::new();
    for rows in got["sections"].as_object().unwrap().values() {
        let rows = rows.as_array().unwrap();
        assert!(!rows.is_empty());
        for row in rows {
            let row = row.as_array().unwrap();
            assert!(!row.is_empty());
            members.extend(row.iter().map(|v| v.as_str().unwrap()));
        }
    }
    members.sort_unstable();
    assert_eq!(members, ids, "{got}");
    assert_eq!(counts.iter().sum::<usize>(), ids.len());
    for (key, n) in ["open", "shelved", "finished", "cancelled"].into_iter().zip(counts) {
        assert_eq!(got[key], n, "{key}: {got}");
    }
}

#[test]
fn exact_manifest_all_75_decisions_14_lists_and_3_ordered_key_sets() {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/triage_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    let mut seen = BTreeSet::new();
    let mut asserted_last = 0;
    for (op, count) in [("triage", 75), ("groups", 14), ("related", 3)] {
        let file = format!("{op}.json");
        let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../../../spec/fixtures/triage")
            .join(&file);
        let doc: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
        assert_eq!(doc["version"], 1);
        let cases = doc["cases"].as_array().unwrap();
        assert_eq!(cases.len(), count);
        let names: Vec<_> = cases.iter().map(|c| &c["name"]).collect();
        assert_eq!(manifest[&file], json!(names));
        for c in cases {
            let name = c["name"].as_str().unwrap();
            assert!(!name.trim().is_empty() && seen.insert(name.to_owned()), "{name}");
            let mut actual = run(&request(op, &c["input"])).unwrap_or_else(|e| panic!("{name}: {e}"));
            let mut expected = c["expected"].clone();
            let field = match op {
                "triage" => {
                    assert!(utc_timestamp(actual["last"].as_str().unwrap()).is_some());
                    if expected.get("last").is_none() {
                        actual.as_object_mut().unwrap().remove("last");
                    } else {
                        asserted_last += 1;
                    }
                    "rule"
                }
                "groups" => {
                    expected.as_object_mut().unwrap().entry("cancelled").or_insert(json!(0));
                    "open"
                }
                _ => "keys",
            };
            assert_eq!(actual, expected, "{file}/{name}");
            let mut wrong = expected.clone();
            wrong[field] = json!(-1);
            assert_ne!(actual, wrong, "{name}: {field}");
            if let Some(ordered) = match op {
                "related" => expected["keys"].as_array_mut(),
                "groups" => expected["sections"]
                    .as_object_mut()
                    .unwrap()
                    .values_mut()
                    .flat_map(|rows| rows.as_array_mut().unwrap())
                    .find_map(|row| row.as_array_mut().filter(|r| r.len() > 1)),
                _ => None,
            } && ordered.len() > 1
            {
                ordered.swap(0, 1);
                assert_ne!(actual, expected, "{name}: order");
            }
        }
    }
    assert_eq!((seen.len(), asserted_last), (92, 1));
}

#[test]
fn malformed_or_ambiguous_input_is_not_an_empty_projection() {
    let t = todo("t", RECENT);
    let s = session("idle", NOW);
    let one = json!({"now":NOW,"sessions":[s],"todo":t});
    let good = request("triage", &one);
    assert!(run(&good).is_ok());
    let empty = run(&request("groups", &list(json!([]), json!([]), false))).unwrap();
    check_groups(&empty, &[], [0; 4]);
    for bad in [
        json!(null),
        json!(["triage", one]),
        json!({}),
        one.clone(),
        request("bad", &one),
        request("groups", &one),
        request("related", &one),
        request("related", &json!([t])),
        request("groups", &json!({"now":NOW,"sessions":[],"todos":[]})),
        request("groups", &list(json!([t, t]), json!([]), false)),
        request("groups", &list(json!([{"quiet":true}]), json!([]), false)),
        request("related", &json!({"todo":{"title":"missing id"}})),
        json!({"operation":"triage","input":one,"expected":{}}),
    ] {
        assert!(run(&bad).is_err(), "{bad}");
        assert!(serde_json::from_str::<Input>(&bad.to_string()).map_or(true, |input| project(&input).is_err()));
    }
    for field in ["now", "todo", "sessions"] {
        let mut bad = one.clone();
        bad.as_object_mut().unwrap().remove(field);
        assert!(run(&request("triage", &bad)).is_err());
    }
    for (field, value) in [
        ("now", json!(null)),
        ("now", json!("")),
        ("now", json!("2026-02-29T00:00:00Z")),
        ("restored_at", json!("2026-01-01T12:00:00+00:60")),
        ("sessions", json!({})),
        ("sessions", json!([s, s])),
        ("sessions", json!([{}])),
        ("expected", json!({})),
        ("todos", json!([])),
        ("include_quiet", json!(false)),
        ("todo", json!([])),
    ] {
        let mut bad = good.clone();
        bad["input"][field] = value;
        assert!(run(&bad).is_err(), "{bad}");
    }
    for (field, value) in [
        ("id", json!(" ")),
        ("title", json!(4)),
        ("updated_at", json!("bad")),
        ("created_at", json!(null)),
        ("done_at", json!(1)),
        ("due_at", json!("not a date")),
        ("agents", json!([{"machine_id":"bad/key","session_id":"s"}])),
        ("ask", json!(["done", "ok", NOW])),
        ("supervision", json!({"reviews":[{"at":"bad","verdict":"accepted"}]})),
        ("other_prs", json!([{"state":"open", "url":PR,"checked_at":false}])),
    ] {
        let mut bad = good.clone();
        bad["input"]["todo"][field] = value;
        assert!(run(&bad).is_err(), "{bad}");
    }
    for (field, value) in [
        ("session_id", json!("")),
        ("machine_id", json!(" ")),
        ("pending_interactions", json!(-1)),
        ("state", json!(4)),
        ("state_since", json!("bad")),
        ("work", json!({"phase":"blocked","resets_at":3})),
    ] {
        let mut bad = good.clone();
        bad["input"]["sessions"][0][field] = value;
        assert!(run(&bad).is_err(), "{bad}");
    }
}

#[test]
fn decision_matrix_first_eligible_rule_wins_including_concern_exceptions() {
    let mut winners = BTreeSet::new();
    let mut n = 0;
    // Vary all lower-priority evidence under each lifecycle, including contrary live Agent signals.
    for bits in 0..32 {
        let [concern, old, seen, live, pr] = [1, 2, 4, 8, 16].map(|mask| bits & mask != 0);
        let at = if old { STALE } else { RECENT };
        for state in ["idle", "working", "needs_you", "unread"] {
            for review in ["", "needs_user", "user_check", "pending_review", "accepted", "parked"] {
                for lifecycle in [
                    "open",
                    "closed",
                    "cancelled",
                    "failed",
                    "closed_failed",
                    "cancelled_failed",
                ] {
                    let mut t = todo("t", at);
                    t["agents"] = json!([agent()]);
                    if !review.is_empty() {
                        t["supervision"] = json!({"state":review, "reviews":[{"at":at,"verdict":review}]});
                        if review == "parked" {
                            t["supervision"]["parked"] = json!({"until":EARLIER,"reason":"review"});
                        }
                    }
                    let closed = !matches!(lifecycle, "open" | "failed");
                    let cancelled = lifecycle.starts_with("cancelled");
                    let failed = lifecycle.ends_with("failed");
                    if concern {
                        t["kind"] = json!("concern");
                    }
                    if closed {
                        t["done_at"] = json!(at);
                    }
                    if cancelled {
                        t["cancelled_at"] = json!(at);
                    }
                    if failed {
                        t["start_error"] = json!("offline");
                    }
                    if live {
                        t["delivery"] = json!({"state":"live","at":at});
                    }
                    if seen {
                        t["seen_at"] = json!(at);
                    }
                    if pr {
                        t["pr_url"] = json!(PR);
                        t["pr_status"] = json!({"url":PR,"state":"open","checked_at":NOW});
                    }
                    let got = matrix("triage", json!({"now": NOW, "todo":t, "sessions":[session(state,at)]}));
                    // Independent eligibility table in SOP order. Explicit closure masks old session and owner work.
                    let eligible = [
                        (cancelled, "cancelled", "cancelled"),
                        (failed && !old, "waiting", "failed_start"),
                        (failed && concern && !closed, "other", "rest"),
                        (failed, "done", "failed_start"),
                        (!closed && state == "needs_you", "waiting", "agent_asks"),
                        (
                            !closed && matches!(review, "needs_user" | "user_check"),
                            "waiting",
                            "owner_decides",
                        ),
                        (!closed && state == "working", "working", "agent_running"),
                        (closed && concern && !old && !seen, "just_done", "closed"),
                        (closed, "done", "closed"),
                        (review == "parked" && (!pr || live && !concern), "pr", "parked"),
                        (!concern && review == "accepted", "done", "accepted"),
                        (!concern && live, "just_done", "finished_unseen"),
                        (
                            review == "pending_review" || state == "unread" && !seen && review != "parked",
                            "just_done",
                            "finished_unseen",
                        ),
                        (pr, "pr", "pr_open"),
                        (old && !concern, "shelved", "stale"),
                        (state == "unread" && !concern, "check", "seen"),
                        (true, "other", "rest"),
                    ];
                    let (_, section, rule) = eligible.into_iter().find(|v| v.0).unwrap();
                    assert_eq!(got, json!({"section":section,"rule":rule,"last":at}), "{t} {state}");
                    winners.insert(rule);
                    n += 1;
                }
            }
        }
    }
    assert_eq!((n, winners.len()), (4608, 13)); // Rule 1a needs a list, not a single task.
}

#[test]
fn session_matrix_release_missing_fallback_error_and_reset_grace() {
    let mut n = 0;
    for (facts, section) in [
        (json!({"state":"idle"}), "other"),
        (json!({"state":"working"}), "working"),
        (json!({"state":"needs_you"}), "waiting"),
        (json!({"state":"unread"}), "just_done"),
        (json!({"state":"idle","turn_error":"failure"}), "waiting"),
        (
            json!({"state":"idle","turn_error":"failure","work":{"phase":"blocked","on":"user","deferred":true}}),
            "other",
        ),
        (
            json!({"state":"idle","turn_error":"limit","turn_error_kind":"usage_limit","turn_error_resets_at":"2026-11-10T11:50:00Z"}),
            "other",
        ),
        (
            json!({"state":"idle","turn_error":"limit","turn_error_kind":"usage_limit","work":{"phase":"blocked","on":"user","resets_at":"2026-11-10T11:49:59.999Z"}}),
            "waiting",
        ),
        (
            json!({"state":"idle","work":{"phase":"blocked","on":"external"}}),
            "working",
        ),
        (json!({"pending_interactions":1}), "waiting"),
        (json!({"status":"offline"}), "other"),
        (json!({"state":"idle","starting":true}), "working"),
    ] {
        for binding in ["active", "released", "missing", "failed"] {
            let mut t = todo("t", EARLIER);
            let mut a = agent();
            let mut s = json!({"machine_id":"m","session_id":"s","status":"idle","updated_at":RECENT});
            s.as_object_mut().unwrap().extend(facts.as_object().unwrap().clone());
            match binding {
                "released" => a["released_at"] = json!(RECENT),
                "missing" => s["machine_id"] = json!("different"),
                "failed" => a["start_error"] = json!("offline"),
                _ => {}
            }
            t["agents"] = json!([a]);
            let got = matrix("triage", json!({"now":NOW,"todo":t,"sessions":[s]}));
            assert_eq!(
                got["section"],
                if binding == "active" { section } else { "other" },
                "{s} {a}"
            );
            let last = if matches!(binding, "released" | "missing") {
                EARLIER
            } else {
                RECENT
            };
            assert_eq!(got["last"], last);
            n += 1;
        }
    }
    assert_eq!(n, 48);
}

#[test]
fn supersession_matrix_only_real_work_covers_a_failed_start() {
    let mut n = 0;
    for key in ["none", "plan", "title", "pr", "issue"] {
        for replacement in [
            "active",
            "deferred",
            "expired",
            "closed",
            "cancelled",
            "failure",
            "concern",
            "reported",
        ] {
            for bits in 0..8 {
                let [quiet, include, reverse] = [1, 2, 4].map(|mask| bits & mask != 0);
                let mut f = todo("f", RECENT);
                f["start_error"] = json!("offline");
                f["done_at"] = json!(RECENT);
                let mut b = todo("b", EARLIER);
                b["quiet"] = json!(quiet);
                match key {
                    "plan" => {
                        f["plan_id"] = json!("p");
                        b["plan_id"] = json!("p");
                    }
                    "title" => {
                        f["title"] = json!("Try again!");
                        b["title"] = json!("try AGAIN");
                    }
                    "pr" => {
                        f["pr_url"] = json!(PR);
                        b["pr_url"] = json!(format!("{PR}/?q"));
                    }
                    "issue" => {
                        f["title"] = json!("Fix #123");
                        b["title"] = json!("Test #123");
                    }
                    _ => {}
                }
                let finished = matches!(replacement, "closed" | "reported");
                if finished || matches!(replacement, "failure" | "cancelled") {
                    b["done_at"] = json!(EARLIER);
                }
                match replacement {
                    "cancelled" => b["done_by"] = json!("cancelled"),
                    "failure" => b["start_error"] = json!("offline"),
                    "concern" | "reported" => b["kind"] = json!("concern"),
                    "deferred" => b["someday_until"] = json!("2026-11-11T00:00:00Z"),
                    "expired" => b["someday_until"] = json!(NOW),
                    _ => {}
                }
                let todos = if reverse { json!([b, f]) } else { json!([f, b]) };
                let got = matrix("groups", list(todos, json!([]), include));
                let visible = include || !quiet;
                let covered = visible
                    && (finished && key != "none"
                        || matches!(replacement, "active" | "expired") && matches!(key, "title" | "pr" | "issue"));
                let cancelled = usize::from(visible && replacement == "cancelled");
                let done = usize::from(visible && finished) + usize::from(covered);
                let ids: &[&str] = if visible { &["b", "f"] } else { &["f"] };
                check_groups(&got, ids, [ids.len() - cancelled - done, 0, done, cancelled]);
                let section = match (covered, replacement) {
                    (true, "reported") => "just_done",
                    (true, _) => "done",
                    _ => "waiting",
                };
                let row = if covered && finished {
                    json!(["b", "f"])
                } else if visible && replacement == "failure" && key != "none" {
                    json!(["f", "b"])
                } else {
                    json!(["f"])
                };
                assert_eq!(got["sections"][section][0], row, "{key}/{replacement}/{bits}: {got}");
                n += 1;
            }
        }
    }
    assert_eq!(n, 320);
}

#[test]
fn grouping_matrix_separates_lifecycles_and_orders_leaders_not_counts() {
    // Name, placement, lifecycle partition and individual header bucket, in urgency order.
    let states = [
        ("running", "working", "open", 0),
        ("ordinary", "other", "open", 0),
        ("concern", "other", "solo", 0),
        ("report", "just_done", "closed", 2),
        ("inactive", "shelved", "open", 1),
        ("complete", "done", "closed", 2),
        ("cancel", "cancelled", "cancelled", 3),
    ];
    let item = |id, kind| {
        let mut t = todo(id, if kind == "inactive" { STALE } else { RECENT });
        t["title"] = json!("Common title");
        if matches!(kind, "concern" | "report") {
            t["kind"] = json!("concern");
        }
        if matches!(kind, "complete" | "report" | "cancel") {
            t["done_at"] = json!(RECENT);
        }
        if kind == "cancel" {
            t["cancelled_at"] = json!(RECENT);
        }
        if kind == "running" {
            t["agents"] = json!([agent()]);
        }
        t
    };
    let mut n = 0;
    for (i, (a, sa, side_a, bucket_a)) in states.into_iter().enumerate() {
        for (j, (b, sb, side_b, bucket_b)) in states.into_iter().enumerate() {
            let (left, right) = (item("a", a), item("b", b));
            let mut counts = [0; 4];
            counts[bucket_a] += 1;
            counts[bucket_b] += 1;
            let mut want = json!({});
            if side_a == side_b && side_a != "solo" {
                if i <= j {
                    want[sa] = json!([["a", "b"]]);
                } else {
                    want[sb] = json!([["b", "a"]]);
                }
            } else if sa == sb {
                want[sa] = json!([["a"], ["b"]]);
            } else {
                want[sa] = json!([["a"]]);
                want[sb] = json!([["b"]]);
            }
            for pair in [json!([left, right]), json!([right, left])] {
                let got = matrix("groups", list(pair, json!([session("working", RECENT)]), true));
                check_groups(&got, &["a", "b"], counts);
                assert_eq!(got["sections"], want, "{a}/{b}");
                n += 1;
            }
        }
    }
    assert_eq!(n, 98);
}

#[test]
fn transitive_cover_and_rows_survive_permutations_but_not_a_filtered_bridge() {
    let mut a = todo("a", RECENT);
    let mut b = todo("b", EARLIER);
    let mut c = todo("c", EARLIER);
    for t in [&mut a, &mut b] {
        t["title"] = json!("#41");
        t["start_error"] = json!("offline");
        t["done_at"] = t["updated_at"].clone();
    }
    b["quiet"] = json!(true);
    b["pr_url"] = json!(PR);
    c["pr_url"] = json!(PR);
    let mut n = 0;
    for closed in [false, true] {
        if closed {
            c["done_at"] = json!(EARLIER);
        }
        for include in [false, true] {
            let expected = match (include, closed) {
                (true, true) => json!({"done":[["c","a","b"]]}),
                (true, false) => json!({"other":[["c"]],"done":[["a","b"]]}),
                (false, true) => json!({"waiting":[["a"]],"done":[["c"]]}),
                (false, false) => json!({"waiting":[["a"]],"other":[["c"]]}),
            };
            for order in [
                [&a, &b, &c],
                [&a, &c, &b],
                [&b, &a, &c],
                [&b, &c, &a],
                [&c, &a, &b],
                [&c, &b, &a],
            ] {
                let got = matrix("groups", list(json!(order), json!([]), include));
                assert_eq!(got["sections"], expected);
                n += 1;
            }
        }
    }
    assert_eq!(n, 24);
}

#[test]
fn related_matrix_first_ascii_issue_boundary_unicode_length_and_key_order() {
    let mut n = 0;
    for digits in ["1", "12", "1234567", "12345678"] {
        for suffix in ["x", "_", "!", "。"] {
            for plan in ["", "plan"] {
                let mut t = todo("t", RECENT);
                t["title"] = json!(format!("#{digits}{suffix} #42 • A-b CDEF"));
                t["pr_url"] = json!("  https://Example.com/app/pull/41///#discussion  ");
                t["plan_id"] = json!(plan);
                let issue = if matches!(suffix, "!" | "。") && (2..=7).contains(&digits.len()) {
                    digits
                } else {
                    "42"
                };
                let letter = if suffix == "x" { "x" } else { "" };
                let mut keys = vec![
                    format!("pr:{PR}"),
                    format!("issue:{issue}"),
                    format!("title:{digits}{letter}42abcdef"),
                ];
                if !plan.is_empty() {
                    keys.push("plan:plan".into());
                }
                assert_eq!(matrix("related", json!({"todo":t})), json!({"keys":keys}));
                n += 1;
            }
        }
    }
    for len in 0..=7 {
        let title = "𐀀".repeat(len);
        let mut t = todo("t", RECENT);
        t["title"] = json!(format!("{title} + !"));
        let want = if len < 6 {
            json!([])
        } else {
            json!([format!("title:{title}")])
        };
        assert_eq!(matrix("related", json!({"todo":t}))["keys"], want);
        n += 1;
    }
    assert_eq!(n, 40);
}

#[test]
fn clock_matrix_utc_due_day_restore_report_and_pr_freshness() {
    let mut n = 0;
    for (now, past_day) in [
        ("2026-11-11T07:59:58.999+08:00", false),
        ("2026-11-11T07:59:59+08:00", false),
        ("2026-11-11T07:59:59.001+08:00", true),
    ] {
        for (due, past) in [
            (None, past_day),
            (Some(RECENT), true),
            (Some("2026-11-11T00:00:00Z"), false),
        ] {
            let mut t = todo("due", STALE);
            t["due_date"] = json!("2026-11-10");
            t["due_at"] = json!(due);
            let got = matrix("triage", json!({"now":now,"sessions":[],"todo":t}));
            assert_eq!(got["rule"], if past { "stale" } else { "rest" });
            n += 1;
        }
    }
    for (at, fresh) in [
        ("2026-11-08T12:00:00.001Z", true),
        (STALE, false),
        ("2026-11-08T11:59:59.999Z", false),
    ] {
        let t = todo("restore", "2026-11-01T00:00:00Z");
        let got = matrix("triage", json!({"now":NOW,"sessions":[],"todo":t,"restored_at":at}));
        assert_eq!(got["rule"], if fresh { "rest" } else { "stale" });
        assert_eq!(got["last"], at);
        n += 1;
    }
    for (at, fresh) in [("2026-11-09T12:00:00.001Z", true), ("2026-11-09T12:00:00Z", false)] {
        for seen in [true, false] {
            let mut t = todo("report", RECENT); // A later edit cannot reset the report's own clock.
            t["kind"] = json!("concern");
            t["done_at"] = json!(at);
            if seen {
                t["seen_at"] = json!(at);
            }
            let got = matrix("triage", json!({"now":NOW,"sessions":[],"todo":t}));
            assert_eq!(got["section"], if fresh && !seen { "just_done" } else { "done" });
            assert_eq!(got["last"], RECENT);
            n += 1;
        }
    }
    for (checked, fresh) in [
        (NOW, true),
        ("2026-11-10T11:45:00Z", true),
        ("2026-11-10T11:44:59.999Z", false),
        ("2026-11-10T12:00:00.001Z", false),
    ] {
        for slot in ["current", "mismatch", "earlier", "duplicate"] {
            for draft in [false, true] {
                let mut t = todo("review", RECENT);
                t["pr_url"] = json!(PR);
                let url = if matches!(slot, "current" | "duplicate") {
                    format!("{PR}/?q")
                } else {
                    format!("{PR}2")
                };
                let facts = json!({"url":url,"state":"open","checked_at":checked,"draft":draft});
                if matches!(slot, "current" | "mismatch") {
                    t["pr_status"] = facts;
                } else {
                    t["other_prs"] = json!([facts]);
                }
                let got = matrix("triage", json!({"now":NOW,"sessions":[],"todo":t}));
                let waiting = fresh && !draft && matches!(slot, "current" | "earlier");
                assert_eq!(got["section"], if waiting { "pr" } else { "other" }, "{t}");
                n += 1;
            }
        }
    }
    assert_eq!(n, 48);
}

#[test]
fn activity_keeps_nanoseconds_and_ignores_released_or_dismissed_sessions() {
    let mut t = todo("t", STALE);
    t["agents"] = json!([agent()]);
    let mut s = session("unread", STALE);
    s["state_since"] = json!("2026-11-08T07:00:00.000000001-05:00");
    t["seen_at"] = json!(STALE);
    let mut req = request("triage", &json!({"now":NOW,"sessions":[s],"todo":t}));
    let got = run(&req).unwrap();
    assert_eq!(
        got,
        json!({"rule":"finished_unseen","section":"just_done","last":"2026-11-08T12:00:00.000000001Z"})
    );
    req["input"]["todo"]["seen_at"] = got["last"].clone();
    assert_eq!(run(&req).unwrap()["rule"], "seen");
    for marker in ["released_at", "dismissed_at"] {
        let mut inactive = req.clone();
        inactive["input"]["todo"]["agents"][0][marker] = json!(RECENT);
        inactive["input"]["todo"]["origin"] = json!("");
        let got = run(&inactive).unwrap();
        assert_eq!(got["last"], STALE);
        assert_eq!(got["rule"], if marker == "released_at" { "stale" } else { "rest" });
    }
}

#[test]
fn a_groups_newest_member_orders_the_row_but_does_not_outrank_urgency() {
    let mut leader = todo("lead", EARLIER);
    leader["agents"] = json!([agent()]);
    leader["plan_id"] = json!("pair");
    let mut sibling = todo("sibling", NOW);
    sibling["plan_id"] = json!("pair");
    let mut single = todo("alone", RECENT);
    single["agents"] = json!([agent()]);
    let inputs = list(
        json!([single, sibling, leader]),
        json!([session("working", EARLIER)]),
        true,
    );
    let got = matrix("groups", inputs);
    assert_eq!(got["sections"], json!({"working":[["lead","sibling"],["alone"]]}));
    check_groups(&got, &["alone", "lead", "sibling"], [3, 0, 0, 0]);
}

#[test]
fn retry_matrix_pins_both_readers_when_the_legacy_hub_and_web_disagree() {
    // Both inputs have a start_error and a failure timestamp. The legacy hub can still treat
    // the earlier round as active coverage, but never as a completed plan sibling.
    let mut differences = 0;
    for bits in 0..8 {
        let [recent, initial, plan_only] = [4, 2, 1].map(|mask| bits & mask != 0);
        let at = if recent { EARLIER } else { "2026-11-01T11:00:00.000Z" };
        let mut f = todo("f", RECENT);
        let mut r = todo("r", at);
        for t in [&mut f, &mut r] {
            t["title"] = json!("Fix login crash");
            t["plan_id"] = json!("x");
            t["done_at"] = t["updated_at"].clone();
            t["start_error"] = json!("offline");
        }
        if plan_only {
            r["title"] = json!("Follow-up");
        }
        if !initial {
            r["agents"] = json!([{"machine_id":"m", "session_id":"s", "released_at":"2026-11-01T10:00:00Z"}]);
        }
        let mut got = matrix("groups", list(json!([f, r]), json!([]), true));
        let legacy = got.as_object_mut().unwrap().remove("hub_legacy");
        let rows = |sections: Value, open: usize| {
            json!({
                "sections":sections, "open":open, "shelved":0, "finished":2-open, "cancelled":0
            })
        };
        let web = if recent {
            rows(json!({"waiting":[["f","r"]]}), 2)
        } else {
            rows(json!({"waiting":[["f"]], "done":[["r"]]}), 1)
        };
        let hub = if !initial && !plan_only {
            if recent {
                rows(json!({"waiting":[["r","f"]]}), 1)
            } else {
                rows(json!({"done":[["r","f"]]}), 0)
            }
        } else {
            rows(json!({"waiting":[["f","r"]]}), 1 + usize::from(recent))
        };
        assert_eq!(got, web, "{bits}");
        assert_eq!(legacy.is_some(), hub != web, "{bits}");
        differences += usize::from(legacy.is_some());
        assert_eq!(legacy.unwrap_or(got), hub, "{bits}");
    }
    assert_eq!(differences, 5);
}

#[test]
fn nil_nested_slices_are_empty_but_malformed_records_and_unrenderable_activity_fail() {
    let mut t = todo("t", RECENT);
    t["agents"] = Value::Null;
    t["other_prs"] = Value::Null;
    t["supervision"] = json!({"state":"", "reviews":null});
    let good = request("triage", &json!({"now":NOW,"todo":t,"sessions":[]}));
    assert_eq!(
        run(&good).unwrap(),
        json!({"section":"other","rule":"rest","last":RECENT})
    );
    for path in [
        "/input/todo/agents",
        "/input/todo/other_prs",
        "/input/todo/supervision/reviews",
    ] {
        let mut bad = good.clone();
        *bad.pointer_mut(path).unwrap() = json!({});
        assert!(run(&bad).is_err());
    }
    for outside in ["9999-12-31T23:59:59-01:00", "0000-01-01T00:00:00+01:00"] {
        let input: Input = serde_json::from_value(request(
            "triage",
            &json!({
                "now":NOW, "sessions":[], "todo":todo("t",outside)
            }),
        ))
        .unwrap();
        assert!(project(&input).is_err());
    }
}
