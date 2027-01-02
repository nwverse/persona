//! Independent fixture answers, bounded properties and an opt-in differential with the existing readers.

use std::collections::BTreeSet;
use std::io::Write;
use std::process::{Command, Stdio};

use persona_core::{graph_layout, minutes_wait, prompt_cache};
use serde_json::{Value, json};

type Project = fn(&str) -> Result<String, &'static str>;

fn project(f: Project, input: &Value) -> Value {
    let raw = f(&input.to_string()).unwrap_or_else(|e| panic!("{e}: {input}"));
    serde_json::from_str(&raw).unwrap()
}

fn equal(a: &Value, b: &Value) -> bool {
    match (a, b) {
        (Value::Number(x), Value::Number(y)) => (x.as_f64().unwrap() - y.as_f64().unwrap()).abs() <= 1e-9,
        (Value::Array(x), Value::Array(y)) => x.len() == y.len() && x.iter().zip(y).all(|(a, b)| equal(a, b)),
        (Value::Object(x), Value::Object(y)) => {
            x.len() == y.len() && x.iter().all(|(k, v)| y.get(k).is_some_and(|w| equal(v, w)))
        }
        _ => a == b,
    }
}

fn cases(domain: &str, count: usize) -> Vec<Value> {
    let manifest: Value = serde_json::from_str(include_str!(
        "../../../tests/graph_layout_minutes_wait_prompt_cache_manifest.json"
    ))
    .unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../../spec/fixtures")
        .join(domain.replace('_', "-"))
        .join("cases.json");
    let doc: Value = serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap();
    assert_eq!(doc["version"], 1);
    let rows = doc["cases"].as_array().unwrap();
    let mut names: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
    assert_eq!(names.len(), count);
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
    assert!(names.iter().all(|n| !n.is_empty()));
    assert_eq!(manifest[domain], json!(names));
    names.swap(0, 1);
    assert_ne!(manifest[domain], json!(names));
    rows.clone()
}

fn display(row: &Value) -> Value {
    json!({"transcription":row["transcription"], "minutes_state":row["minutes_state"], "has_minutes":row["has_minutes"]})
}

#[test]
fn all_19_layouts_including_both_large_trees() {
    for row in cases("graph_layout", 19) {
        let actual = project(graph_layout::project_json, &row["graph"]);
        let mut expected = row["expected"].clone();
        assert!(equal(&actual, &expected), "{}: {actual}", row["name"]);
        expected["size"][0] = json!(expected["size"][0].as_f64().unwrap() + 2e-9);
        assert!(!equal(&actual, &expected));
    }
}

#[test]
fn all_17_lines_and_10_publications_are_independently_observable() {
    let mut checked = 0;
    for row in cases("minutes_wait", 17) {
        let mut input = display(&row);
        assert_eq!(
            project(minutes_wait::project_json, &input),
            row["expected"],
            "{}",
            row["name"]
        );
        if let Some(hub) = row.get("hub") {
            let published = project(minutes_wait::project_json, &json!({"hub":hub}));
            let mut expected = row["transcription"].clone();
            expected.as_object_mut().unwrap().remove("gaps");
            assert!(equal(&published, &expected), "{}: {published}", row["name"]);
            input["transcription"] = published;
            assert_eq!(project(minutes_wait::project_json, &input), row["expected"]);
            checked += 1;
        }
    }
    assert_eq!(checked, 10);
}

#[test]
fn all_6_estimates_including_unexpired_and_null_amounts() {
    for row in cases("prompt_cache", 6) {
        let actual = project(prompt_cache::project_json, &row["input"]);
        let mut expected = row["expected"].clone();
        assert!(equal(&actual, &expected), "{}: {actual}", row["name"]);
        expected.as_object_mut().unwrap().remove("extra_usd");
        assert!(!equal(&actual, &expected));
    }
}

// Every acyclic edge subset on four ordered vertices, with each fold set. Reverse the
// endpoint order and shuffle declarations so a walk cannot assume both orders coincide.
fn graphs(mut check: impl FnMut(Value)) {
    let ids = ["a", "z", "b", "🌱"];
    let pairs = [(2, 3), (0, 3), (1, 3), (0, 2), (1, 2), (0, 1)];
    for mask in 0..64 {
        let edges: Vec<_> = pairs
            .iter()
            .enumerate()
            .filter(|(bit, _)| mask & (1 << bit) != 0)
            .map(|(_, &(a, b))| json!({"from":ids[a],"to":ids[b]}))
            .collect();
        let tree = edges
            .iter()
            .map(|e| e["to"].as_str().unwrap())
            .collect::<BTreeSet<_>>()
            .len()
            == edges.len();
        for folds in 0..16 {
            let folded: Vec<_> = ids
                .iter()
                .enumerate()
                .filter(|(bit, _)| folds & (1 << bit) != 0)
                .map(|(_, id)| *id)
                .collect();
            let nodes: Vec<_> = [3, 1, 0, 2]
                .iter()
                .map(|&i| json!({"id":ids[i], "group":(["", "g", "h", "g"][(i+mask)%4])}))
                .collect();
            let mut graph = json!({"layout":"layered", "direction":if folds%2==0 {"right"} else {"down"},
                                   "nodes":nodes, "edges":edges, "folded":folded});
            check(graph.clone());
            if tree {
                graph["layout"] = json!("tree");
                check(graph);
            }
        }
    }
}

#[test]
fn all_small_dags_preserve_reachability_fold_counts_and_axis_symmetry() {
    let mut count = 0;
    graphs(|mut graph| {
        count += 1;
        graph["direction"] = json!("right");
        let right = project(graph_layout::project_json, &graph);
        graph["direction"] = json!("down");
        let mut down = project(graph_layout::project_json, &graph);
        down["size"].as_array_mut().unwrap().reverse();
        for point in down["at"].as_object_mut().unwrap().values_mut() {
            point.as_array_mut().unwrap().reverse();
        }
        assert_eq!(right, down);

        // Independent transitive closure, with and without cuts.
        let nodes = graph["nodes"].as_array().unwrap();
        let edges = graph["edges"].as_array().unwrap();
        let folded = graph["folded"].as_array().unwrap();
        let roots = nodes.iter().filter(|n| !edges.iter().any(|e| e["to"] == n["id"]));
        fn reach<'a>(edges: &'a [Value], mut set: BTreeSet<&'a str>, cuts: &[Value]) -> BTreeSet<&'a str> {
            for _ in 0..edges.len() {
                for e in edges {
                    if set.contains(e["from"].as_str().unwrap()) && !cuts.contains(&e["from"]) {
                        set.insert(e["to"].as_str().unwrap());
                    }
                }
            }
            set
        }
        let visible = reach(edges, roots.map(|r| r["id"].as_str().unwrap()).collect(), folded);
        let order = right["order"].as_array().unwrap();
        assert_eq!(order.len(), visible.len());
        assert_eq!(
            order.iter().map(|v| v.as_str().unwrap()).collect::<BTreeSet<_>>(),
            visible
        );
        for field in ["at", "depth"] {
            assert_eq!(
                right[field]
                    .as_object()
                    .unwrap()
                    .keys()
                    .map(String::as_str)
                    .collect::<BTreeSet<_>>(),
                visible
            );
        }
        let mut controls = json!({});
        for &n in &visible {
            if edges.iter().any(|e| e["from"] == n) {
                let hidden = reach(edges, [n].into(), &[]).difference(&visible).count();
                controls[n] = json!(if folded.contains(&json!(n)) { hidden } else { 0 });
            }
        }
        assert_eq!(right["folds"], controls);
        let drawn: Vec<_> = edges
            .iter()
            .filter(|e| visible.contains(e["from"].as_str().unwrap()) && !folded.contains(&e["from"]))
            .map(|e| json!([e["from"], e["to"]]))
            .collect();
        assert_eq!(right["edges"], json!(drawn));
    });
    assert_eq!(count, 1408);
}

fn canvas_graphs(mut check: impl FnMut(Value)) {
    for direction in ["right", "down"] {
        for n in [1, 6, 7, 12, 20, 38, 101] {
            for mixed in [false, true] {
                let mut nodes = vec![json!({"id":"root"})];
                let mut edges = Vec::new();
                for i in 0..n {
                    nodes.push(json!({"id":i.to_string(),"group":if mixed && i%3==1 {"other"} else {"g"}}));
                    edges.push(json!({"from":"root", "to":i.to_string()}));
                }
                if mixed {
                    nodes.push(json!({"id":"extra"}));
                    edges.push(json!({"from":"0","to":"extra"}));
                }
                check(json!({"nodes":nodes,"edges":edges,"direction":direction,"options":{"maxLeafRows":6}}));
            }
        }
        for n in 2..=10 {
            let mut nodes = Vec::new();
            let mut edges = Vec::new();
            for i in 0..n {
                let (a, b, c) = (format!("a{i}"), format!("b{i}"), format!("c{i}"));
                nodes.extend([
                    json!({"id":a}),
                    json!({"id":b,"group":if i%2==0 {"x"} else {"y"}}),
                    json!({"id":c}),
                ]);
                edges.extend([json!({"from":a,"to":b}), json!({"from":b,"to":c})]);
            }
            check(
                json!({"layout":"layered", "nodes":nodes,"edges":edges,"direction":direction,"options":{"groupByTitle":true}}),
            );
        }
    }
}

#[test]
fn optional_packing_preserves_every_reading_position_and_centers_partial_columns() {
    let mut count = 0;
    canvas_graphs(|mut graph| {
        let packed = project(graph_layout::project_json, &graph);
        graph.as_object_mut().unwrap().remove("options");
        let plain = project(graph_layout::project_json, &graph);
        for key in ["order", "depth", "edges", "folds"] {
            assert_eq!(packed[key], plain[key]);
        }
        let at = packed["at"].as_object().unwrap();
        assert_eq!(
            at.len(),
            at.values().map(Value::to_string).collect::<BTreeSet<_>>().len()
        );
        if graph["layout"] == "layered" {
            assert_eq!(packed["frames"].as_array().unwrap().len(), 2);
        } else if at.len() == 8 && !at.contains_key("extra") {
            let slot = usize::from(graph["direction"] == "right");
            assert_eq!(at["root"][slot], 2.5);
            assert_eq!(at["6"][1 - slot], 2.0);
            assert_eq!(packed["depth"]["6"], 1);
        }
        count += 1;
    });
    assert_eq!(count, 46);
}

#[test]
fn escaped_ids_keep_wire_key_order_and_independent_edge_and_reading_orders() {
    let graph = r#"{"nodes":[{"id":"z"},{"id":"\u0062"},{"id":"a"}],
        "edges":[{"from":"z","to":"b"},{"from":"z","to":"\u0061"}]}"#;
    let raw = graph_layout::project_json(graph).unwrap();
    assert!(raw.starts_with(r#"{"at":{"a":[1.0,1.0],"b":[1.0,0.0],"z":[0.0,0.5]}"#));
    assert!(raw.contains(r#""depth":{"a":1,"b":1,"z":0}"#));
    let result: Value = serde_json::from_str(&raw).unwrap();
    assert_eq!(result["order"], json!(["z", "b", "a"]));
    assert_eq!(result["edges"], json!([["z", "b"], ["z", "a"]]));
    let duplicate = r#"{"layout":"layered","nodes":[{"id":"a"},{"id":"b"},{"id":"c"}],"folded":["a"],
        "edges":[{"from":"a","to":"b"},{"from":"a","to":"c"},{"from":"a","to":"\u0062"}]}"#;
    assert!(graph_layout::project_json(duplicate).is_err());
}

#[test]
fn escaped_and_future_progress_words_still_decode_as_json_strings() {
    let raw = r#"{"minutes_state":"pend\u0069ng","has_minutes":false,
        "transcription":{"mode":"h\u0075b","state":"finishing","final_done":60,"end":90}}"#;
    assert_eq!(
        minutes_wait::project_json(raw).unwrap(),
        r#"{"line":"checking","done_minutes":1,"total_minutes":2}"#
    );
    assert!(minutes_wait::project_json(&raw.replace("finishing", r"\ud800")).is_err());
    let retained = r#"{"hub":{"mode":"hub","state":"new\nphase"}}"#;
    assert_eq!(
        minutes_wait::project_json(retained).unwrap(),
        r#"{"mode":"hub","state":"new\nphase"}"#
    );
}

#[test]
fn validate_before_applying_folds_and_stay_iterative_at_the_limit() {
    let nodes: Vec<_> = (0..300).map(|i| json!({"id":i.to_string()})).collect();
    let edges: Vec<_> = (1..300)
        .map(|i| json!({"from":(i-1).to_string(),"to":i.to_string()}))
        .collect();
    let mut chain = json!({"nodes":nodes,"edges":edges});
    assert_eq!(project(graph_layout::project_json, &chain)["depth"]["299"], 299);
    let mut layered = chain.clone();
    layered["layout"] = json!("layered");
    let dense = layered["edges"].as_array_mut().unwrap();
    for step in [2, 3] {
        for i in step..300 {
            if dense.len() == 600 {
                break;
            }
            dense.push(json!({"from":(i-step).to_string(),"to":i.to_string()}));
        }
    }
    assert_eq!(
        project(graph_layout::project_json, &layered)["edges"]
            .as_array()
            .unwrap()
            .len(),
        600
    );
    layered["edges"]
        .as_array_mut()
        .unwrap()
        .push(json!({"from":"0","to":"299"}));
    assert!(graph_layout::project_json(&layered.to_string()).is_err());
    chain["nodes"].as_array_mut().unwrap().push(json!({"id":"extra"}));
    assert!(graph_layout::project_json(&chain.to_string()).is_err());
    let nodes = json!([{"id":"r"},{"id":"a"},{"id":"b"}]);
    let tree = json!({"nodes":nodes});
    let default = project(graph_layout::project_json, &tree);
    assert_eq!(
        default,
        project(
            graph_layout::project_json,
            &json!({"nodes":nodes,"layout":"", "direction":"", "folded":["old"]})
        )
    );
    for bad in [
        json!({"nodes":[]}),
        json!({"nodes":[{"id":" "}]}),
        json!({"nodes":[{"id":"r"},{"id":"r"}]}),
        json!({"nodes":[["a"]]}),
        json!({"nodes":nodes,"edges":[["r","a"]]}),
        json!({"nodes":nodes,"layout":"future"}),
        json!({"nodes":nodes,"direction":"future"}),
        json!({"nodes":nodes,"direction":{"right":null}}),
        json!({"nodes":nodes,"options":{"maxLeafRows":0}}),
        json!({"nodes":nodes,"edges":[{"from":"r","to":"r"}]}),
        json!({"nodes":nodes,"edges":[{"from":"r","to":"gone"}]}),
        json!({"nodes":nodes,"edges":[{"from":"r","to":"b"},{"from":"r","to":"b"}]}),
        json!({"nodes":nodes,"edges":[{"from":"r","to":"b"},{"from":"a","to":"b"}]}),
        json!({"nodes":nodes,"layout":"layered","folded":["a"],"edges":[{"from":"a","to":"b"},{"from":"b","to":"a"}]}),
    ] {
        assert!(graph_layout::project_json(&bad.to_string()).is_err(), "{bad}");
    }
}

fn lines(mut check: impl FnMut(Value)) {
    for state in ["pending", "ready", "failed", "future", ""] {
        for shown in [false, true] {
            let mut send = |tr: Value| check(json!({"minutes_state":state,"has_minutes":shown,"transcription":tr}));
            for tr in [
                json!(null),
                json!([]),
                json!("none"),
                json!({}),
                json!({"mode":"device"}),
            ] {
                send(tr);
            }
            for mode in ["hub", "device", "future"] {
                for phase in ["live", "finishing", "failed", "final", "other"] {
                    for (done, end) in [
                        (json!("60"), json!(120)),
                        (json!(0), json!(true)),
                        (json!(null), json!(10)),
                        (json!(-1), json!(90)),
                        (json!(5), json!(0)),
                        (json!(0), json!(1)),
                        (json!(59.999), json!(89.999)),
                        (json!(60), json!(90)),
                        (json!(3600), json!(149.99)),
                        (json!(179.5), json!(210)),
                    ] {
                        send(json!({"mode":mode,"state":phase,"final_done":done,"end":end,"future":true}));
                    }
                }
            }
        }
    }
}

#[test]
fn only_pending_without_an_existing_result_can_show_paired_numbers() {
    let mut counts = [0; 4];
    lines(|input| {
        let got = project(minutes_wait::project_json, &input);
        let tr = &input["transcription"];
        if input["has_minutes"] == true || input["minutes_state"] != "pending" {
            assert_eq!(got, json!({"line":"none"}));
            counts[0] += 1;
        } else if tr["mode"] != "hub" || tr["state"] != "finishing" {
            assert_eq!(got, json!({"line":"writing"}));
            counts[1] += 1;
        } else if let (Some(done), Some(end)) = (tr["final_done"].as_f64(), tr["end"].as_f64())
            && done >= 0.0
            && end > 0.0
        {
            let total = ((end + 30.0) / 60.0).floor().max(1.0);
            assert_eq!(
                got,
                json!({"line":"checking","done_minutes":((done/60.0).floor().min(total)) as u64,"total_minutes":total as u64})
            );
            counts[2] += 1;
        } else {
            assert_eq!(got, json!({"line":"checking"}));
            counts[3] += 1;
        }
    });
    assert_eq!(counts, [1395, 145, 5, 5]);
    for done in ["false", "[]", "{}", "1e999", "\"0\""] {
        let raw = format!(
            r#"{{"minutes_state":"pending","has_minutes":false,"transcription":{{"mode":"hub","state":"finishing","final_done":{done},"end":90}}}}"#
        );
        assert_eq!(minutes_wait::project_json(&raw).unwrap(), r#"{"line":"checking"}"#);
    }
}

#[test]
fn publication_and_display_preserve_the_last_fraction_before_two_minutes() {
    let published = minutes_wait::project_json(
        r#"{"hub":{"state":"finishing","pass_started":true,"final_done":119.99999999999999,"end":180}}"#,
    )
    .unwrap();
    // Avoid a Value round trip here: a lossy test decoder would itself round this up to 120.
    let raw = format!(r#"{{"minutes_state":"pending","has_minutes":false,"transcription":{published}}}"#);
    let actual: Value = serde_json::from_str(&minutes_wait::project_json(&raw).unwrap()).unwrap();
    assert_eq!(actual, json!({"line":"checking","done_minutes":1,"total_minutes":3}));
    for tr in [
        json!({"mode":true,"state":"finishing"}),
        json!({"mode":"hub","state":{"finishing":null}}),
    ] {
        let input = json!({"minutes_state":"pending","has_minutes":false,"transcription":tr});
        assert_eq!(project(minutes_wait::project_json, &input), json!({"line":"writing"}));
    }
    let input = json!({"minutes_state":"pending","has_minutes":false,
        "transcription":{"mode":"hub","state":"finishing","final_done":0,"end":6e23}});
    assert_eq!(project(minutes_wait::project_json, &input)["total_minutes"], 1e22);
}

#[test]
fn publication_requires_a_running_pass_and_clamps_seconds_before_display() {
    for mode in ["", "device", "future"] {
        let hub = json!({"hub":{"mode":mode,"state":"finishing","pass_started":true,"end":180}});
        let want = if mode.is_empty() {
            Value::Null
        } else {
            json!({"mode":mode})
        };
        assert_eq!(project(minutes_wait::project_json, &hub), want);
    }
    for state in ["live", "finishing", "failed", "final", "future", ""] {
        for started in [true, false] {
            for end in [-1.0, 0.0, 90.0, 180.5] {
                for done in [-5.0, 0.0, 119.5, 300.0] {
                    let hub = json!({"hub":{"state":state,"pass_started":started,"final_done":done,"end":end}});
                    let mut want = json!({"mode":"hub","state":if state.is_empty(){"live"}else{state}});
                    if started && state == "finishing" && end > 0.0 {
                        want["end"] = json!(end);
                        want["final_done"] = json!(f64::min(f64::max(done, 0.0), end));
                    }
                    assert_eq!(project(minutes_wait::project_json, &hub), want);
                }
            }
        }
    }
}

fn estimates(mut check: impl FnMut(Value)) {
    for ttl in ["one_hour", "five_minutes", "unreported", "future", ""] {
        for tokens in [0, 1, 100_000, 333_333] {
            for now in [
                "2027-01-01T09:59:59.999Z",
                "2027-01-01T11:00:00+01:00",
                "2027-01-01T03:00:00.001-07:00",
            ] {
                for price in [
                    json!(null),
                    json!({}),
                    json!({"cache_write":3}),
                    json!({"cache_read":1,"cache_write_1h":6}),
                    json!({"cache_read":1,"cache_write":3}),
                    json!({"cache_read":1,"cache_write":3,"cache_write_1h":6}),
                    json!({"cache_read":9,"cache_write":3}),
                    json!({"cache_read":0,"cache_write":0}),
                ] {
                    let mut price = price;
                    if price.is_object() {
                        price["input"] = json!(2);
                        price["output"] = json!(10);
                    }
                    check(
                        json!({"prompt_cache":{"ttl":ttl,"expires_at":"2027-01-01T10:00:00Z","rewrite_tokens":tokens},"now":now,"price":price}),
                    );
                }
            }
        }
    }
}

#[test]
fn expiry_uses_instants_but_pricing_only_uses_known_rates_and_an_explicit_hour() {
    let mut count = 0;
    estimates(|input| {
        let actual = project(prompt_cache::project_json, &input);
        let n = input["prompt_cache"]["rewrite_tokens"].as_u64().unwrap();
        let price = &input["price"];
        let delta = if price["cache_read"] != 1 {
            0
        } else if price["cache_write_1h"] == 6 && input["prompt_cache"]["ttl"] == "one_hour" {
            5
        } else {
            2
        };
        let extra = (n > 0 && price.get("cache_read").is_some() && price.get("cache_write").is_some())
            .then_some((delta * n) as f64 / 1e6);
        let want = json!({"expired":input["now"]!="2027-01-01T09:59:59.999Z","extra_usd":extra});
        assert!(equal(&actual, &want), "{input} -> {actual}, expected {want}");
        count += 1;
    });
    assert_eq!(count, 480);
    let mut input = cases("prompt_cache", 6)[0]["input"].clone();
    input["prompt_cache"]["expires_at"] = json!("soon");
    assert_eq!(
        project(prompt_cache::project_json, &input),
        json!({"expired":false,"extra_usd":2.34})
    );
}

#[test]
fn closed_requests_do_not_accept_positional_records_duplicate_fields_or_answers() {
    for (f, example) in [
        (graph_layout::project_json as Project, json!({"nodes":[{"id":"a"}]})),
        (minutes_wait::project_json, display(&cases("minutes_wait", 17)[0])),
        (prompt_cache::project_json, cases("prompt_cache", 6)[0]["input"].clone()),
    ] {
        let mut with_answer = example.clone();
        with_answer["expected"] = project(f, &example);
        for bad in [
            "",
            "{",
            "[]",
            "null",
            "{}",
            &format!("{example}{{}}"),
            &with_answer.to_string(),
        ] {
            assert!(f(bad).is_err(), "{bad}");
        }
    }
    assert!(graph_layout::project_json(r#"{"nodes":[],"nodes":[{"id":"a"}]}"#).is_err());
    for bad in [
        r#"{"hub":[],"has_minutes":true}"#,
        r#"{"hub":{},"has_minutes":false}"#,
        r#"{"has_minutes":false,"has_minutes":true}"#,
        r#"{"minutes_state":"pending","has_minutes":false,"transcription":{"state":"finishing","state":"final"}}"#,
    ] {
        assert!(minutes_wait::project_json(bad).is_err(), "{bad}");
    }
    let example = cases("prompt_cache", 6)[0]["input"].clone();
    for (path, value) in [
        ("/prompt_cache", json!([])),
        ("/price", json!([])),
        ("/now", json!("soon")),
        ("/prompt_cache/ttl", json!({"one_hour":null})),
        ("/prompt_cache/rewrite_tokens", json!(-1)),
        ("/prompt_cache/rewrite_tokens", json!(1.1)),
    ] {
        let mut bad = example.clone();
        *bad.pointer_mut(path).unwrap() = value;
        assert!(prompt_cache::project_json(&bad.to_string()).is_err(), "{bad}");
    }
}

#[test]
#[ignore = "local differential: Node.js 24, locked Web dependencies and Python 3"]
fn differential_against_live_readers() {
    let mut layouts: Vec<_> = cases("graph_layout", 19).iter().map(|r| r["graph"].clone()).collect();
    graphs(|g| layouts.push(g));
    let mut canvas = Vec::new();
    canvas_graphs(|g| canvas.push(g));
    let mut waits: Vec<_> = cases("minutes_wait", 17).iter().map(display).collect();
    lines(|r| waits.push(r));
    let mut costs: Vec<_> = cases("prompt_cache", 6).iter().map(|r| r["input"].clone()).collect();
    estimates(|r| costs.push(r));
    let inputs = json!({"layouts":layouts,"canvas":canvas,"waits":waits,"costs":costs});
    let mut child = Command::new("node")
        .arg("../../tests/graph_layout_minutes_wait_prompt_cache_differential.mjs")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    child
        .stdin
        .take()
        .unwrap()
        .write_all(&serde_json::to_vec(&inputs).unwrap())
        .unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success());
    let answers: Value = serde_json::from_slice(&output.stdout).unwrap();
    for (key, f, count) in [
        ("layouts", graph_layout::project_json as Project, 1427),
        ("canvas", graph_layout::project_json, 46),
        ("waits", minutes_wait::project_json, 1567),
        ("costs", prompt_cache::project_json, 486),
    ] {
        assert_eq!(inputs[key].as_array().unwrap().len(), count);
        assert_eq!(answers[key].as_array().unwrap().len(), count);
        for (i, input) in inputs[key].as_array().unwrap().iter().enumerate() {
            let actual = project(f, input);
            let expected = &answers[key][i];
            assert!(
                equal(&actual, expected),
                "{key} #{i} {input} -> {actual}, expected {expected}"
            );
        }
        println!("{key}: {count}/{count} matched");
    }
    if let Some(path) = std::env::var_os("PERSONA_GRAPH_TRACE") {
        // Pass only the independently verified reference geometry to the Kotlin fixture reader.
        let rows: Vec<_> = layouts
            .iter()
            .enumerate()
            .map(|(i, g)| json!({"name": format!("graph {i}"), "graph":g,"expected":answers["layouts"][i]}))
            .collect();
        serde_json::to_writer(std::fs::File::create_new(path).unwrap(), &rows).unwrap();
    }
}
