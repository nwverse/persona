//! Opt-in host release measurements. Parse once; time the shared projections, not the bindings or JSON codec.

#[path = "../../../tests/hotpath_meter.rs"]
mod meter;

use std::hint::black_box;

use meter::{SAMPLES, bench};
use persona_core::{entries, inbox, sidebar_chats, triage};
use serde_json::{Value, json};

const NOW: &str = "2026-01-01T12:00:00Z";

fn time(i: usize) -> String {
    format!("2026-01-01T11:{:02}:{:02}Z", (i / 60) % 60, i % 60)
}

fn sessions() -> Vec<Value> {
    (0..128)
        .map(|i| {
            json!({"machine_id":"node", "session_id":format!("s{i}"), "space_name":format!("space{}", i % 16),
                "state":(["working", "idle", "unread", "needs_you"][i % 4]), "updated_at":time(i),
                "todo":{"id":format!("t{i}")}})
        })
        .collect()
}

fn cards() -> Vec<Value> {
    (0..32)
        .map(|i| {
            json!({"id":format!("ask-{i}"), "machine_id":"node", "session_id":format!("s{}", 4 * i + 3),
                "kind":"question", "created_at":time(i), "title":"Ready for review?"})
        })
        .collect()
}

fn tasks() {
    let mut todos: Vec<_> = (0..256)
        .map(|i| {
            let mut row = json!({"id":format!("t{i}"), "title":format!("Review change #{} in project {i}", 100 + i / 2),
                "origin":"main", "created_at":time(i % 48), "updated_at":time(i),
                "done_at":(i % 9 == 0).then(|| time(i)), "part_of":(i % 4 != 0).then(|| format!("t{}", i - i % 4))});
            if i < 128 {
                row["agents"] = json!([{"machine_id":"node", "session_id":format!("s{i}")}]);
            }
            row
        })
        .collect();
    let input = serde_json::from_value(json!({"conversation":"main", "main":"main", "now":NOW, "todos":todos,
        "sessions":sessions(), "interactions":cards(), "plans":{}, "feed":[]}))
    .unwrap();
    let lists = entries::project(&input).unwrap();
    assert_eq!(lists.finished.len(), 29);
    assert_eq!(lists.shared.needs_you.len() + lists.shared.running.len(), 227);
    assert!(lists.android.is_none());
    bench("entries.256", SAMPLES, |_, meter| {
        meter.run(|| entries::project(black_box(&input)).unwrap());
    });

    for (case, retries) in [("triage.groups256", false), ("triage.retries256", true)] {
        if retries {
            for row in todos.iter_mut().skip(4).step_by(16) {
                row["start_error"] = json!("start failed");
            }
        }
        let input = serde_json::from_value(json!({"operation":"groups", "input":{
            "now":NOW, "sessions":sessions(), "todos":todos, "include_quiet":false}}))
        .unwrap();
        let triage::Projection::Groups { rows, hub_legacy } = triage::project(&input).unwrap() else {
            unreachable!()
        };
        assert_eq!(rows.open + rows.finished, 256);
        assert_eq!(hub_legacy.is_some(), retries);
        bench(case, SAMPLES, |_, meter| {
            meter.run(|| triage::project(black_box(&input)).unwrap());
        });
    }
}

fn inbox_list() {
    let items: Vec<_> = (0..512)
        .map(|i| {
            json!({"id":format!("item-{}", 512 - i), "account":"work", "kind":"mail", "title":format!("Update {i}"),
                "sender":"Team", "preview":if i % 2 == 0 { "Ready for review" } else { "Changes since Friday" },
                "summary":"Café notes", "status":(["action","working","noise","fyi"][i % 4]),
                "updated_at":time(i % 400), "done_at":(i % 7 == 0).then(|| time(i))})
        })
        .collect();
    for (case, query, count) in [("inbox.list512", "", 544), ("inbox.search512", "REVIEW", 288)] {
        let input = serde_json::from_value(json!({"operation":"inbox_list",
            "section_titles":{"action":"Action", "working":"Working", "fyi":"FYI", "noise":"Noise", "done":"Done"},
            "input":{"items":items, "sessions":sessions(), "interactions":cards(),
                "mutes":{"spaces":["node/space1"], "sessions":[], "allowed":[]},
                "settings":{"kind":"", "source":"", "query":query, "expanded":["action","fyi"]}}}))
        .unwrap();
        let output = serde_json::to_value(inbox::project(&input).unwrap()).unwrap();
        let groups = output["groups"].as_array().unwrap();
        assert_eq!(
            groups
                .iter()
                .map(|g| g["rows"].as_array().unwrap().len())
                .sum::<usize>(),
            count
        );
        bench(case, SAMPLES, |_, meter| {
            meter.run(|| inbox::project(black_box(&input)).unwrap());
        });
    }
}

fn sidebar() {
    let chats: Vec<_> = (0..512)
        .map(|i| {
            json!({"machine_id":"node", "session_id":format!("s{i}"), "updated_at":time(i % 40),
                "state":(["working","idle","needs_you","unread"][i % 4]),
                "tags":[format!("tag{}", i % 24)], "archived":i % 17 == 0})
        })
        .collect();
    let pins: Vec<_> = (0..64).map(|i| json!({"conversation_id":format!(" s{i} ")})).collect();
    let order: Vec<_> = (0..256).rev().map(|i| format!("s{i}")).collect();
    let filters: Vec<_> = (0..12).map(|i| format!("tag{i}")).collect();
    let input = serde_json::from_value(json!({"conversations":chats, "recent_limit":0,
        "assistant":{"machine_id":"node", "pinned_conversations":pins, "conversation_order":order,
            "conversation_tag_filters":filters}}))
    .unwrap();
    let out = sidebar_chats::project(&input).unwrap();
    assert_eq!(out.pinned.len(), 60);
    let grouped: usize = out.groups.iter().map(|g| g.chats.len()).sum();
    assert_eq!(grouped + out.waiting.len() + out.recent.len() + out.pinned.len(), 481);
    bench("sidebar_chats.512", SAMPLES, |_, meter| {
        meter.run(|| sidebar_chats::project(black_box(&input)).unwrap());
    });
}

#[cfg(feature = "chat-search")]
fn messages() {
    use persona_core::chat_search;
    let owner = "<persona-context kind=\"skill-instructions\">hidden</persona-context>\n\
                 <persona-context kind=\"selection\" title=\"Details\">Café</persona-context>\n\
                 <pasted_content>Review the report.</pasted_content>\n\
                 <attached_images>hidden</attached_images>\n"
        .repeat(24);
    for (case, role, text) in [
        ("chat_search.markdown", "assistant", meter::mixed_reply()),
        ("chat_search.context", "user", owner),
    ] {
        let input =
            serde_json::from_value(json!({"id":"message", "seq":1, "kind":"text", "role":role, "text":text})).unwrap();
        let out = chat_search::project(&input).unwrap();
        let index = out.index.unwrap();
        if role == "assistant" {
            assert_eq!(out.fields[0].1, text);
            assert_eq!(index.matches("A bold step with code").count(), 32);
        } else {
            assert_eq!(out.fields.len(), 25);
            assert_eq!(index.matches("Review the report.").count(), 24);
            assert!(!index.contains("hidden"));
        }
        bench(case, SAMPLES, |_, meter| {
            meter.run(|| chat_search::project(black_box(&input)).unwrap());
        });
    }
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn projection_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    tasks();
    inbox_list();
    sidebar();
    #[cfg(feature = "chat-search")]
    messages();
}
