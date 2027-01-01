//! Shared examples and bounded models. The graph oracle walks up from each row independently;
//! the activity oracle uses counts from the original states, never a child's folded state.

use std::collections::BTreeSet;

use persona_core::side_fold::project_json;
use serde_json::{Value, json};

fn run(input: &Value) -> Value {
    let output = project_json(&input.to_string()).unwrap_or_else(|e| panic!("{e}: {input}"));
    serde_json::from_str(&output).unwrap()
}

fn matrix(input: Value) -> Value {
    probe("side-fold-input", input)
}

fn probe(label: &str, input: Value) -> Value {
    // Feed these exact requests to the real manager and Web reader without exposing any answers.
    if std::env::var_os("PERSONA_SIDE_FOLD_TRACE").is_some() {
        println!("{label}: {input}");
    }
    run(&input)
}

#[test]
fn all_fifteen_cases_in_manifest_order() {
    let names: Vec<String> = serde_json::from_str(include_str!("../../../tests/side_fold_manifest.json")).unwrap();
    let doc: Value = serde_json::from_str(include_str!("../../../../../spec/fixtures/side-fold/cases.json")).unwrap();
    assert_eq!(doc["version"], 1);
    let cases = doc["cases"].as_array().unwrap();
    assert_eq!((names.len(), cases.len()), (15, 15));
    let mut seen = BTreeSet::new();
    for (name, case) in names.iter().zip(cases) {
        assert!(!name.trim().is_empty() && seen.insert(name));
        assert_eq!(name, &case["name"]);
        let got = run(&case["input"]);
        assert_eq!(got, case["expected"], "{name}");
        for field in ["fold", "rows", "cards"] {
            let mut wrong = case["expected"].clone();
            wrong.as_object_mut().unwrap().remove(field);
            assert_ne!(got, wrong, "{name}: {field}");
        }
    }
}

fn row(id: &str, state: &str) -> Value {
    json!({"machine_id":"m", "session_id":id, "state":state})
}

fn card(id: &str) -> Value {
    json!({"machine_id":"m", "session_id":id, "id":format!("ask-{id}"), "kind":"question"})
}

fn route(id: &str, home: &str, chat: &str) -> Value {
    json!({"id":format!("ask-{id}"), "home":format!("m/{home}"), "chat":format!("m/{chat}")})
}

#[test]
fn reject_ambiguous_and_positional_inputs_without_echoing_private_text() {
    let s = row("a", "idle");
    let ix = card("a");
    assert_eq!(
        run(&json!({"sessions":[],"interactions":[]})),
        json!({"fold":{},"rows":[],"cards":[]})
    );
    for bad in [
        json!(null),
        json!({}),
        json!([[s], [ix], false]),
        json!({"sessions":[s]}),
        json!({"sessions":[], "interactions":null}),
        json!({"sessions":[], "interactions":[], "expected":{}}),
        json!({"sessions":[], "interactions":[], "paged":"true"}),
        json!({"sessions":[s,s], "interactions":[]}),
        json!({"sessions":[s], "interactions":[ix,ix]}),
        json!({"sessions":[[]], "interactions":[]}),
        json!({"sessions":[s], "interactions":[["x", "m", "a"]]}),
        json!({"sessions":[row("  ", "idle")], "interactions":[]}),
        json!({"sessions":[{"machine_id":"m/b","session_id":"x","state":"idle"}], "interactions":[]}),
        json!({"sessions":[{"machine_id":"m","session_id":"x"}], "interactions":[]}),
        json!({"sessions":[{"machine_id":"m","session_id":"x","state":false}], "interactions":[]}),
        json!({"sessions":[], "interactions":[card("")]}),
        json!({"sessions":[], "interactions":[{"machine_id":"m","session_id":"x","id":" "}]}),
    ] {
        assert!(project_json(&bad.to_string()).is_err(), "{bad}");
    }
    for children in [
        json!([]),
        json!([1, 0, 0, 0, 1, 0, 0, 0]),
        json!({"sides_unread":-1}),
        json!({"working":"private"}),
    ] {
        let mut s = s.clone();
        s["children"] = children;
        let bad = json!({"paged":true, "sessions":[s], "interactions":[]});
        assert_eq!(project_json(&bad.to_string()).unwrap_err(), "side_fold: invalid input");
    }
}

const STATES: [&str; 6] = ["idle", "working", "unread", "needs_you", "offline", "unknown"];

fn shown(own: &str, waits: bool, needs: usize, working: usize, unread_sides: usize) -> &str {
    match (own, waits, needs, working, unread_sides) {
        ("needs_you", ..) | (_, _, 1.., ..) => "needs_you",
        ("unread", ..) => "unread",
        ("working", ..) => "working",
        ("idle", true, _, _, 0) => "idle",
        ("idle", true, ..) => "unread",
        (_, _, _, 1.., _) => "working",
        (_, _, _, _, 1..) => "unread",
        _ => own,
    }
}

fn sparse(counts: Value) -> Value {
    let mut counts = counts;
    counts.as_object_mut().unwrap().retain(|_, n| n != 0);
    counts
}

#[test]
fn two_sides_and_a_child_conserve_counts_and_pick_one_root_state() {
    for own in STATES {
        for waits in [false, true] {
            for first in STATES {
                for second in STATES {
                    for child in STATES {
                        let mut p = row("p", own);
                        p["awaits_reply"] = json!(waits);
                        let mut a = row("a", first);
                        a["parent_agent_id"] = json!("p");
                        let mut b = row("b", second);
                        b["parent_agent_id"] = json!("a");
                        let mut c = row("c", child);
                        c["parent_session_id"] = json!("b");
                        c["is_subagent"] = json!(true);
                        let got = matrix(json!({"sessions":[c,p,b,a], "interactions":[card("b"),card("c"),card("p")]}));
                        let count = |state| [first, second].iter().filter(|&&s| s == state).count();
                        let working = count("working") + usize::from(child == "working");
                        let needs = count("needs_you") + usize::from(child == "needs_you");
                        let children = sparse(json!({"total":3,"working":working,"needs_you":needs,"sides":2,
                            "sides_working":count("working"),"sides_needs_you":count("needs_you"),"sides_unread":count("unread")}));
                        let state = shown(own, waits, needs, working, count("unread"));
                        assert_eq!(
                            got,
                            json!({
                                "fold":{"m/p":{"children":children},"m/a":{"folded_under":"p","folded_as":"side"},
                                    "m/b":{"folded_under":"p","folded_as":"side"},"m/c":{"folded_under":"p","folded_side":"b"}},
                                "rows":[{"id":"m/p","state":state}],
                                "cards":[route("b","p","b"),route("c","p","b"),route("p","p","p")]
                            })
                        );
                    }
                }
            }
        }
    }
}

#[test]
fn a_page_keeps_the_hub_counts_without_rewalking_parent_links() {
    for own in STATES {
        for waits in [false, true] {
            for flags in 0_usize..32 {
                let working = flags & 1;
                let needs = (flags >> 1) & 1;
                let unread = (flags >> 2) & 1;
                let side_working = (flags >> 3) & 1;
                let side_needs = flags >> 4;
                let mut p = row("p", own);
                p["awaits_reply"] = json!(waits);
                p["children"] = sparse(json!({"total":5, "sides":3, "working":working+side_working,
                    "needs_you":needs+side_needs, "sides_working":side_working,
                    "sides_needs_you":side_needs, "sides_unread":unread}));
                let mut free = row("q", "needs_you");
                free["parent_agent_id"] = json!("p");
                let got = matrix(json!({"paged":true, "sessions":[free,p], "interactions":[card("q"),card("absent")]}));
                let state = shown(own, waits, needs + side_needs, working + side_working, unread);
                assert_eq!(
                    got,
                    json!({"fold":{}, "rows":[{"id":"m/q","state":"needs_you"},{"id":"m/p","state":state}],
                    "cards":[route("q","q","q"),route("absent","absent","absent")]})
                );
            }
        }
    }
}

#[test]
fn paged_cards_can_carry_a_placement_even_without_the_asking_session() {
    let mut side = card("s");
    side["folded_under"] = json!("p");
    side["folded_as"] = json!("side");
    let mut child = card("c");
    child["folded_under"] = json!("p");
    child["folded_side"] = json!("s");
    let mut worker = row("w", "working");
    worker["folded_under"] = json!("p");
    worker["folded_as"] = json!("worker");
    let mut p = row("p", "idle");
    p["children"] = json!({"total":3,"workers":1,"working":1,"sides":1});
    let got = matrix(json!({"paged":true,"sessions":[p,worker], "interactions":[side,child,card("w")]}));
    assert_eq!(
        got,
        json!({"fold":{}, "rows":[{"id":"m/p","state":"working"}],
        "cards":[route("s","p","s"),route("c","p","s"),route("w","p","p")]})
    );
}

#[test]
fn a_paged_side_stays_visible_when_its_parent_is_not_on_the_page() {
    let mut side = row("s", "working");
    side["folded_under"] = json!("p");
    side["folded_as"] = json!("side");
    let got = matrix(json!({"paged":true,"sessions":[side],"interactions":[card("s")]}));
    assert_eq!(
        got,
        json!({"fold":{}, "rows":[{"id":"m/s","state":"working"}], "cards":[route("s","p","s")]})
    );
}

#[test]
fn side_pairs_fold_only_within_their_kind_in_either_order() {
    for (parent_assistant, side_assistant, folds) in [
        (true, true, true),
        (true, false, false),
        (false, true, false),
        (false, false, true),
    ] {
        for reverse in [false, true] {
            for state in STATES {
                let mut parent = row("chat", "idle");
                parent["assistant"] = json!(parent_assistant);
                let mut side = row("aside", state);
                side["assistant"] = json!(side_assistant);
                side["parent_agent_id"] = json!("chat");
                let mut sessions = [parent, side];
                if reverse {
                    sessions.reverse();
                }
                let got = matrix(json!({"sessions":sessions,"interactions":[card("aside"),card("chat")]}));
                let mut expected_rows = vec![json!({"id":"m/chat","state":"idle"})];
                let mut fold = json!({});
                if folds {
                    let working = usize::from(state == "working");
                    let needs = usize::from(state == "needs_you");
                    let unread = usize::from(state == "unread");
                    expected_rows[0]["state"] = json!(shown("idle", false, needs, working, unread));
                    fold["m/aside"] = json!({"folded_under":"chat","folded_as":"side"});
                    fold["m/chat"] = json!({"children":sparse(json!({"total":1,"sides":1,"working":working,
                        "sides_working":working,"needs_you":needs,"sides_needs_you":needs,"sides_unread":unread}))});
                } else {
                    expected_rows.push(json!({"id":"m/aside","state":state}));
                    if reverse {
                        expected_rows.reverse();
                    }
                }
                let home = if folds { "chat" } else { "aside" };
                assert_eq!(
                    got,
                    json!({"fold":fold,"rows":expected_rows,
                    "cards":[route("aside",home,"aside"),route("chat","chat","chat")]}),
                    "{sessions:?}"
                );
            }
        }
    }
}

#[test]
fn assistant_panes_neither_lead_nor_join_a_tab_even_when_the_side_link_fails() {
    for pane in [0, 1] {
        for real_lead in [false, true] {
            for parent in [Some("chat"), Some("worker"), None] {
                let mut aside = row("aside", "working");
                let mut worker = row("worker", "needs_you");
                let mut lead = row("lead", "idle");
                for s in [&mut aside, &mut worker, &mut lead] {
                    s["space_id"] = json!("room");
                    s["slot_id"] = json!("tab");
                }
                aside["assistant"] = json!(true);
                aside["agent_introduced"] = json!(true);
                aside["pane_index"] = json!(pane);
                if let Some(id) = parent {
                    aside["parent_agent_id"] = json!(id);
                }
                worker["pane_index"] = json!(2);
                worker["agent_introduced"] = json!(true);
                lead["pane_index"] = json!(0);
                let mut chat = row("chat", "idle");
                chat["assistant"] = json!(true);
                let mut sessions = vec![aside, worker, chat];
                if real_lead {
                    sessions.push(lead);
                }
                let got = matrix(json!({"sessions":sessions,"interactions":[card("aside"),card("worker")]}));
                let mut expected = json!({});
                let home = if parent == Some("chat") {
                    expected["m/aside"] = json!({"folded_under":"chat","folded_as":"side"});
                    expected["m/chat"] = json!({"children":{"total":1,"working":1,"sides":1,"sides_working":1}});
                    "chat"
                } else {
                    "aside"
                };
                let team = if real_lead {
                    expected["m/worker"] = json!({"folded_under":"lead","folded_as":"worker"});
                    expected["m/lead"] = json!({"children":{"total":1,"workers":1,"needs_you":1}});
                    "lead"
                } else {
                    "worker"
                };
                assert_eq!(got["fold"], expected, "{sessions:?}");
                assert_eq!(
                    got["cards"],
                    json!([route("aside", home, "aside"), route("worker", team, team)])
                );
            }
        }
    }
}

#[test]
fn an_agent_side_cannot_name_an_assistant_but_real_children_keep_their_parent() {
    for archived in [false, true] {
        for field in ["parent_session_id", "asking_parent_session_id", "root_session_id"] {
            let mut p = row("chat", "idle");
            p["assistant"] = json!(true);
            p["archived"] = json!(archived);
            let mut s = row("side", "unread");
            s["parent_agent_id"] = json!("chat");
            let mut kid = row("kid", "working");
            kid["is_subagent"] = json!(true);
            kid[field] = json!("chat");
            kid["parent_agent_id"] = json!("side");
            let got = matrix(json!({"sessions":[kid,p,s], "interactions":[card("kid"),card("side")]}));
            assert_eq!(
                got,
                json!({"fold":{"m/kid":{"folded_under":"chat"},"m/chat":{"children":{"total":1,"working":1}}},
                "rows":[{"id":"m/chat","state":"working"},{"id":"m/side","state":"unread"}],
                "cards":[route("kid","chat","chat"),route("side","side","side")]})
            );
        }
    }
}

#[test]
fn orphan_subagents_are_not_roots_but_their_requests_stay_reachable() {
    for paged in [false, true] {
        for state in STATES {
            for parent in ["missing", "archived"] {
                let mut s = row("kid", state);
                s["is_subagent"] = json!(true);
                s["parent_session_id"] = json!(parent);
                let mut p = row("archived", "idle");
                p["archived"] = json!(true);
                let got = matrix(json!({"sessions":[s,p],"interactions":[card("kid")],"paged":paged}));
                assert_eq!(got, json!({"fold":{},"rows":[],"cards":[route("kid","kid","kid")]}));
            }
        }
    }
}

#[test]
fn roots_hide_metadata_only_delegates_without_inventing_a_fold() {
    for source in [
        json!({"agent":"codex"}),
        json!({"source_kind":"codex_rollout"}),
        json!({"agent":"other"}),
    ] {
        for (field, value, ancestry) in [
            ("parent_thread_id", "thread", true),
            ("parent_session_id", "missing", true),
            ("root_session_id", "missing", true),
            ("root_session_id", "delegate", false),
            ("asking_parent_session_id", "missing", false),
            ("parent_thread_id", "", false),
        ] {
            for paged in [false, true] {
                let mut delegate = row("delegate", "needs_you");
                delegate
                    .as_object_mut()
                    .unwrap()
                    .extend(source.as_object().unwrap().clone());
                delegate[field] = json!(value);
                let input = json!({"sessions":[row("visible", "idle"),delegate],"paged":paged,"interactions":[card("delegate")]});
                let mut rows = vec![json!({"id":"m/visible","state":"idle"})];
                if !ancestry || source["agent"] == "other" {
                    rows.push(json!({"id":"m/delegate","state":"needs_you"}));
                }
                assert_eq!(
                    probe("side-fold-roots", input.clone()),
                    json!({"fold":{},"rows":rows,"cards":[route("delegate","delegate","delegate")]}),
                    "{input}"
                );
            }
        }
    }
}

#[test]
fn a_future_placement_does_not_turn_a_page_into_a_side() {
    for kind in ["", "future"] {
        let mut child = row("c", "idle");
        child["folded_under"] = json!("p");
        child["folded_as"] = json!(kind);
        let got = matrix(json!({"paged":true, "sessions":[child,row("p","idle")], "interactions":[card("c")]}));
        assert_eq!(
            got,
            json!({"fold":{}, "rows":[{"id":"m/p","state":"idle"}], "cards":[route("c","p","p")]})
        );
    }
}

#[test]
fn identical_ids_on_two_machines_never_share_a_rollup_or_card() {
    for reverse in [false, true] {
        let mut a = row("s", "needs_you");
        a["parent_agent_id"] = json!("p");
        let mut b = row("s", "working");
        b["machine_id"] = json!("n");
        b["parent_agent_id"] = json!("other");
        let mut parent = row("other", "idle");
        parent["machine_id"] = json!("n");
        let mut sessions = [a, parent, row("p", "idle"), b];
        let mut rows = [
            json!({"id":"n/other","state":"working"}),
            json!({"id":"m/p","state":"needs_you"}),
        ];
        if reverse {
            sessions.reverse();
            rows.reverse();
        }
        let got = matrix(json!({"sessions":sessions, "interactions":[card("s"),
            {"id":"ask-other","machine_id":"n","session_id":"s","kind":"question"}]}));
        assert_eq!(
            got,
            json!({"fold":{
            "m/s":{"folded_under":"p","folded_as":"side"},"n/s":{"folded_under":"other","folded_as":"side"},
            "m/p":{"children":{"total":1,"sides":1,"needs_you":1,"sides_needs_you":1}},
            "n/other":{"children":{"total":1,"sides":1,"working":1,"sides_working":1}}},
            "rows":rows, "cards":[route("s","p","s"),{"id":"ask-other","home":"n/other","chat":"n/s"}]})
        );
    }
}

#[test]
fn all_four_row_graphs_reach_a_root_or_stay_out_of_the_fold_together() {
    // For each node: no edge, or one side/child edge to any other node. Includes mixed cycles
    // and branches entering cycles, disconnected components and chains in either input order.
    let ids = ["a", "b", "c", "d"];
    for mut code in 0..7_usize.pow(4) {
        let mut parent = [None; 4];
        let mut side = [false; 4];
        let mut sessions = Vec::new();
        for (i, id) in ids.iter().enumerate() {
            let edge = code % 7;
            code /= 7;
            let mut s = row(id, "idle");
            if edge != 0 {
                let p = (i + 1 + (edge - 1) % 3) % 4;
                parent[i] = Some(p);
                side[i] = edge <= 3;
                s[if side[i] {
                    "parent_agent_id"
                } else {
                    "parent_session_id"
                }] = json!(ids[p]);
            }
            sessions.push(s);
        }
        let got = matrix(json!({"sessions":sessions,"interactions":ids.map(card)}));
        let mut fold = json!({});
        let mut rows = Vec::new();
        let mut cards = Vec::new();
        let mut totals = [0; 4];
        let mut sides = [0; 4];
        for (i, id) in ids.iter().enumerate() {
            let mut path = vec![i];
            let mut top = i;
            while let Some(p) = parent[top] {
                if path.contains(&p) {
                    top = i;
                    break;
                }
                path.push(p);
                top = p;
            }
            let mut chat = top;
            if top == i {
                rows.push(json!({"id":format!("m/{id}"),"state":"idle"}));
            } else {
                totals[top] += 1;
                let mut placement = json!({"folded_under":ids[top]});
                if let Some(&nearest) = path.iter().find(|&&j| side[j]) {
                    chat = nearest;
                    if nearest == i {
                        sides[top] += 1;
                        placement["folded_as"] = json!("side");
                    } else {
                        placement["folded_side"] = json!(ids[nearest]);
                    }
                }
                fold[format!("m/{id}")] = placement;
            }
            cards.push(route(id, ids[top], ids[chat]));
        }
        for (i, id) in ids.iter().enumerate() {
            if totals[i] > 0 {
                fold[format!("m/{id}")] = json!({"children":sparse(json!({"total":totals[i],"sides":sides[i]}))});
            }
        }
        assert_eq!(got, json!({"fold":fold,"rows":rows,"cards":cards}), "{sessions:?}");
    }
}

#[test]
fn side_links_stop_at_boundaries_but_keep_their_own_descendants() {
    for boundary in [
        "archived",
        "remote",
        "missing",
        "assistant-parent",
        "assistant-side",
        "offline",
        "self",
    ] {
        for reverse in [false, true] {
            let mut parent = row("p", "idle");
            let mut side = row("s", "working");
            side["parent_agent_id"] = json!("p");
            let mut nested = row("branch/tip", "unread");
            nested["parent_agent_id"] = json!("s");
            match boundary {
                "archived" => parent["archived"] = json!(true),
                "remote" => parent["machine_id"] = json!("other"),
                "missing" => side["parent_agent_id"] = json!("missing"),
                "assistant-parent" => parent["assistant"] = json!(true),
                "assistant-side" => side["assistant"] = json!(true),
                "offline" => parent["state"] = json!("offline"),
                "self" => side["parent_agent_id"] = json!("s"),
                _ => unreachable!(),
            }
            let mut sessions = [parent, side, nested];
            if reverse {
                sessions.reverse();
            }
            let got = matrix(json!({"sessions":sessions,"interactions":[card("s"),card("branch/tip")]}));
            let top = if boundary == "offline" { "p" } else { "s" };
            let leaf = if boundary == "assistant-side" {
                "branch/tip"
            } else {
                top
            };
            assert_eq!(
                got["cards"],
                json!([route("s", top, "s"), route("branch/tip", leaf, "branch/tip")])
            );
            if boundary == "assistant-side" {
                assert_eq!(got["fold"], json!({}));
            } else {
                let n = if top == "p" { 2 } else { 1 };
                assert_eq!(got["fold"][format!("m/{top}")]["children"]["sides"], n);
                assert_eq!(got["fold"]["m/branch/tip"]["folded_under"], top);
            }
        }
    }
}

#[test]
fn introduced_panes_without_public_parent_ids_can_be_workers() {
    for (marker, worker) in [
        ("origin", true),
        ("agent", true),
        ("source", true),
        ("unrelated", false),
    ] {
        let mut lead = row("lead", "idle");
        let mut w = row("w", "working");
        for s in [&mut lead, &mut w] {
            s["space_id"] = json!("a");
            s["slot_id"] = json!("b");
        }
        lead["pane_index"] = json!(0);
        w["pane_index"] = json!(1);
        w["parent_thread_id"] = json!("private-thread");
        match marker {
            "origin" => w["subagent_origin"] = json!("spawned"),
            "agent" => w["agent"] = json!("codex"),
            "source" => w["source_kind"] = json!("codex_rollout"),
            _ => {}
        }
        let got = matrix(json!({"sessions":[lead,w],"interactions":[card("w")]}));
        let home = if worker { "lead" } else { "w" };
        assert_eq!(got["cards"], json!([route("w", home, home)]));
        assert_eq!(got["fold"]["m/w"]["folded_as"].as_str(), worker.then_some("worker"));
    }
}

#[test]
fn a_tab_requires_one_live_lead_and_never_steals_a_side_or_child() {
    for seat in [
        "lead",
        "two",
        "unknown",
        "offline",
        "archived",
        "remote",
        "assistant",
        "side",
        "child",
        "other-slot",
    ] {
        for relation in ["none", "side", "child", "asking", "root", "orphan"] {
            for introduced in [false, true] {
                for state in ["working", "offline"] {
                    let pane = |id, index, state| {
                        json!({"machine_id":"m", "session_id":id,"state":state,
                        "space_kind":"herdr", "space_id":"team", "slot_id":"tab", "pane_index":index})
                    };
                    let mut lead = pane("lead", 0, "idle");
                    let mut rows = vec![row("p", "idle"), row("q", "idle")];
                    match seat {
                        "two" => rows.push(pane("also", 0, "idle")),
                        "unknown" => {
                            lead.as_object_mut().unwrap().remove("pane_index");
                        }
                        "offline" => lead["state"] = json!("offline"),
                        "archived" => lead["archived"] = json!(true),
                        "remote" => lead["machine_id"] = json!("elsewhere"),
                        "assistant" => lead["assistant"] = json!(true),
                        "side" => lead["parent_agent_id"] = json!("p"),
                        "child" => lead["parent_session_id"] = json!("p"),
                        "other-slot" => lead["slot_id"] = json!("other"),
                        "lead" => {}
                        _ => unreachable!(),
                    }
                    let mut w = pane("w", 1, state);
                    w["agent_introduced"] = json!(introduced);
                    if relation != "none" {
                        w["parent_agent_id"] = json!("q");
                    }
                    if matches!(relation, "child" | "asking" | "root" | "orphan") {
                        w["parent_session_id"] = json!(if relation == "child" { "p" } else { "missing" });
                        if relation == "asking" {
                            w["asking_parent_session_id"] = json!("p");
                        }
                        if relation != "orphan" {
                            w["root_session_id"] = json!(if relation == "root" { "p" } else { "q" });
                        }
                    }
                    rows.extend([w, lead]);
                    let got = matrix(json!({"sessions":rows,"interactions":[card("w")]}));
                    let home = match relation {
                        "side" => "q",
                        "child" | "asking" | "root" => "p",
                        "none" if seat == "lead" && introduced && state != "offline" => "lead",
                        _ => "w",
                    };
                    let placement = match home {
                        "q" => json!({"folded_under":"q", "folded_as":"side"}),
                        "p" => json!({"folded_under":"p"}),
                        "lead" => json!({"folded_under":"lead","folded_as":"worker"}),
                        _ => Value::Null,
                    };
                    assert_eq!(got["fold"]["m/w"], placement, "{rows:?}");
                    assert_eq!(
                        got["cards"],
                        json!([route("w", home, if home == "q" { "w" } else { home })])
                    );
                    if home == "lead" {
                        assert_eq!(
                            got["fold"]["m/lead"]["children"],
                            json!({"total":1,"working":1,"workers":1})
                        );
                    }
                }
            }
        }
    }
}
