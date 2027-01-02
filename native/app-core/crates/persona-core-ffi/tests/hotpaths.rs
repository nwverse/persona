//! Opt-in host release measurements, including the real Agents-list C boundary. Never a wall-clock CI gate.

#[path = "../../../tests/hotpath_codecs.rs"]
mod codecs;
#[path = "../../../tests/hotpath_meter.rs"]
mod meter;
use persona_core_domain as domain;

#[path = "../../../tests/hotpath_readers.rs"]
mod readers;

#[cfg(all(
    feature = "frame-replay",
    feature = "screen-tiers",
    feature = "meeting-echo",
    feature = "status-replay",
    feature = "snapshot-replay",
    feature = "lookup-background-presets",
    feature = "handoff-replay"
))]
#[path = "../../../tests/hotpath_projections.rs"]
mod projections;

#[cfg(all(
    feature = "frame-replay",
    feature = "screen-tiers",
    feature = "meeting-echo",
    feature = "status-replay",
    feature = "snapshot-replay",
    feature = "lookup-background-presets",
    feature = "handoff-replay"
))]
#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn batch_hotpaths() {
    projections::measure("ffi_codec", |project, input| {
        let bytes = black_box(input.as_bytes());
        project(std::str::from_utf8(bytes).unwrap()).unwrap().into_bytes()
    });
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn reader_hotpaths() {
    readers::measure("ffi_codec", |project, input| {
        let bytes = black_box(input.as_bytes());
        project(std::str::from_utf8(bytes).unwrap()).unwrap().into_bytes()
    });
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn byte_codec_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    codecs::measure("ffi_codec", |project, input| {
        // replay_json validates the borrowed bytes, then transfers the String's storage.
        let bytes = black_box(input.as_bytes());
        project(std::str::from_utf8(bytes).unwrap()).unwrap().into_bytes()
    });
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn message_and_list_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    codecs::message_and_list("ffi_codec", |project, input| {
        let bytes = black_box(input.as_bytes());
        project(std::str::from_utf8(bytes).unwrap()).unwrap().into_bytes()
    });
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn snapshot_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    codecs::snapshots("ffi_codec", |project, input| {
        let bytes = black_box(input.as_bytes());
        project(std::str::from_utf8(bytes).unwrap()).unwrap().into_bytes()
    });
}

use std::fs;
use std::hint::black_box;
use std::path::Path;
use std::sync::Arc;

use meter::{SAMPLES, bench};
use persona_core::{persona_core_bytes_free, persona_core_project_sort};
use persona_core_domain::{
    Item, answer, cache_window, needs_you, sort, stream_chunks, stream_repair, task_index, transport, turns,
    viewed_images,
};
use serde_json::{Value, json};

fn fixtures(folder: &str) -> Vec<Value> {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../../spec/fixtures")
        .join(folder);
    let mut paths: Vec<_> = fs::read_dir(dir)
        .unwrap()
        .map(|entry| entry.unwrap().path())
        .filter(|p| p.extension().is_some_and(|ext| ext == "json"))
        .collect();
    paths.sort();
    paths
        .iter()
        .map(|path| serde_json::from_slice(&fs::read(path).unwrap()).unwrap())
        .collect()
}

fn agents() {
    let mut cases: Vec<sort::Input> = Vec::new();
    for doc in fixtures("sort").iter().filter(|doc| doc["operation"] == "agents_list") {
        for case in doc["cases"].as_array().unwrap() {
            let input = serde_json::from_value(case["input"].clone()).unwrap();
            assert_eq!(
                serde_json::to_value(sort::project(&input)).unwrap(),
                case["expected"],
                "{}",
                case["name"]
            );
            cases.push(input);
        }
    }
    assert!(cases.len() >= 67);
    bench(&format!("sort.corpus{}", cases.len()), SAMPLES, |_, meter| {
        meter.run(|| {
            for input in &cases {
                black_box(sort::project(black_box(input)));
            }
        });
    });

    let sessions: Vec<_> = (0..400)
        .map(|i| {
            json!({
                "machine_id":"node", "session_id":format!("chat-{i}"), "title":format!("Release review {i}"),
                "cwd":format!("/src/Project{}/app", i % 20), "branch":"feature", "space_id":format!("space-{}", i % 20),
                "space_name":format!("Project {}", i % 20), "agent":"example", "model":"large",
                "last_text": if i % 5 == 0 { "Waiting for changes" } else { "Tool: inspect\nPatch ready for review." },
                "state": if i % 3 == 0 { "unread" } else { "working" }, "updated_at":"2026-01-01T10:00:00Z"
            })
        })
        .collect();
    let bytes = serde_json::to_vec(&json!({
        "sessions": sessions, "machines":[{"id":"node","name":"Computer"}], "pins":{}, "mutes":{},
        "settings":{"grouping":"space","quick":"working","query":"project:project REVIEW patch", "inventory":true}
    }))
    .unwrap();
    let input = serde_json::from_slice(&bytes).unwrap();
    let expected = sort::project(&input);
    assert_eq!(expected.filtered.as_ref().unwrap().len(), 213);
    assert!(expected.groups.len() > 1);
    bench("sort.search400", SAMPLES, |_, meter| {
        meter.run(|| sort::project(black_box(&input)));
    });
    bench("ffi.sort400", SAMPLES, |_, meter| {
        // SAFETY: bytes lives through the call. Each returned buffer is freed once by its original owner.
        let out = meter.run(|| unsafe { persona_core_project_sort(black_box(bytes.as_ptr()), bytes.len()) });
        assert!(!out.data.is_null() && out.length > 0);
        unsafe { persona_core_bytes_free(out) };
    });
}

fn needs_you_list() {
    // 32 cards on folded children, 32 other terminal waits. Stay below the adapter's 200-record limit.
    let sessions: Vec<_> = (0..128)
        .map(|i| {
            json!({
                "machine_id":"node", "session_id":format!("s{i}"),
                "state":if i % 4 == 2 { "needs_you" } else { "working" },
                "folded_under":(i % 4 == 1).then(|| format!("s{}", i - 1)),
                "space_name":(i % 16 == 0).then_some("muted"), "bot":{"home":i == 0},
                "updated_at":"2026-01-01T12:00:00Z"
            })
        })
        .collect();
    let cards: Vec<_> = (0..32)
        .map(|i| {
            json!({
                "id":format!("ask-{i}"), "machine_id":"node", "session_id":format!("s{}", i * 4 + 1),
                "kind":"question", "created_at":format!("2026-01-01T11:00:{:02}Z", (i * 7) % 32)
            })
        })
        .collect();
    let input = serde_json::from_value(json!({
        "sessions":sessions, "interactions":cards, "quiet":["node/s6"],
        "mutes":{"sessions":["node/s2"], "spaces":["node/muted"], "allowed":["node/s0"]}
    }))
    .unwrap();
    let projection = needs_you::project(&input).unwrap();
    assert_eq!(
        (projection.rows.len(), projection.badge, projection.bot_homes),
        (64, 55, 1)
    );
    assert_eq!(projection.badge_rows[0].id, "agent:node/s0");
    bench("needs_you.128+32", SAMPLES, |_, meter| {
        meter.run(|| needs_you::project(black_box(&input)).unwrap());
    });
}

fn transcript() {
    let mut items = Vec::new();
    for turn in 0..160 {
        let call = format!("call-{turn}");
        let read = turn % 4 == 0;
        for (kind, role) in [
            ("text", "user"),
            ("thinking", "assistant"),
            ("tool_use", "assistant"),
            ("tool_result", "user"),
            ("text", "assistant"),
        ] {
            let seq = items.len() + 1;
            let mut item = json!({"id":format!("item-{seq}"), "seq":seq, "kind":kind, "role":role,
                "text":"Check the latest results.", "ts":"2026-01-01T12:00:00.123Z"});
            if kind == "tool_use" || kind == "tool_result" {
                item["tool_use_id"] = json!(call);
                if kind == "tool_use" {
                    item["tool_name"] = json!(if read { "Read" } else { "Agent" });
                    item["tool_input"] = json!({"file_path":"sample.png", "description":"Check results"});
                } else if !read {
                    item["task"] = json!({"kind":"agent", "status":"completed", "task_id":call});
                }
            }
            items.push(item);
        }
    }
    let bytes = serde_json::to_vec(&json!({"items":items})).unwrap();
    let full: turns::Input = serde_json::from_slice(&bytes).unwrap();
    assert_eq!(turns::project(&full).as_array().unwrap().len(), 160);
    bench("turns.full800", SAMPLES, |_, meter| {
        meter.run(|| turns::project(black_box(&full)));
    });
    // There is no delta API. Re-project after each append; don't charge input construction to the projector.
    let mut growing = full.clone();
    bench("turns.append", SAMPLES, |i, meter| {
        if i % 100 == 0 {
            growing.items.truncate(700);
        }
        growing.items.push(full.items[growing.items.len()].clone());
        meter.run(|| turns::project(black_box(&growing)));
    });
    let tasks = serde_json::from_slice(&bytes).unwrap();
    assert_eq!(task_index::project(&tasks).calls.len(), 120);
    bench("task_index", SAMPLES, |_, meter| {
        meter.run(|| task_index::project(black_box(&tasks)));
    });
    let images = serde_json::from_slice(&bytes).unwrap();
    assert_eq!(viewed_images::project(&images).unwrap().image_ids, ["p:sample.png"]);
    bench("viewed_images", SAMPLES, |_, meter| {
        meter.run(|| viewed_images::project(black_box(&images)).unwrap());
    });

    let rows: Vec<_> = Item::list_from_json(&serde_json::to_string(&items).unwrap())
        .unwrap()
        .into_iter()
        .map(Arc::new)
        .collect();
    let expected = serde_json::to_string(&items[790..]).unwrap();
    bench("cache.window800", SAMPLES, |_, meter| {
        let window = meter.run(|| {
            let (committed, _) = cache_window::committed(black_box(&rows), 800);
            let tail = cache_window::tail(committed);
            cache_window::may_persist(tail).then(|| cache_window::items_json(tail, 0))
        });
        assert_eq!(window.unwrap(), expected);
    });
}

fn stream() {
    let reply = meter::mixed_reply();
    let chars: Vec<_> = reply.chars().collect();
    let mut input = stream_chunks::Input {
        text: String::with_capacity(reply.len()),
    };
    let mut repair = stream_repair::Input {
        text: String::with_capacity(reply.len()),
    };
    // Visit every nonempty Unicode-scalar prefix once per pass, including incomplete fences and table rows.
    bench("stream.split", chars.len(), |i, meter| {
        if i == 0 {
            input.text.clear();
        }
        input.text.push(chars[i]);
        meter.run(|| stream_chunks::split(black_box(&input)));
    });
    bench("stream.repair", chars.len(), |i, meter| {
        if i == 0 {
            repair.text.clear();
        }
        repair.text.push(chars[i]);
        meter.run(|| stream_repair::project(black_box(&repair)));
    });
    bench("stream.split+tail", chars.len(), |i, meter| {
        if i == 0 {
            input.text.clear();
        }
        input.text.push(chars[i]);
        meter.run(|| {
            let chunks = stream_chunks::split(black_box(&input));
            let tail = stream_repair::project(&stream_repair::Input { text: chunks.tail });
            (chunks.done, tail)
        });
    });
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    agents();
    needs_you_list();
    transcript();
    stream();
    let questions: Value =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/answer/questions.json")).unwrap();
    let answers: Vec<answer::Input> = questions["cases"]
        .as_array()
        .unwrap()
        .iter()
        .map(|case| serde_json::from_value(case["input"].clone()).unwrap())
        .collect();
    assert_eq!(answers.len(), 15);
    bench("answer.corpus15", SAMPLES, |_, meter| {
        meter.run(|| {
            for input in &answers {
                black_box(answer::project(black_box(input)).unwrap());
            }
        });
    });
    let items: Vec<_> = (1..=384)
        .map(|i| {
            json!({"id":format!("row-{i}"),"seq":i,"role":"assistant",
        "kind":"text", "text":"Streaming some text. ".repeat(12)})
        })
        .collect();
    let frame = serde_json::to_vec(&json!({"type":"items","machine_id":"node","session_id":"chat",
        "items":items,"from_seq":0,"to_seq":384}))
    .unwrap();
    assert_eq!(frame.len(), 123_524);
    let transport::Frame::Items(decoded) = transport::decode_frame(&frame).unwrap() else {
        panic!("expected items");
    };
    assert!(
        decoded
            .items
            .iter()
            .map(Item::json)
            .eq(items.iter().map(Value::to_string))
    );
    bench(&format!("transport.{}B", frame.len()), SAMPLES, |_, meter| {
        let decoded = meter.run(|| transport::decode_frame(black_box(&frame)).unwrap());
        assert!(matches!(decoded, transport::Frame::Items(f) if f.items.len() == 384));
    });
}
