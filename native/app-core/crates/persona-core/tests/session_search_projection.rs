//! Complete runtime-session hits, not a search over the transcript. Only the query and the five
//! shared context fields enter the projection; the manifest contains names, never answers.

use std::collections::BTreeSet;

use persona_core::session_search::{Input, project};
use serde_json::{Value, json};

fn run(input: &Value) -> Result<Value, String> {
    let snapshot: Input = serde_json::from_value(input.clone()).map_err(|e| e.to_string())?;
    Ok(serde_json::to_value(project(&snapshot)?).unwrap())
}

fn snapshot(query: &str, sessions: Value) -> Value {
    json!({
        "query": query, "now": "2026-01-02T17:45:00+05:45", "sessions": sessions,
        "machines": [], "pins": {"sessions": [], "spaces": []}, "interactions": []
    })
}

fn hit(machine: &str, session: &str, score: u8) -> Value {
    json!({"machine_id": machine, "session_id": session, "score": score})
}

fn check_row(row: &Value, checks: &[(&str, u8)]) {
    for &(query, score) in checks {
        let wanted = if score == 0 {
            json!([])
        } else {
            json!([hit("m", "s", score)])
        };
        let got = run(&snapshot(query, json!([row]))).unwrap();
        assert_eq!(got, wanted, "{query:?} on {row}");
    }
}

#[test]
fn exact_manifest_and_all_ordered_hits() {
    let manifest: Vec<String> =
        serde_json::from_str(include_str!("../../../tests/session_search_manifest.json")).unwrap();
    assert_eq!(manifest.len(), 32);
    assert_eq!(manifest.iter().collect::<BTreeSet<_>>().len(), 32);
    let mut input: Value =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/session-search/cases.json")).unwrap();
    let cases = input.as_object_mut().unwrap().remove("cases").unwrap();
    let cases = cases.as_array().unwrap();
    assert_eq!(cases.len(), manifest.len());
    let mut hits = 0;
    let mut empty = 0;
    for (c, name) in cases.iter().zip(manifest) {
        assert_eq!(c["name"], name);
        for field in ["name", "source", "description"] {
            assert!(!c[field].as_str().unwrap().trim().is_empty());
        }
        assert_eq!(c["query"], c["input"]["query"]);
        input["query"] = c["input"]["query"].clone();
        let actual = run(&input).unwrap_or_else(|e| panic!("{name}: {e}"));
        assert_eq!(actual, c["expected"], "{name}");
        let n = actual.as_array().unwrap().len();
        hits += n;
        empty += usize::from(n == 0);
        if n > 0 {
            for (key, wrong) in [
                ("machine_id", json!("other")),
                ("session_id", json!("other")),
                ("score", json!(0)),
                ("extra", json!(true)),
            ] {
                let mut bad = c["expected"].clone();
                bad[0][key] = wrong;
                assert_ne!(actual, bad, "{name}: {key}");
            }
        }
        if n > 1 {
            let mut wrong = c["expected"].clone();
            wrong.as_array_mut().unwrap().swap(0, 1);
            assert_ne!(actual, wrong, "{name}: wrong tie or score order");
        }
    }
    assert_eq!((hits, empty), (44, 4));
}

#[test]
fn rejects_malformed_input_even_for_nonmatching_rows() {
    let row = json!({"machine_id":"m", "session_id":"s", "status":"idle"});
    let good = snapshot("machine:none", json!([row]));
    assert_eq!(run(&good).unwrap(), json!([]));
    assert_eq!(run(&snapshot("", json!([]))).unwrap(), json!([]));
    let positional = json!(["q", good["now"], [], good["pins"], [], []]);
    assert!(run(&positional).is_err());
    assert!(serde_json::from_str::<Input>(&positional.to_string()).is_err());
    for missing in good.as_object().unwrap().keys() {
        let mut bad = good.clone();
        bad.as_object_mut().unwrap().remove(missing);
        assert!(run(&bad).is_err(), "missing {missing}");
    }
    let card = json!({"id":"request", "machine_id":"m", "session_id":"s"});
    for (field, value) in [
        ("expected", json!([])),
        ("cases", json!([])),
        ("query", json!(null)),
        ("query", json!(1)),
        ("now", json!("2026-02-29T12:00:00Z")),
        ("now", json!("2026-01-02T00:00:00+24:00")),
        ("machines", json!([["m", "name", "", ""]])),
        ("pins", json!([[], []])),
        ("interactions", json!([["id", "m", "s", null, null]])),
        ("sessions", json!([["m", "s", null, null, "idle"]])),
        ("sessions", json!([{}, row])),
        ("sessions", json!([row, row])),
        ("sessions", json!({})),
        ("machines", json!([{"id":" "}])),
        ("machines", json!([{"id":"m"},{"id":"m"}])),
        ("pins", json!({})),
        ("pins", json!({"sessions":["m/"]})),
        ("pins", json!({"sessions":["no-prefix"]})),
        ("interactions", json!([card, card])),
        ("interactions", json!([{"id":"request"}])),
        (
            "interactions",
            json!([{"id":"r","machine_id":"m","session_id":"s","folded_under_machine_id":"x"}]),
        ),
    ] {
        let mut bad = good.clone();
        bad[field] = value;
        assert!(run(&bad).is_err(), "{bad}");
    }
    for (field, value) in [
        ("updated_at", json!("not a date")),
        ("state_since", json!("2026-01-01T00:00:00+01:60")),
        ("machine_id", json!("x/y")),
        ("session_id", json!("\t")),
        ("title", json!(88)),
        ("space_kind", json!([])),
        ("host", json!(true)),
        ("slot_id", json!(3)),
        ("tab_id", json!({})),
        ("slot_name", json!(false)),
        ("bot", json!([true])),
        ("bot", json!({"untitled":1})),
        ("locallySeen", json!("true")),
        ("start_error_code", json!(42)),
        ("turn_error_kind", json!({})),
        ("status", json!("")),
        ("goal", json!({"objective":3})),
        ("goal", json!(["not an object"])),
        ("view", json!(["idle", null, null, 40])),
        ("work", json!(["done", "line", null])),
        ("work", json!(true)),
        ("pending_interactions", json!(-1)),
        ("last_text", json!([])),
    ] {
        let mut bad = good.clone();
        bad["sessions"][0][field] = value;
        assert!(run(&bad).is_err(), "{bad}");
    }
}

#[test]
fn scores_use_a_joined_title_phrase_then_all_words_across_fields() {
    let row = json!({
        "machine_id":"m", "session_id":"s", "state":"idle", "title":"  Parser rewrite  ",
        "cwd":"C:\\work\\local\\", "repo_root":"C:\\src\\Sample\\", "slot_name":"green",
        "space_name":"café", "asks":"request", "todo":{"title":"ticket"}, "last_text":"A **Socket** closed",
        "branch":"retry-fix", "activity":"phase", "ignored_future_field":true
    });
    check_row(
        &row,
        &[
            ("\t\u{a0}", 6),
            ("PARSER\tmachine:M\u{3000}REW", 105),
            ("ReWRiTe", 85),
            ("rewrite parser", 65),
            ("green LOCAL CAFÉ sample", 65),
            ("local closed ticket phase", 45),
            ("ticket request retry-fix socket", 45),
            ("work", 45),
            ("work ticket nothing", 0),
            ("project:sample", 35),
            ("path:c:\\work", 35),
            ("cwd:src", 0),
            ("machine:m REWRITE machine:b", 85),
            ("is:working", 0),
            ("parser missing", 0),
            ("closedphase", 0),
        ],
    );
    let literal = json!({"machine_id":"m", "session_id":"s", "state":"future", "status":"working",
        "title":"state:future is:unknown after:meeting :empty ratio:3:2 machine: pinned error"});
    check_row(
        &literal,
        &[
            ("state:future", 105),
            ("is:UNKNOWN", 85),
            ("after:meeting", 85),
            (":empty", 85),
            ("ratio:3:2", 85),
            ("machine:", 85),
            ("pinned error", 85),
            ("status:unknown", 35),
            ("state:working", 0),
        ],
    );
}

#[test]
fn day_aliases_are_inclusive_at_the_nanosecond_and_last_valid_window_wins() {
    for (alias, day) in [
        ("24h", "2026-01-01"),
        ("1d", "2026-01-01"),
        ("2d", "2026-01-01"),
        ("48h", "2026-01-01"),
        ("7d", "2025-12-26"),
        ("1w", "2025-12-26"),
        ("30d", "2025-12-03"),
        ("1m", "2025-12-03"),
    ] {
        for key in ["AFTER", "since", "updated"] {
            for field in ["updated_at", "state_since"] {
                let mut row = json!({"machine_id":"m", "session_id":"s", "status":"offline"});
                let query = format!("{key}:{alias}");
                check_row(&row, &[(&query, 0)]);
                row[field] = json!(format!("{day}T08:30:00-03:30"));
                check_row(&row, &[(&query, 30)]);
                row[field] = json!(format!("{day}T11:59:59.999999999Z"));
                check_row(&row, &[(&query, 0)]);
            }
        }
    }
    let row = json!({"machine_id":"m", "session_id":"s", "state":"idle", "updated_at":"2025-12-31T19:00:00Z",
        "state_since":"2026-01-02T12:00:01Z", "title":"since:never"});
    check_row(
        &row,
        &[
            ("since:1w updated:48h", 0),
            ("since:2d after:7d", 35),
            ("since:48h since:never", 0),
        ],
    );
}

#[test]
fn ranking_uses_utc_nanoseconds_then_the_escaped_utf8_tuple_not_input_order() {
    let ids = ["a!", "a", "aA", "a&", "a<", "az", "é", "\u{e000}", "🦀"];
    let mut rows: Vec<_> = ids
        .iter()
        .map(|id| {
            json!({
                "machine_id":"m", "session_id":id, "state":"idle",
                "updated_at":"2026-01-02T11:00:00.000000001-01:00"
            })
        })
        .collect();
    rows.push(
        json!({"machine_id":"m", "session_id":"z", "state":"idle", "updated_at":"2026-01-02T12:00:00.000000002Z"}),
    );
    rows.push(json!({"machine_id":"m", "session_id":"0", "state":"idle", "state_since":"2026-01-03T00:00:00Z"}));
    let mut expected = vec![hit("m", "z", 35)];
    expected.extend(ids.map(|id| hit("m", id, 35)));
    expected.push(hit("m", "0", 35));
    rows.reverse();
    for _ in 0..rows.len() {
        rows.rotate_left(1);
        assert_eq!(run(&snapshot("machine:m", json!(rows))).unwrap(), json!(expected));
    }
}

#[test]
fn every_machine_and_state_subset_is_or_within_and_across_dimensions() {
    // Fixed four-row truth table, all 16 subsets of conditions, both row orders and every key spelling.
    let rows = [("a", "idle"), ("b", "idle"), ("a", "offline"), ("b", "offline")];
    for machine_key in ["machine", "host"] {
        for state_key in ["state", "status", "is"] {
            for mask in 0..16 {
                let conditions = [
                    format!("{machine_key}:a"),
                    format!("{machine_key}:b"),
                    format!("{state_key}:idle"),
                    format!("{state_key}:offline"),
                ];
                let query = conditions
                    .iter()
                    .enumerate()
                    .filter_map(|(i, c)| (mask & (1 << i) != 0).then_some(c.as_str()))
                    .collect::<Vec<_>>()
                    .join(" ");
                let mut sessions = Vec::new();
                let mut expected = Vec::new();
                for (i, (mid, state)) in rows.iter().enumerate() {
                    sessions.push(json!({"machine_id":mid,"session_id":state,"state":state}));
                    if (mask & 3 == 0 || mask & (1 << (i % 2)) != 0) && (mask & 12 == 0 || mask & (4 << (i / 2)) != 0) {
                        expected.push(hit(
                            mid,
                            state,
                            (if mask == 0 { 1 } else { 30 }) + if i < 2 { 5 } else { 0 },
                        ));
                    }
                }
                for _ in 0..2 {
                    sessions.reverse();
                    assert_eq!(
                        run(&snapshot(&query, json!(sessions))).unwrap(),
                        json!(expected),
                        "{query}"
                    );
                }
            }
        }
    }
}

#[test]
fn pins_and_pending_cards_belong_to_the_exact_machine_and_folded_parent() {
    let mut input = snapshot(
        "",
        json!([
            {"machine_id":"a", "session_id":"p/1", "state":"idle"},
            {"machine_id":"b", "session_id":"p/1", "state":"idle"},
            {"machine_id":"b", "session_id":"child", "state":"working"}
        ]),
    );
    input["machines"] =
        json!([{"id":"a", "name":"Office", "hub_id":"h1", "hub_name":"Blue"}, {"id":"b", "hub_id":"h2"}]);
    input["pins"] = json!({"sessions":["a/p/1"],"spaces":["b/p/1"]});
    input["interactions"] = json!([
        {"machine_id":"b", "session_id":"child", "id":"ask", "folded_under":"p/1", "folded_under_machine_id":"a"},
        {"machine_id":"a", "session_id":"", "id":"outside"}
    ]);
    for condition in ["error", "failed", "errors", "blocked", "pin", "pinned"] {
        input["query"] = json!(format!("is:{condition}"));
        assert_eq!(run(&input).unwrap(), json!([hit("a", "p/1", 35)]));
    }
    input["query"] = json!("is:pinned is:error host:blue office");
    assert_eq!(run(&input).unwrap(), json!([hit("a", "p/1", 65)]));
    input["interactions"][0]
        .as_object_mut()
        .unwrap()
        .remove("folded_under_machine_id");
    assert_eq!(run(&input).unwrap(), json!([]));
    input["query"] = json!("is:error host:h2");
    assert_eq!(run(&input).unwrap(), json!([hit("b", "p/1", 35)]));
}

#[test]
fn harness_aliases_labels_and_raw_model_operators_have_separate_matching_rules() {
    let mut row = json!({"machine_id":"m","session_id":"s","state":"idle","model":"CLAUDE-Opus-5-5-20260101[1m]"});
    for (agent, id) in [
        ("claude-code", "claude"),
        ("claudecode", "claude"),
        ("codex-cli", "codex"),
        ("gemini-cli", "gemini"),
        ("pi-web", "pi"),
        ("cursor-agent", "cursor"),
        ("opencode", "opencode"),
    ] {
        row["agent"] = json!(agent);
        for key in ["harness", "agent", "launcher"] {
            check_row(&row, &[(&format!("{key}:missing {key}:{id} model:bad model:5.5"), 35)]);
        }
    }
    check_row(
        &row,
        &[
            ("model:claude-opus-5-5", 35),
            ("claude-opus", 0),
            ("opus 5.5", 45),
            ("20260101", 0),
        ],
    );
    row["model"] = json!("gemini-3");
    check_row(&row, &[("gemini-3", 0), ("model:gemini-3", 35), ("gemini 3", 45)]);
    row["model"] = json!("route/claude-3-5-sonnet-20241022[1m]");
    check_row(
        &row,
        &[
            ("route", 0),
            ("model:route", 35),
            ("model:3.5", 35),
            ("1m", 0),
            ("sonnet 3.5", 45),
        ],
    );
    row["source_kind"] = json!("codex_history");
    check_row(&row, &[("harness:codex", 35), ("harness:opencode", 0)]);
    let mut launcher = json!({"machine_id":"m","session_id":"s","state":"offline","agent":"paseo","launcher":"trae-cli","agent_label":"Paseo","agent_name":"Team relay"});
    check_row(
        &launcher,
        &[
            ("agent:trae", 0),
            ("launcher:traecli", 30),
            ("harness:traex", 30),
            ("agent:relay", 30),
            ("traecli", 40),
        ],
    );
    launcher["agent"] = json!("trae");
    check_row(&launcher, &[("agent:trae", 30), ("launcher:traecli", 0)]);
}

#[test]
fn interrupted_legacy_rows_are_idle_unless_a_card_or_explicit_state_takes_precedence() {
    let mut row = json!({"machine_id":"m", "session_id":"s", "status":"interrupted"});
    check_row(
        &row,
        &[
            ("state:idle", 35),
            ("is:idle", 35),
            ("status:unknown", 0),
            ("is:error", 0),
        ],
    );
    row["pending_interactions"] = json!(1);
    check_row(&row, &[("state:idle", 0), ("is:needs_you", 35), ("is:error", 35)]);
    row["state"] = json!("offline");
    check_row(&row, &[("is:idle", 0), ("status:offline", 30)]);
    row["view"] = json!({"phase":"working", "rank":30});
    check_row(&row, &[("state:working", 35), ("status:offline", 0)]);
    let future = json!({"machine_id":"m", "session_id":"s", "status":"future"});
    check_row(&future, &[("state:unknown", 35), ("state:idle", 0)]);
}

#[test]
fn web_compat_ranked_snapshots() {
    let doc: Value = serde_json::from_str(include_str!(
        "../../../../../spec/fixtures/session-search/web-compat.json"
    ))
    .unwrap();
    let cases = doc["cases"].as_array().unwrap();
    let names = ["legacy_offline_errors", "herdr_display_titles"];
    assert_eq!(cases.len(), names.len());
    for (case, name) in cases.iter().zip(names) {
        assert_eq!(case["name"], name);
        assert_eq!(run(&case["input"]).unwrap(), case["expected"], "{name}");
    }
}

fn check_activity(row: &Value, expected: &str) {
    let bonus = if expected == "offline" { 0 } else { 5 };
    for state in ["idle", "offline", "needs_you", "working", "unread", "unknown"] {
        let score = if state == expected { 30 + bonus } else { 0 };
        check_row(row, &[(&format!("state:{state}"), score)]);
    }
    check_row(row, &[("", 1 + bonus)]);
}

#[test]
fn web_compat_legacy_errors_only_override_passive_host_activity() {
    // Expected activity without / with a failure, independently of the search decoder.
    for (status, normal, failed) in [
        ("offline", "offline", "idle"),
        ("done", "unread", "idle"),
        ("future", "unknown", "idle"),
        ("interrupted", "idle", "idle"),
        ("idle", "idle", "idle"),
        ("blocked", "needs_you", "needs_you"),
        ("working", "working", "working"),
    ] {
        for (errors, failure) in [
            (json!({"start_error":"refused"}), true),
            (json!({"start_error_code":"unavailable"}), true),
            (json!({"turn_error":"retry"}), true),
            (json!({"turn_error":"retry","turn_error_kind":"usage_limit"}), true),
            (json!({"turn_error":" ","turn_error_kind":"Stopped"}), true),
            (json!({"turn_error":"cancel","turn_error_kind":"stopped"}), false),
            (
                json!({"start_error":"x","turn_error":"cancel","turn_error_kind":"stopped"}),
                true,
            ),
            (json!({"turn_error_kind":"transient","turn_error_code":"retry"}), false),
            (json!({"start_error":"","start_error_code":"","turn_error":""}), false),
            (json!({}), false),
        ] {
            for pending in [0, 2] {
                let mut row = errors.clone();
                row["machine_id"] = json!("m");
                row["session_id"] = json!("s");
                row["status"] = json!(status);
                row["pending_interactions"] = json!(pending);
                let inferred = if pending > 0 {
                    "needs_you"
                } else if failure {
                    failed
                } else {
                    normal
                };
                check_activity(&row, inferred);
                row["state"] = Value::Null;
                check_activity(&row, inferred);
                for explicit in ["offline", "unread", "working", "unknown"] {
                    row["state"] = json!(explicit);
                    check_activity(&row, explicit);
                }
                row["view"] = json!({"phase":"working", "rank":30});
                check_activity(&row, "working");
                row["view"] = json!({"phase":"idle", "rank":42, "reason":{"kind":"not_running"}});
                check_activity(&row, "offline");
            }
        }
    }
}

#[test]
fn web_compat_error_evidence_is_not_the_activity_state() {
    let mut row = json!({"machine_id":"m", "session_id":"s", "status":"offline", "start_error_code":"refused"});
    check_row(&row, &[("is:error", 0), ("is:idle", 35)]);
    row["start_error_code"] = Value::Null;
    row["turn_error"] = json!("cancelled");
    row["turn_error_kind"] = json!("stopped");
    check_row(&row, &[("is:error", 30), ("status:offline", 30)]);
    row["state"] = json!("");
    check_activity(&row, "unknown");
    row["turn_error_kind"] = Value::Null;
    check_activity(&row, "idle");
}

#[test]
fn web_compat_seen_done_rows_and_untitled_chats_do_not_gain_a_tab_or_unread_status() {
    let mut row = json!({
        "machine_id":"m", "session_id":"s", "status":"done", "locallySeen":true,
        "title":null, "slot_id":null, "tab_id":"t", "space_kind":null, "slot_name":"Orchard", "cwd":"/work/Cedar"
    });
    check_activity(&row, "idle");
    check_row(&row, &[("orch", 105), ("cedar", 65)]);
    row["bot"] = json!({"untitled":true});
    check_row(&row, &[("orch", 65), ("cedar", 65)]);
    row["view"] = json!({"phase":"done", "rank":20, "reason":{"kind":"unseen"}});
    check_activity(&row, "idle");
    row["locallySeen"] = json!(false);
    check_activity(&row, "unread");
}

#[test]
fn web_compat_query_and_title_trim_the_same_characters() {
    for (space, plain_score) in [(" ", 105), ("\u{3000}", 105), ("\u{feff}", 105), ("\u{85}", 85)] {
        let title = format!("{space}Orchard Grove");
        let mut row = json!({"machine_id":"m", "session_id":"s", "status":"working", "title":title});
        let query = format!("{space}orch");
        let checks = [(query.as_str(), 105), ("orch", plain_score)];
        check_row(&row, &checks);
        row["title"] = json!("user@host:~/work");
        row["slot_id"] = json!("tab");
        row["slot_name"] = json!(title);
        check_row(&row, &checks);
    }
}

#[test]
fn web_compat_tab_promotion_preserves_the_displaced_title_as_location_evidence() {
    // sessionTitle with preferTab off: space_kind overrides host; neither ID is trimmed.
    for (kind, host, supported) in [
        ("herdr", "orca", true),
        ("herdr-core", "", true),
        ("", "herdr", true),
        ("", "herdr-core", true),
        ("", "", true),
        ("", "orca", false),
        ("orca", "herdr", false),
        ("Herdr", "", false),
        ("herdr ", "", false),
    ] {
        for (slot, tab, linked) in [
            ("a", "", true),
            ("", "b", true),
            ("a", "b", true),
            (" ", "", true),
            ("", "", false),
        ] {
            // The original prefix comes from the directory for a blank title, otherwise from the title itself.
            for (title, original, replaceable) in [
                ("", "cedar", true),
                (" \t\u{3000}\u{feff}", "cedar", true),
                ("  user@host:~/work  ", "user@", true),
                ("_9.a-b@host-2:/", "_9.", true),
                ("user@host:~", "user@", true),
                ("user@host: path", "user@", true),
                ("user@host:\t\tpath: a@b", "user@", true),
                ("  Review  ", "review", false),
                ("Contact user@host: /work", "contact", false),
                ("user@host:relative", "user@", false),
                ("user@host:  ", "user@", false),
                ("user@host:/x\ny", "user@", false),
                ("user@host: x\ry", "user@", false),
                ("-user@host:/work", "-user", false),
                ("user@.host:/work", "user@", false),
                ("usér@host:/work", "usér", false),
                ("user@host:\u{a0}path", "user@", false),
            ] {
                let mut row = json!({
                    "machine_id":"m", "session_id":"s", "status":"working", "cwd":"/work/Cedar", "title":title,
                    "space_kind":kind, "host":host, "slot_id":slot, "tab_id":tab, "slot_name":" \u{feff}Orchard Grove\t"
                });
                let scores = if supported && linked && replaceable {
                    (105, 85, 65)
                } else {
                    (65, 65, 105)
                };
                check_row(&row, &[("ORCh", scores.0), ("grove", scores.1), (original, scores.2)]);
                row["slot_name"] = json!(" \t");
                check_row(&row, &[(original, 105), ("orch", 0)]);
            }
        }
    }
}

#[test]
fn cli_selectors_and_reported_runtime_names_fold_the_same_separators_but_not_the_desktop() {
    let spellings = ["traex", "traecli", "trae-cli", "trae_cli", "TRAE.CLI", "Trae_X"];
    for name in spellings.into_iter().chain(["TRAE CLI"]) {
        for (agent, launcher) in [(name, ""), ("", name), ("paseo", name)] {
            let row = json!({"machine_id":"m", "session_id":"s", "state":"idle", "agent":agent, "launcher":launcher});
            check_row(&row, &[("harness:trae", 0), ("traecli", 45)]);
            for selector in spellings {
                check_row(&row, &[(&format!("agent:{selector}"), 35)]);
            }
        }
    }
    for agent in ["trae", "trae_cli_custom", "not-traex"] {
        let row = json!({"machine_id":"m", "session_id":"s", "state":"idle", "agent":agent, "launcher":"trae_cli"});
        check_row(
            &row,
            &[("agent:traex", 0), ("launcher:trae_cli", 0), ("harness:trae-cli", 0)],
        );
    }
}

#[test]
fn work_and_error_evidence_do_not_revive_an_earlier_turn() {
    let mut row = json!({"machine_id":"m", "session_id":"s", "status":"working", "last_text":"live",
        "failure_reason":"⚠️ earlier", "work":{"phase":"done", "closeout":{"status":"blocked","waiting":"prior"}}});
    check_row(&row, &[("earlier", 0), ("prior", 0), ("live", 45), ("is:error", 0)]);
    row["state"] = json!("idle");
    check_row(&row, &[("earlier prior", 45), ("is:error", 35)]);
    row["work"]["line"] = json!("current");
    check_row(&row, &[("prior", 0), ("current", 45)]);
    row["failure_reason"] = json!("⚠️ ");
    row["work"]["phase"] = json!("working");
    check_row(&row, &[("is:error", 0), ("current", 0)]);
    row["pending_interactions"] = json!(1);
    check_row(&row, &[("is:error", 35)]);
    row["view"] = json!({"phase":"idle", "rank":42, "reason":{"kind":"not_running"}});
    check_row(&row, &[("is:error", 0), ("is:offline", 30)]);
    row["archived"] = json!(true);
    check_row(&row, &[("is:archived", 30)]);
    for flag in ["assistant", "hidden_by_directory", "hidden_in_agents", "session_hidden"] {
        row[flag] = json!(true);
        check_row(&row, &[("live", 0)]);
        row[flag] = json!(false);
    }
}

#[test]
fn local_archived_operator_filters_supplied_rows_without_a_remote_archive_merge() {
    let sessions = json!([
        {"machine_id":"m", "session_id":"old", "state":"offline", "title":"deploy", "archived":true},
        {"machine_id":"m", "session_id":"other", "state":"idle", "title":"deploy", "archived":true},
        {"machine_id":"m", "session_id":"live", "state":"idle", "title":"deploy"}
    ]);
    // agentSearchHit + activityOf, not the server's separate include_archived result set.
    assert_eq!(
        run(&snapshot("is:archived deploy", sessions)).unwrap(),
        json!([hit("m", "other", 105), hit("m", "old", 100)])
    );
}

#[test]
fn html_blocks_have_word_boundaries_and_raw_text_ends_at_the_matching_close() {
    let row = json!({"machine_id":"m", "session_id":"s", "state":"idle", "last_text":concat!(
        "<details><summary>Result</summary><p>alpha</p><p>beta</p>",
        "<script>const text = `</script>visible`</script>after",
        "<STYLE>secret</styleSuffix>stillhidden</style><p title='x > attr'>A &amp; B</p></details>"
    )});
    check_row(
        &row,
        &[
            ("result alpha beta visible after &", 45),
            ("secret", 0),
            ("stillhidden", 0),
            ("attr", 0),
            ("resultalpha", 0),
            ("alphabeta", 0),
            ("amp;", 0),
        ],
    );
    // Go's raw inline HTML and the palette both elide the tag in a Markdown paragraph.
    let inline = json!({"machine_id":"m", "session_id":"s", "state":"idle", "last_text":"foo<br>bar"});
    check_row(&inline, &[("foobar", 45), ("br>", 0)]);
}

#[test]
fn card_text_is_bounded_and_a_complete_fallback_survives_a_clipped_payload() {
    let mut row = json!({"machine_id":"m", "session_id":"s", "state":"idle"});
    for raw in [
        r#"{"nested":{"fallback":"secret"},"fallback":"Visible summary","payload":"secret"}"#,
        r#"{"nested":{"fallback":"secret"},"fallback":"Visible summary","payload":"sec"#,
        r###"{"fallback":"## Visible\n- [summary](https://example.com/secret)"}"###,
    ] {
        row["last_text"] = json!(format!("```persona-view\n{raw}"));
        check_row(
            &row,
            &[("visible summary", 45), ("secret", 0), ("##", 0), ("payload", 0)],
        );
    }
    for raw in [
        r#"{"fallback":"  "}"#,
        r#"{"fields":{"fallback":"secret"}}"#,
        r#"{"fallback":42}"#,
        "not JSON",
    ] {
        row["last_text"] = json!(format!("~~~persona-view\n{raw}\n~~~"));
        // i18n-ignore: the wire's literal unreadable-card marker.
        check_row(&row, &[("〔卡片〕", 45), ("secret", 0)]);
    }
    row["last_text"] = json!(format!(
        "```persona-view\n{}\n```",
        json!({"fallback":format!("{}excess", "é".repeat(2_000))})
    ));
    check_row(&row, &[("éé", 45), ("excess", 0)]);
    row["last_text"] = json!(format!(
        "```persona-card\n{{\"fallback\":\"first\",\"padding\":\"{}\",\"title\":\"oversize\"}}\n```",
        "x".repeat(65_536)
    ));
    check_row(&row, &[("first", 45), ("oversize", 0), ("padding", 0)]);
    row["last_text"] = json!("```persona-card\n{\"title\":\"actual\",\"fallback\":\"other\"}\n```");
    check_row(&row, &[("actual", 45), ("other", 0)]);
}

#[test]
fn visible_markdown_includes_labels_and_code_but_not_hidden_html_or_stale_work() {
    let row = json!({"machine_id":"m","session_id":"s","state":"idle",
        "last_text":"## Intro\n\n[paper](https://example.com/secretlink) **visible** &amp; `code_sample`\n\n```langhint\n<script>exampleword</script>\n```\n\n<details>\n<summary title=\"attrneedle\">Result</summary>\n<!-- commentneedle -->**proof**\n<script>scriptneedle</script><STYLE>styletoken</STYLE>\n</details>",
        "work":{"phase":"blocked","line":"blocker <script>hiddentoken</script> <style>csstoken</style>"}});
    check_row(
        &row,
        &[
            ("intro paper visible code_sample", 45),
            ("exampleword result proof blocker", 45),
            ("is:error blocker", 45),
        ],
    );
    for hidden in [
        "secretlink",
        "langhint",
        "**visible**",
        "attrneedle",
        "commentneedle",
        "scriptneedle",
        "styletoken",
        "hiddentoken",
        "csstoken",
        "details",
        "summary",
    ] {
        check_row(&row, &[(hidden, 0)]);
    }
    for answer in [
        "safe <script>secret",
        "safe <script/>secret</script>",
        "safe <STYLE media=\"screen\">**secret**</STYLE>",
        "safe <script>\n\nsecret\n\n</script>",
        "safe <script>hidden</style>secret</script>",
        "safe <script>`secret`</script>",
    ] {
        let mut changed = row.clone();
        changed["last_text"] = json!(answer);
        check_row(&changed, &[("secret", 0), ("safe blocker", 45)]);
    }
    let card = json!({"machine_id":"m","session_id":"s","state":"idle", "last_text":"```persona-view\n{\"fallback\":\"visible\",\"payload\":\"privateword\"}\n```"});
    check_row(&card, &[("visible", 45), ("privateword", 0)]);
}
