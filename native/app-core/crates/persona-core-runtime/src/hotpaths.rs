//! Opt-in release measurements. Being a unit test lets us time the real worker's publish without a public hook.

#[path = "../../../tests/hotpath_meter.rs"]
mod meter;

use std::hint::black_box;
use std::sync::Arc;
use std::time::Duration;

use meter::{SAMPLES, bench};
use persona_core::Item;
use persona_core::cache_format::{self, Kind};
use persona_core::continuity::{Batch, Gap, Reducer};
use serde_json::json;

use super::wire::{self, Action, ChatEvent, ChatPatch, ChatSnapshot, ListOp, WireBatch};
use super::{Host, Runtime, Worker};

const CHAT: &str = "node/chat";
const ROWS: i64 = 512;
const TIMEOUT: Duration = Duration::from_secs(5);

struct Quiet;
impl Host for Quiet {
    fn run(&self, effect: &[u8]) {
        panic!("unexpected effect: {:?}", wire::decode::<wire::Effect>(effect));
    }
}

fn line(seq: i64, text: &str) -> serde_json::Value {
    json!({"id": format!("row-{seq}"), "seq":seq, "kind":"text", "role":"assistant", "text":text})
}

fn update(json: &str) -> Batch {
    Batch {
        items: Item::list_from_json(json).unwrap(),
        from_seq: Some(ROWS - 1),
        to_seq: Some(ROWS),
        ..Batch::default()
    }
}

fn check(bytes: &[u8], expected: &str) {
    let patch: ChatPatch = wire::decode(bytes).unwrap();
    assert_eq!(patch.covered, ROWS);
    assert!(matches!(patch.ops.as_slice(), [ListOp::Update { index: 511, json, .. }] if json == expected));
}

// Two long exchanges. Match the disk codec's separate header and payload, without timing IO or a concatenation.
fn cache() {
    let reply = meter::mixed_reply();
    let items: Vec<_> = (1..=128)
        .map(|seq| {
            if matches!(seq, 1 | 65) {
                json!({"id":format!("row-{seq}"), "seq":seq, "role":"user", "kind":"text", "text":"Review this."})
            } else {
                line(seq, &reply)
            }
        })
        .collect();
    let snapshot = ChatSnapshot {
        items_json: serde_json::to_string(&items).unwrap(),
        history: Some("history".into()),
        covered: 128,
        has_more: Some(true),
        loaded_once: true,
    };
    let payload = wire::encode(&snapshot);
    let header = cache_format::encode_header(Kind::Chat, &payload);
    let file = [header.as_slice(), &payload].concat();
    assert_eq!(&header[..9], b"PCACHE01\x02");
    assert_eq!(cache_format::decode(Kind::Chat, &file).unwrap(), payload);
    bench(&format!("cache.crc32.{}B", payload.len()), SAMPLES, |_, meter| {
        assert_eq!(
            meter.run(|| cache_format::encode_header(Kind::Chat, black_box(&payload))),
            header
        );
    });
    bench("cache.encode128", SAMPLES, |_, meter| {
        let encoded = meter.run(|| {
            let bytes = wire::encode(black_box(&snapshot));
            (cache_format::encode_header(Kind::Chat, &bytes), bytes)
        });
        assert_eq!(encoded.0, header);
        assert_eq!(encoded.1, payload);
    });
    bench("cache.decode128", SAMPLES, |_, meter| {
        let decoded: ChatSnapshot = meter.run(|| {
            let bytes = cache_format::decode(Kind::Chat, black_box(&file)).unwrap();
            wire::decode(bytes).unwrap()
        });
        assert_eq!(decoded, snapshot);
    });
}

/// Queue a burst while the worker is busy, then run it on the metered thread. The producer threads
/// race to enqueue, but not against the disk. Count actual worker allocations, not just dispatch copies.
#[test]
#[ignore = "host-only release benchmark with disk IO; see native/app-core/README.md"]
fn storage_hotpaths() {
    use std::fs;
    use std::sync::Mutex;
    use std::sync::atomic::Ordering;
    use std::sync::mpsc::channel;
    use wire::LaunchSnapshot;

    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    struct Sandbox(std::path::PathBuf);
    impl Drop for Sandbox {
        fn drop(&mut self) {
            let _ = fs::remove_dir_all(&self.0);
        }
    }
    let path = std::env::temp_dir().join(format!(
        "persona-hotpaths-{:010}-{:016x}",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap()
            .as_nanos()
    ));
    fs::create_dir(&path).unwrap();
    let sandbox = Sandbox(path);
    let dir = &sandbox.0;
    let force = wire::encode(&Action::FlushStorage);
    let mut generation = 0;
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    bench("storage.backlog32", 24, |_, meter| {
        generation += 1;
        let (sender, receiver) = channel();
        let rt = Runtime {
            sender,
            shared: Arc::default(),
            worker: Mutex::new(None),
            join_on_drop: false,
        };
        let mut worker = Worker::new(Arc::new(Quiet), rt.shared.clone());
        worker.add_scope(String::new(), dir.to_str().unwrap().into());
        std::thread::scope(|scope| {
            for i in 0..4 {
                let (rt, force) = (&rt, &force);
                scope.spawn(move || {
                    for turn in 0..8 {
                        let snapshot = LaunchSnapshot {
                            sessions_json: format!(r#"[{{"id":"{i}-{turn}"}}]"#),
                            saved_at_unix: generation,
                            ..Default::default()
                        };
                        assert!(rt.dispatch_owned(wire::encode(&Action::SaveLaunch {
                            scope: String::new(),
                            snapshot
                        })));
                        assert!(rt.dispatch(force));
                    }
                });
            }
        });
        rt.stop();
        assert_eq!(rt.shared.pending.load(Ordering::Acquire), 64);
        meter.run(|| worker.run(receiver));
        assert!(rt.flush(Duration::ZERO));
        let bytes = fs::read(dir.join("snapshot.bin")).unwrap();
        let snapshot: LaunchSnapshot = wire::decode(cache_format::decode(Kind::Launch, &bytes).unwrap()).unwrap();
        assert_eq!(snapshot.saved_at_unix, generation);
        assert!(snapshot.sessions_json.contains("-7"));
    });
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn hotpaths() {
    assert!(!std::hint::black_box(cfg!(debug_assertions)), "use --release");
    let snapshot = ChatSnapshot {
        items_json: serde_json::to_string(&(1..=ROWS).map(|i| line(i, "history")).collect::<Vec<_>>()).unwrap(),
        covered: ROWS,
        loaded_once: true,
        ..ChatSnapshot::default()
    };
    let open = wire::encode(&Action::OpenChat {
        chat: CHAT.into(),
        snapshot: snapshot.clone(),
    });
    // A streaming replacement, not a no-op or an ever-growing transcript. Each cycle resets to a short reply.
    let pushes: Vec<_> = (1..=100)
        .map(|i| {
            let item = line(ROWS, &"chunk ".repeat(i * 8)).to_string();
            let items_json = format!("[{item}]");
            let action = wire::encode(&Action::Chat {
                chat: CHAT.into(),
                event: ChatEvent::Pushed {
                    batch: WireBatch {
                        items_json: items_json.clone(),
                        from_seq: Some(ROWS - 1),
                        to_seq: Some(ROWS),
                        ..WireBatch::default()
                    },
                },
            });
            (item, items_json, action)
        })
        .collect();
    let push = |i: usize| &pushes[i % pushes.len()];

    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    cache();
    let mut reducer = Reducer::new();
    reducer.restore(
        Item::list_from_json(&snapshot.items_json).unwrap(),
        None,
        ROWS,
        None,
        true,
    );
    bench("continuity.apply", SAMPLES, |i, meter| {
        let (item, json, _) = push(i);
        let batch = update(json);
        assert_eq!(meter.run(|| reducer.apply(black_box(batch))), Gap::None);
        assert_eq!(reducer.items().len(), ROWS as usize);
        assert_eq!(reducer.items().last().unwrap().json(), item);
    });

    // A synchronous worker owns this chat; the Runtime's background worker is idle. Drain each patch between
    // publications exactly as on the threaded path. The reducer work and drain aren't charged to patch construction.
    let rt = Runtime::new(Arc::new(Quiet));
    let mut worker = Worker::new(Arc::new(Quiet), rt.shared.clone());
    worker.action(&open, |_| unreachable!());
    let first = rt.drain(CHAT);
    let patch: ChatPatch = wire::decode(&first).unwrap();
    assert_eq!(patch.ops.len(), ROWS as usize);
    bench("patch.encode512", SAMPLES, |_, meter| {
        assert_eq!(meter.run(|| wire::encode(black_box(&patch))), first);
    });
    bench("patch.publish", SAMPLES, |i, meter| {
        let (item, json, _) = push(i);
        let step = worker.chats.get_mut(CHAT).unwrap().session.received(update(json));
        assert!(step.requests.is_empty());
        meter.run(|| worker.publish(black_box(CHAT)));
        check(&rt.drain(CHAT), item);
    });
    drop(worker);

    // Real threaded dispatch. Flush is only a barrier, never charged to dispatch or drain. Count allocations on
    // the caller only; worker-side allocations are measured synchronously above.
    assert!(rt.dispatch(&open) && rt.flush(TIMEOUT));
    let _ = rt.drain(CHAT);
    bench("runtime.dispatch", SAMPLES, |i, meter| {
        let (item, _, action) = push(i);
        assert!(meter.run(|| rt.dispatch(black_box(action))));
        assert!(rt.flush(TIMEOUT));
        check(&rt.drain(CHAT), item);
    });
    bench("runtime.drain", SAMPLES, |i, meter| {
        let (item, _, action) = push(i);
        assert!(rt.dispatch(action) && rt.flush(TIMEOUT));
        check(&meter.run(|| rt.drain(black_box(CHAT))), item);
    });
    bench("runtime.drain512", SAMPLES, |_, meter| {
        assert!(rt.dispatch(&open) && rt.flush(TIMEOUT));
        let bytes = meter.run(|| rt.drain(black_box(CHAT)));
        assert_eq!(wire::decode::<ChatPatch>(&bytes).unwrap().ops.len(), ROWS as usize);
    });
}
