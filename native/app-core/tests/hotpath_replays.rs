//! Identical request batches for Rust, the two host codecs and a standalone C caller.
//! Only inputs cross the boundary. Keep small snapshots separate from the wider lists.

#![forbid(unsafe_code)]

use serde_json::{Value, json};

type Batch = (&'static str, Vec<Value>);

fn cases(raw: &str, count: usize) -> Vec<Value> {
    let mut doc: Value = serde_json::from_str(raw).unwrap();
    let rows = doc["cases"].as_array_mut().unwrap();
    assert_eq!(rows.len(), count);
    std::mem::take(rows)
}

pub(super) fn rewind() -> [Batch; 4] {
    let requests = |operation: &str, raw, count| {
        cases(raw, count)
            .into_iter()
            .map(|row| json!({"operation":operation, "input":row["input"]}))
            .collect()
    };
    let edits = include_str!("../../../spec/fixtures/rewind-edit/eligibility.json");
    let points = include_str!("../../../spec/fixtures/rewind-edit/rewind_points.json");
    let views = include_str!("../../../spec/fixtures/rewind-edit/branch_view.json");

    let mut active: Vec<_> = (0..512)
        .map(|i| json!({"id":format!("current-{i}#0"),"ts":"2026-01-02T12:00:00Z"}))
        .collect();
    active[384]["branch_group"] = json!({"group_id":"g","anchor_item_id":"current-383#1",
        "current_index":2,"total":2,"versions":[{"branch_id":"v1","version_index":1},{"version_index":2}]});
    let history: Vec<_> = (0..128).map(|i| json!({"id":format!("old-{i}#0")})).collect();
    let feed: Vec<_> = (0..128)
        .map(|i| json!({"id":format!("card-{i}"),"after_item_id":format!("current-{}#0",4*i)}))
        .collect();
    // The anchor has a different block suffix. Only the first 96 cards survive the cut;
    // the snapshot repeats one visible card and recovers one after the cut.
    let selected = json!({"operation":"branch_view","input":{"active_items":active,"active_feed":feed,
        "tail_branches":[],"selected_branch":{"group_id":"g","branch_id":"v1"},
        "branch_payloads":{"v1":{"branch_id":"v1","version_index":1,"replaced_item_id":"old-0#1",
            "items":history,"feed":[{"id":"card-0"},{"id":"card-127"}]}}}});
    [
        ("rewind.edit36", requests("eligibility", edits, 36)),
        ("rewind.points26", requests("rewind_points", points, 26)),
        ("rewind.views8", requests("branch_view", views, 8)),
        ("rewind.history512", vec![selected]),
    ]
}

pub(super) fn graphs() -> [Batch; 5] {
    let mut examples = cases(include_str!("../../../spec/fixtures/graph-layout/cases.json"), 19);
    let mut nodes = vec![json!({"id":"root"})];
    let mut edges = Vec::new();
    for i in 0..96 {
        let id = format!("leaf-{i}");
        nodes.push(json!({"id":id,"group":format!("team-{}",i%3)}));
        edges.push(json!({"from":"root","to":id}));
    }
    let grid = json!({"nodes":nodes,"edges":edges,"options":{"maxLeafRows":6}});
    // Thirty nodes per layer. Permute parent order, with ties in the barycenter sweeps.
    // The first sixty children get a third parent: 2 * 270 + 60 = 600 edges at the limit.
    let layered = |count, by_title| {
        let nodes: Vec<_> = (0..count)
            .map(|i| json!({"id":format!("step-{i}"),"group":format!("lane-{}",i%5)}))
            .collect();
        let mut edges = Vec::new();
        for i in 30..count {
            for extra in 0..if i < 90 { 3 } else { 2 } {
                let parent = (i / 30 - 1) * 30 + (7 * i + 11 * extra) % 30;
                edges.push(json!({"from":format!("step-{parent}"),"to":format!("step-{i}")}));
            }
        }
        json!({"nodes":nodes,"edges":edges,"layout":"layered","direction":"down","options":{"groupByTitle":by_title}})
    };
    [
        ("graph.tree6", vec![examples[1]["graph"].take()]),
        ("graph.grid97", vec![grid]),
        ("graph.fold200", vec![examples[18]["graph"].take()]),
        ("graph.layer90", vec![layered(90, false)]),
        ("graph.layer300", vec![layered(300, true)]),
    ]
}

pub(super) fn minutes() -> [Batch; 3] {
    let rows = cases(include_str!("../../../spec/fixtures/minutes-wait/cases.json"), 17);
    let retained: Vec<_> = rows
        .iter()
        .filter_map(|r| r.get("hub").map(|h| json!({"hub":h})))
        .collect();
    assert_eq!(retained.len(), 10);
    let lines = rows
        .iter()
        .map(|r| {
            json!({"minutes_state":r["minutes_state"],
        "has_minutes":r["has_minutes"],"transcription":r["transcription"]})
        })
        .collect();
    let progress = (0..64)
        .map(|i| {
            let done = [json!(119.99999999999999), json!(120), json!(4000), json!("60")][i % 4].take();
            json!({"minutes_state":"pending","has_minutes":false,"transcription":{"mode":"hub",
            "state":"finishing","end":90 + 60*i,"final_done":done}})
        })
        .collect();
    [
        ("minutes.publish10", retained),
        ("minutes.lines17", lines),
        ("minutes.progress64", progress),
    ]
}

pub(super) fn cache() -> [Batch; 2] {
    let examples = cases(include_str!("../../../spec/fixtures/prompt-cache/cases.json"), 6)
        .into_iter()
        .map(|mut r| r["input"].take())
        .collect();
    let rates = (0..96)
        .map(|i| {
            let ttl = ["one_hour", "five_minutes", "unreported", "future"][i % 4];
            let expiry = [
                "2026-01-02T11:59:59.999999999Z",
                "2026-01-02T13:00:00+01:00",
                "2026-01-02T12:00:00.000000001Z",
                "unknown",
            ][i / 4 % 4];
            json!({"now":"2026-01-02T12:00:00Z","prompt_cache":{"expires_at":expiry,"ttl":ttl,"rewrite_tokens":i*3600},
            "price":{"cache_read":0.2,"cache_write":5,"cache_write_1h":(i%32<16).then_some(8)}})
        })
        .collect();
    [("cache.rates6", examples), ("cache.expiry96", rates)]
}

pub(super) fn bots() -> [Batch; 6] {
    let read = |raw| serde_json::from_str::<Vec<Value>>(raw).unwrap();
    let rows = read(include_str!("../../../spec/fixtures/agent-bots/rows.json"));
    let order = read(include_str!("../../../spec/fixtures/agent-bots/order.json"));
    let chats = read(include_str!("../../../spec/fixtures/agent-bots/chats.json"));
    assert_eq!((rows.len(), order.len(), chats.len()), (8, 2, 3));
    let cards = rows
        .iter()
        .map(|r| json!({"operation":"row","computer":r["computer"],"roster":r["roster"]}))
        .collect();
    let preview = json!({"operation":"row","computer":{"id":"m","reachable":true},"roster":{
        "bot_id":"b","name":"Review","home_session_id":"home","specialty":"Review changes",
        "last_said":format!("| Task | Name |---|---| `a|b` | Done |\n{}", "Café 🦀 ".repeat(40))}});
    let ranked: Vec<_> = (0..256)
        .map(|i| {
            json!({"id":format!("bot-{i}"),
        "status":(["needs_you","working","idle","future"][i%4]),"rankTimeMs":i%11})
        })
        .collect();
    let pins: Vec<_> = (0..256).step_by(7).map(|i| format!("bot-{i}")).collect();
    let list: Vec<_> = (0..201)
        .map(|i| {
            json!({"chat_id":format!("chat-{i}"),"session_id":format!("s-{i}"),
        "title":if i%8==0 {"Review **draft**"} else {"Review the next change"},"closed":i%3==0})
        })
        .collect();
    [
        ("bots.rows8", cards),
        ("bots.preview", vec![preview]),
        (
            "bots.order7",
            vec![json!({"operation":"order","rows":order[0]["rows"],"pins":order[0]["pins"]})],
        ),
        (
            "bots.order256",
            vec![json!({"operation":"order","rows":ranked,"pins":pins})],
        ),
        (
            "bots.lists3",
            chats
                .iter()
                .map(|c| json!({"operation":"chats","machineId":"studio","node":c["node"],"mayCreate":c["mayCreate"]}))
                .collect(),
        ),
        (
            "bots.chats201",
            vec![json!({"operation":"chats","machineId":"m","mayCreate":true,
            "node":{"bot_id":"b","can_create":true,"chats":list}})],
        ),
    ]
}

pub(super) fn attention() -> [Batch; 4] {
    let mut rows = cases(include_str!("../../../spec/fixtures/attention/cases.json"), 6);
    let fleet = |count, cap| {
        let mut sessions = Vec::new();
        let mut cards = Vec::new();
        for i in 0..count {
            let id = format!("task/{i}");
            let at = format!("2026-01-02T12:00:{:02}.{:09}Z", i % 15, i % 7);
            sessions.push(
                json!({"machine_id":"m","session_id":id,"space_name":format!("space-{}",i%3),
                "state":"needs_you","quiet":i%8==7,"updated_at":at}),
            );
            for j in 0..2 {
                cards.push(
                    json!({"id":format!("card-{i}-{j}"),"machine_id":"m","session_id":id,"created_at":at,
                    "kind":if j==0 {"question"} else if i%4==0 {"elicitation"} else {"permission"},
                    "delegating":j==0,"mirror_of":(j==1 && i%5==0).then_some("original")}),
                );
            }
        }
        json!({"sessions":sessions,"interactions":cards,"cap":cap,
            "mutes":{"spaces":["m/space-0"],"sessions":["m/task/14"],"allowed":["m/task/3","m/task/14"]}})
    };
    [
        ("attention.single", vec![rows[3]["input"].take()]),
        ("attention.badge", vec![rows[0]["input"].take()]),
        ("attention.full64", vec![fleet(64, Some(64))]),
        ("attention.capped256", vec![fleet(256, None)]),
    ]
}
