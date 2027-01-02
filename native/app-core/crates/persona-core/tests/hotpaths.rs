//! Opt-in host release measurements. Use parsed inputs except where the API itself takes JSON.

#[path = "../../../tests/hotpath_batches.rs"]
mod batches;
#[path = "../../../tests/hotpath_corpus.rs"]
mod inputs;
#[path = "../../../tests/hotpath_meter.rs"]
mod meter;
#[path = "../../../tests/hotpath_replays.rs"]
mod replays;

use std::hint::black_box;

use meter::{SAMPLES, bench};
use persona_core::{entries, inbox, sidebar_chats, triage};
use serde_json::{Value, json};

#[cfg(feature = "chat-replay")]
use persona_core as domain;
#[cfg(feature = "chat-replay")]
#[path = "../../../tests/hotpath_readers.rs"]
mod readers;

#[cfg(all(
    feature = "chat-replay",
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
    feature = "chat-replay",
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
    projections::measure("rust", |project, input| project(input).unwrap());
}

#[cfg(feature = "chat-replay")]
#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn reader_hotpaths() {
    use persona_core::screen_input::PixelScroll;
    readers::measure("rust", |project, input| project(input).unwrap());
    if std::env::var_os("PERSONA_BENCH_COLD").is_some() {
        return;
    }
    let bytes: Vec<_> = (0..256)
        .map(|i| {
            let mut record = [200, 1, 1, 2, (i % 4) as u8, 1, 2, 3, 0, 0, 0, 0, 0, 0, 0, 0];
            record[8..12].copy_from_slice(&(i as f32 / 4.0).to_be_bytes());
            record[12..].copy_from_slice(&(-(i as f32) / 8.0).to_be_bytes());
            record
        })
        .collect();
    let records: Vec<_> = bytes.iter().map(|b| PixelScroll::decode(b).unwrap()).collect();
    for (r, mut b) in records.iter().zip(bytes.iter().copied()) {
        b[5..8].fill(0);
        assert_eq!(r.encode().unwrap(), b);
    }
    corpus("binary.decode256", &bytes, |b| PixelScroll::decode(b).unwrap());
    corpus("binary.encode256", &records, |r| r.encode().unwrap());
    let waits = [
        (None, 0),
        (Some(21_600_001), 0),
        (Some(21_600_000), 0),
        (Some(1), 0),
        (Some(0), 0),
        (Some(-1), 0),
        (Some(-1), 1),
        (Some(-1), 2),
        (Some(-1), 3),
    ];
    corpus("scalar.wait9", &waits, |&(at, tried)| {
        persona_core::due_groups::boundary_wait_ms(at, 0, tried)
    });
}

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

fn inventory() {
    use persona_core::side_fold;
    let mut rows = Vec::new();
    let mut asks = Vec::new();
    for i in 0..128 {
        let root = format!("session-{i}");
        let side = format!("side-{i}");
        let child = format!("child-{i}");
        rows.extend([
            json!({"machine_id":"node","session_id":root,"state":"idle","space_id":"work","slot_id":root,"pane_index":0}),
            json!({"machine_id":"node","session_id":side,"state":"unread","parent_agent_id":root}),
            json!({"machine_id":"node","session_id":child,"state":"needs_you","parent_session_id":side,"is_subagent":true}),
            json!({"machine_id":"node","session_id":format!("worker-{i}"),"state":"working","space_id":"work",
                "slot_id":root,"pane_index":1,"agent_introduced":true}),
        ]);
        asks.push(json!({"machine_id":"node","session_id":child,"id":format!("ask-{i}")}));
    }
    let input = serde_json::from_value(json!({"sessions":rows,"interactions":asks})).unwrap();
    let out = serde_json::to_value(side_fold::project(&input).unwrap()).unwrap();
    assert_eq!(out["fold"].as_object().unwrap().len(), 512);
    assert_eq!(out["rows"].as_array().unwrap().len(), 128);
    assert_eq!(out["rows"][0]["state"], "needs_you");
    assert_eq!(out["cards"][127]["home"], "node/session-127");
    assert_eq!(out["cards"][127]["chat"], "node/side-127");
    bench("side_fold.512+128", SAMPLES, |_, meter| {
        meter.run(|| side_fold::project(black_box(&input)).unwrap());
    });
}

fn background() {
    use persona_core::background_fold;
    let mut items = vec![json!({"id":"start","seq":1,"ts":NOW,"kind":"text","role":"user",
        "source":{"kind":"patrol"},"text":"Check the latest updates."})];
    for i in 0..256 {
        let seq = items.len() + 1;
        let (tool, args) = if i % 4 == 0 {
            (
                "persona_tool_call",
                json!({"name":"task_get","arguments":{"id":format!("t{i}")}}),
            )
        } else {
            ("Read", json!({"file_path":format!("src/notes-{i}.md")}))
        };
        items.push(
            json!({"id":format!("use-{i}"),"seq":seq,"role":"assistant","kind":"tool_use",
            "tool_use_id":format!("call-{i}"),"tool_name":tool,"tool_input":args}),
        );
        items.push(
            json!({"id":format!("result-{i}"),"seq":seq+1,"role":"user","kind":"tool_result",
            "tool_use_id":format!("call-{i}"),"is_error":i%17 == 0,"text":"Read the latest status."}),
        );
    }
    items.push(json!({"id":"reply","seq":514,"role":"assistant","kind":"text","text":"The report is ready."}));
    let input = serde_json::from_value(json!({"items":items})).unwrap();
    let out = serde_json::to_value(background_fold::project(&input).unwrap()).unwrap();
    assert_eq!(out, json!({"folds":false,"lock":"owner_content","marked":"reply"}));
    bench("background_fold.514", SAMPLES, |_, meter| {
        meter.run(|| background_fold::project(black_box(&input)).unwrap());
    });
}

fn tool_run(n: usize, make: impl Fn(usize) -> (&'static str, Value, String)) -> persona_core::fold_changes::Input {
    let mut items = Vec::new();
    for i in 0..n {
        let (name, args, text) = make(i);
        let id = format!("call-{i}");
        items.push(json!({"kind":"tool_use","tool_use_id":id,"tool_name":name,"tool_input":args}));
        items.push(json!({"kind":"tool_result","tool_use_id":id,"text":text}));
    }
    serde_json::from_value(json!({"items":items})).unwrap()
}

fn summaries() {
    use persona_core::{fold_changes, fold_sources};
    let changes = tool_run(96, |i| {
        let path = format!("src/section{}/notes.md", i % 32);
        let context = "unchanged line\n".repeat(12);
        let args = if i % 3 == 0 {
            json!({"file_path":path,"diff":"@@ -1 +1 @@\n-old\n+new\n"})
        } else {
            json!({"file_path":path,"old_string":format!("{context}old\n{context}"),
                "new_string":format!("{context}new\n{context}")})
        };
        ("Edit", args, "ok".into())
    });
    let files = fold_changes::project(&changes).changes;
    assert_eq!(files.len(), 32);
    assert!(files.iter().all(|c| (c.add, c.del, c.exact) == (3, 3, true)));
    bench("fold_changes.96", SAMPLES, |_, meter| {
        meter.run(|| fold_changes::project(black_box(&changes)));
    });

    let sources = tool_run(68, |i| {
        let url = |id: usize| format!("https://example.org/docs/{id}");
        if i < 4 {
            return ("WebFetch", json!({"url":url(i)}), "Page contents".into());
        }
        let ids = (0..6).map(|j| (i - 4) * 5 + j);
        let text = if i % 2 == 0 {
            let links: Vec<_> = ids
                .map(|j| json!({"url":url(j),"title":format!("Guide {j}")}))
                .collect();
            format!("Links: {}", json!(links))
        } else {
            ids.map(|j| format!("Guide {j}  {}\n", url(j))).collect()
        };
        ("WebSearch", json!({"query":format!("Guide {i}")}), text)
    });
    let pages = fold_sources::project(&sources).sources;
    assert_eq!(pages.len(), 10);
    assert!(
        pages
            .iter()
            .enumerate()
            .all(|(i, entry)| entry.title == format!("Guide {i}"))
    );
    bench("fold_sources.68", SAMPLES, |_, meter| {
        meter.run(|| fold_sources::project(black_box(&sources)));
    });
}

// Keep only the parsed requests in a measured corpus. As in sort.corpus, a sample includes
// the whole loop and each result's destruction, but not fixture access or expectation checks.
fn corpus<'a, T, U>(name: &str, inputs: &'a [T], project: impl Fn(&'a T) -> U) {
    bench(name, SAMPLES, |_, meter| {
        meter.run(|| {
            for input in inputs {
                black_box(project(black_box(input)));
            }
        });
    });
}

fn navigation() {
    use persona_core::deep_links;
    let doc: Value = serde_json::from_str(include_str!("../../../../../spec/fixtures/deep-links/cases.json")).unwrap();
    let mut requests = Vec::new();
    for case in doc["parse"].as_array().unwrap() {
        let hubs: Vec<_> = case["hubs"]
            .as_array()
            .unwrap()
            .iter()
            .map(|id| &doc["hubs"][id.as_str().unwrap()])
            .collect();
        let mut expected = json!({"page":case["page"]});
        for key in ["reason", "route"] {
            if let Some(value) = case.get(key) {
                expected[key] = value.clone();
            }
        }
        let input = serde_json::from_value(json!({"operation":"parse","url":case["url"],"hubs":hubs,
            "desktop":case.get("route").is_some() || case.get("reason").is_some()}))
        .unwrap();
        assert_eq!(
            serde_json::to_value(deep_links::project(&input).unwrap()).unwrap(),
            expected
        );
        requests.push(input);
    }
    assert_eq!(requests.len(), 78);
    corpus("deep_links.parse78", &requests, |input| {
        deep_links::project(input).unwrap()
    });

    #[cfg(feature = "link-routing")]
    {
        use persona_core::link_routing::classify_url;
        let doc: Value = serde_json::from_str(include_str!(
            "../../../../../spec/fixtures/link-routing/url-classification.json"
        ))
        .unwrap();
        let mut urls = Vec::new();
        for case in doc["cases"].as_array().unwrap() {
            let url = case["url"].as_str().unwrap();
            assert_eq!(json!(classify_url(url)), case["expected"]);
            urls.push(url);
        }
        assert_eq!(urls.len(), 50);
        corpus("link_routing.urls50", &urls, |url| classify_url(url));
    }
}

fn labels() {
    use persona_core::{file_kinds, model_names};
    #[derive(serde::Deserialize)]
    struct Models {
        display: Vec<(String, String, String)>,
        same: Vec<(String, String, bool)>,
        compact: Vec<(String, String)>,
    }
    let models: Models =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/model-names/names.json")).unwrap();
    let mut ids = Vec::new();
    let mut pairs = Vec::new();
    let mut labels = Vec::new();
    for (id, name, context) in models.display {
        assert_eq!(model_names::display(&id), model_names::Display { name, context });
        ids.push(id);
    }
    for (a, b, same) in models.same {
        assert_eq!(model_names::same(&a, &b), same);
        pairs.push((a, b));
    }
    for (label, compact) in models.compact {
        assert_eq!(model_names::compact(&label), compact);
        labels.push(label);
    }
    assert_eq!((ids.len(), pairs.len(), labels.len()), (56, 31, 77));
    bench("model_names.corpus164", SAMPLES, |_, meter| {
        meter.run(|| {
            for id in &ids {
                black_box(model_names::display(black_box(id)));
            }
            for (a, b) in &pairs {
                black_box(model_names::same(black_box(a), black_box(b)));
            }
            for label in &labels {
                black_box(model_names::compact(black_box(label)));
            }
        });
    });

    let doc: Value = serde_json::from_str(include_str!("../../../../../spec/fixtures/file-kinds/kinds.json")).unwrap();
    let mut paths = Vec::new();
    for row in doc["kinds"].as_array().unwrap() {
        for ext in row["extensions"].as_array().unwrap() {
            let ext = ext.as_str().unwrap();
            for path in [
                format!("a.{ext}"),
                format!("/work/Notes 2.{}", ext.to_ascii_uppercase()),
            ] {
                let kind = file_kinds::classify(&path);
                assert_eq!(json!(kind), row["kind"]);
                assert_eq!(json!(kind.color()), row["color"]);
                paths.push(path);
            }
        }
    }
    for path in doc["other"].as_array().unwrap() {
        let path = path.as_str().unwrap();
        assert_eq!(file_kinds::classify(path), file_kinds::FileKind::Other);
        paths.push(path.to_owned());
    }
    assert_eq!(paths.len(), 426);
    corpus("file_kinds.paths426", &paths, |path| file_kinds::classify(path));
}

fn pending() {
    use persona_core::{card_actions, permission_title};
    let mut cards = Vec::new();
    for raw in [
        include_str!("../../../../../spec/fixtures/card-actions/cases.json"),
        include_str!("../../../../../spec/fixtures/card-actions/leader-and-review.json"),
    ] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        for case in doc["cases"].as_array().unwrap() {
            let input = serde_json::from_value(case["input"].clone()).unwrap();
            assert_eq!(json!(card_actions::project(&input)), case["expected"]);
            cards.push(input);
        }
    }
    assert_eq!(cards.len(), 37);
    corpus("card_actions.corpus37", &cards, card_actions::project);

    let doc: Value =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/permission-title/cases.json")).unwrap();
    let mut prompts = Vec::new();
    for case in doc["cases"].as_array().unwrap() {
        let text = |key: &str| case["input"][key].as_str().unwrap_or_default();
        let pair = (text("tool_name"), text("command"));
        assert_eq!(json!(permission_title::pick(pair.0, pair.1)), case["expected"]);
        prompts.push(pair);
    }
    assert_eq!(prompts.len(), 16);
    corpus("permission_title.corpus16", &prompts, |&(tool, command)| {
        permission_title::pick(tool, command)
    });
}

fn counts() {
    use persona_core::{counts_views, token_count::Rounding};
    let view = |rev, unread| {
        json!({"epoch":"current","rev":rev,"as_of":1234,"build":"1.0.0",
        "counts":{"agents_needs_you":{"n":1,"keys":[{"id":"card:ask"}]},"unread":{"n":unread},
            "working":{"n":3},"reviews":{"n":1},"open":{"n":6},"finished":{"n":8}},
        "totals":{"unread":unread,"working":3},"extra":true})
    };
    let kept: Vec<_> = (0..64)
        .rev()
        .map(|i| {
            json!({"hub":format!("hub-{}", i/8),
        "manager":format!("manager-{}", i%8),"view":view(1, 2)})
        })
        .collect();
    let request =
        json!({"given":{"kept":kept},"when":{"event":"arrived","hub":"hub-1","manager":"manager-0","view":view(2, 5)}});
    let input = serde_json::from_str(&request.to_string()).unwrap();
    let out = serde_json::to_value(counts_views::project(&input).unwrap()).unwrap();
    assert_eq!(out["kept"].as_array().unwrap().len(), 64);
    assert_eq!(out["kept"][8]["view"], view(2, 5));
    assert_eq!(out["totals"]["unread"], 131);
    bench("counts_views.8x8", SAMPLES, |_, meter| {
        meter.run(|| counts_views::project(black_box(&input)).unwrap());
    });

    let doc: Value = serde_json::from_str(include_str!("../../../../../spec/fixtures/token-count/cases.json")).unwrap();
    let mut tokens = Vec::new();
    for case in doc["cases"].as_array().unwrap() {
        let n = case["input"]["tokens"].as_i64().unwrap();
        for rounding in [Rounding::Decimal, Rounding::Binary64] {
            assert_eq!(rounding.count(n), case["expected"]["text"]);
            tokens.push((rounding, n));
        }
    }
    assert_eq!(tokens.len(), 52);
    corpus("token_count.labels52", &tokens, |&(rounding, n)| rounding.count(n));
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn native_projection_hotpaths() {
    use persona_core::star_prompt::{StarPromptEvent, StarPromptState};
    use persona_core::{agent_names::Reader, injected, look_colors, navigation, reply_language, usage_windows};

    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    let replies = inputs::replies();
    let texts: Vec<_> = replies
        .iter()
        .map(|r| (r["text"].as_str().unwrap(), r["full_size"].as_u64().unwrap_or(0)))
        .collect();
    let languages: Vec<_> = texts[22..].iter().map(|&(s, n)| reply_language::detect(s, n)).collect();
    assert_eq!(json!(languages), json!(["en", "en", "zh", "ja"]));
    corpus("reply_language.replies26", &texts, |&(s, n)| {
        reply_language::detect(s, n)
    });

    let crops = inputs::crops();
    for (rgba, expected) in &crops {
        assert_eq!(look_colors::project_json(rgba).unwrap(), json!(expected).to_string());
    }
    corpus("look_colors.png5", &crops[..5], |(rgba, _)| {
        look_colors::seed(rgba).unwrap()
    });
    corpus("look_colors.crop128", &crops[5..], |(rgba, _)| {
        look_colors::seed(rgba).unwrap()
    });

    let arrangements = inputs::sidebars();
    let sidebars: Vec<navigation::Input> = arrangements
        .iter()
        .cloned()
        .map(|r| serde_json::from_value(r).unwrap())
        .collect();
    let out = navigation::arrange_sidebar(&sidebars[5]);
    assert_eq!(
        (
            out.visible_keys.len(),
            out.shown.len() + out.more.len(),
            out.sections.len()
        ),
        (84, 84, 13)
    );
    corpus("navigation.sidebars6", &sidebars, navigation::arrange_sidebar);
    let aliases = inputs::aliases();
    let mut keys: Vec<_> = aliases
        .iter()
        .flat_map(|a| a["pages"]["order"].as_array().unwrap())
        .collect();
    keys.extend(
        arrangements[5]["catalog"]
            .as_array()
            .unwrap()
            .iter()
            .map(|page| &page["k"]),
    );
    let keys: Vec<_> = keys.iter().map(|k| k.as_str().unwrap()).collect();
    assert_eq!(keys.len(), 137);
    corpus("navigation.keys137", &keys, |key| navigation::canonical_page_key(key));

    let usage: Vec<usage_windows::Input> = inputs::usage()
        .into_iter()
        .map(|r| serde_json::from_value(r).unwrap())
        .collect();
    let out = usage_windows::project(&usage[1]);
    assert_eq!(out.visible.len(), 32);
    assert_eq!(out.rows[0].windows, [0, 1, 3]);
    corpus("usage_windows.accounts4+64", &usage, usage_windows::project);

    let names: Vec<(Reader, Vec<String>)> = inputs::names()
        .into_iter()
        .map(|mut r| {
            (
                serde_json::from_value(r["reader"].take()).unwrap(),
                serde_json::from_value(r["kinds"].take()).unwrap(),
            )
        })
        .collect();
    assert!(names.iter().all(|(_, kinds)| kinds.len() == 138));
    corpus("agent_names.3x138", &names, |(reader, kinds)| reader.names(kinds));

    let messages = inputs::messages();
    let texts: Vec<_> = messages.iter().map(|r| r["text"].as_str().unwrap()).collect();
    assert_eq!(
        texts.iter().filter(|s| injected::parse(s).unwrap().is_some()).count(),
        31
    );
    corpus("injected.messages146", &texts, |s| injected::parse(s).unwrap());

    let steps: Vec<(StarPromptState, Option<StarPromptEvent>, i64)> = inputs::prompts()
        .into_iter()
        .map(|mut r| {
            (
                serde_json::from_value(r["state"].take()).unwrap(),
                serde_json::from_value(r["event"].take()).unwrap(),
                r["now"].as_i64().unwrap(),
            )
        })
        .collect();
    assert_eq!(steps.len(), 141);
    corpus("star_prompt.steps141", &steps, |&(state, event, now)| {
        state.step(event, now).unwrap()
    });
}

fn forwarding() {
    use persona_core::{forward, injected};
    let counts: Vec<_> = (1..=30).collect();
    assert_eq!((forward::limit(1), forward::limit(30)), (Some(20_000), Some(2_000)));
    corpus("forward.budgets30", &counts, |&count| forward::limit(count));

    // The shared leading-context scanner is crate-private. Use its text-only consumer
    // with a known notice at the end so a failure to consume the entire prefix is visible.
    let reads = batches::reads();
    let notice = inputs::messages()[0]["text"].as_str().unwrap().to_owned();
    let prefixes: Vec<_> = reads
        .iter()
        .map(|r| format!("{}\n{notice}", r["message"].as_str().unwrap()))
        .collect();
    assert!(prefixes.iter().all(|s| injected::parse(s).unwrap().is_some()));
    corpus("forward.prefix2", &prefixes, |s| injected::parse(s).unwrap());

    // These two operations have no public typed entry. Include the production JSON codec.
    let writes = batches::writes().iter().map(Value::to_string).collect::<Vec<_>>();
    for (raw, count) in writes.iter().zip([1, 30]) {
        let out = forward::project_json(raw).unwrap();
        assert_eq!(out.matches("cut &lt;/persona-context>").count(), count);
        assert_eq!(out.matches("</persona-context>").count(), count);
    }
    corpus("forward.write_json2", &writes, |s| forward::project_json(s).unwrap());
    let reads: Vec<_> = reads.iter().map(Value::to_string).collect();
    for (raw, groups) in reads.iter().zip([0, 6]) {
        let out: Value = serde_json::from_str(&forward::project_json(raw).unwrap()).unwrap();
        assert_eq!(out["rest"], "");
        assert_eq!(out["groups"].as_array().unwrap().len(), groups);
    }
    corpus("forward.read_json2", &reads, |s| forward::project_json(s).unwrap());
}

fn relative_times() {
    use persona_core::{state::utc_timestamp, time_rule};
    let inputs = batches::times();
    let times: Vec<_> = inputs
        .iter()
        .map(|r| {
            (
                r["at"].as_str().unwrap(),
                r["now"].as_str().unwrap(),
                serde_json::from_value(r["calendar"].clone()).unwrap(),
            )
        })
        .collect();
    corpus("time_rule.parse280", &times, |(at, now, _)| {
        (utc_timestamp(at).unwrap(), utc_timestamp(now).unwrap())
    });
    corpus("time_rule.forms140", &times, |(at, now, calendar)| {
        time_rule::classify(at, now, calendar).unwrap()
    });
}

fn tool_arguments() {
    use persona_core::input_clip::{Encoding, MAX_INPUT, clip};
    for (name, encoding) in [("go", Encoding::Go), ("sdk", Encoding::Sdk)] {
        let inputs = batches::arguments(name);
        let docs: Vec<_> = inputs.iter().map(|r| r["json"].as_str().unwrap()).collect();
        assert_eq!(clip(docs[0], encoding).unwrap(), docs[0]);
        for (i, doc) in docs.iter().enumerate().skip(1) {
            let out = clip(doc, encoding).unwrap();
            assert!(out.len() <= MAX_INPUT && out.len() < doc.len());
            assert_eq!(out.contains("zz_persona_clipped"), matches!(i, 2 | 3));
        }
        corpus(&format!("input_clip.{name}5"), &docs, |s| clip(s, encoding).unwrap());
    }
}

fn filed_and_preferences() {
    use persona_core::{pref_scope, todo_counts};
    let lists: Vec<todo_counts::Input> = batches::filed()
        .into_iter()
        .map(|r| serde_json::from_value(r).unwrap())
        .collect();
    let out = todo_counts::project(&lists[1]).unwrap();
    assert_eq!(out.in_progress(), 64);
    assert_eq!(out.section(todo_counts::Section::NeedsYou), 64);
    corpus("todo_counts.filed8", &lists[..1], |s| todo_counts::project(s).unwrap());
    corpus("todo_counts.merge2x256", &lists[1..], |s| {
        todo_counts::project(s).unwrap()
    });

    let requests = batches::preferences();
    let singles: Vec<_> = requests[..9]
        .iter()
        .map(|r| {
            (
                r["enabled"].as_bool().unwrap(),
                serde_json::from_value(r["preference"].clone()).unwrap(),
            )
        })
        .collect();
    corpus("pref_scope.resolve9", &singles, |(enabled, p)| {
        pref_scope::resolve(*enabled, p).unwrap()
    });
    let lists: Vec<(bool, Vec<pref_scope::Preference>)> = requests[9..]
        .iter()
        .step_by(2)
        .map(|r| {
            (
                r["enabled"].as_bool().unwrap(),
                serde_json::from_value(r["preferences"].clone()).unwrap(),
            )
        })
        .collect();
    assert_eq!(
        lists
            .iter()
            .map(|(on, p)| pref_scope::drift(*on, p).unwrap().len())
            .sum::<usize>(),
        32
    );
    corpus("pref_scope.reports32", &lists, |(on, p)| {
        (
            pref_scope::resolve_all(*on, p).unwrap(),
            pref_scope::drift(*on, p).unwrap(),
        )
    });
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn message_and_list_hotpaths() {
    use persona_core::file_types;
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    forwarding();
    relative_times();
    tool_arguments();
    filed_and_preferences();
    corpus("file_types.extensions12", &batches::EXTENSIONS, |s| {
        file_types::script_or_stream_ext(s)
    });
    let probes = batches::probes();
    for (bytes, mime) in &probes {
        assert_eq!(json!(file_types::script_or_stream(bytes)), *mime);
    }
    corpus("file_types.probes12", &probes, |(bytes, _)| {
        file_types::script_or_stream(bytes)
    });
}

// The four snapshot readers only expose project_json. Use that production entry rather than
// cloning their private logic for a benchmark. Keep setup and shape checks outside the clock.
fn replay_json(
    batches: impl IntoIterator<Item = (&'static str, Vec<Value>)>,
    project: fn(&str) -> Result<String, &'static str>,
    check: impl Fn(&[Value]),
) {
    for (name, batch) in batches {
        let requests: Vec<_> = batch.iter().map(Value::to_string).collect();
        let out: Vec<_> = requests
            .iter()
            .map(|r| serde_json::from_str(&project(r).unwrap()).unwrap())
            .collect();
        check(&out);
        corpus(&format!("{name}.json"), &requests, |s| project(s).unwrap());
    }
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn snapshot_hotpaths() {
    use persona_core::{attention, graph_layout, minutes_wait, prompt_cache, rewind_edit};
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    replay_json(replays::rewind(), rewind_edit::project_json, |out| match out.len() {
        36 => assert_eq!(out[0]["can_edit_in_place"], true),
        26 => assert!(out.iter().any(|v| v["needs_stop"] == true)),
        8 => assert_eq!(out[1]["composer_read_only"], true),
        1 => {
            assert_eq!(out[0]["visible_item_ids"].as_array().unwrap().len(), 512);
            assert_eq!(out[0]["visible_feed_ids"].as_array().unwrap().len(), 97);
            assert_eq!(out[0]["switchers"]["old-0#0"]["current_index"], 1);
        }
        _ => unreachable!(),
    });
    for ((name, batch), count) in replays::graphs().into_iter().zip([6, 97, 154, 90, 300]) {
        replay_json([(name, batch)], graph_layout::project_json, |out| {
            assert_eq!(out[0]["order"].as_array().unwrap().len(), count);
            assert_eq!(out[0]["depth"].as_object().unwrap().len(), count);
            match count {
                97 => assert_eq!(out[0]["frames"].as_array().unwrap().len(), 3),
                154 => assert_eq!(out[0]["folds"]["p1"], 24),
                300 => assert_eq!(out[0]["edges"].as_array().unwrap().len(), 600),
                _ => (),
            }
        });
    }
    replay_json(replays::minutes(), minutes_wait::project_json, |out| match out.len() {
        10 => assert_eq!(out[3]["final_done"], 6312.5),
        17 => assert_eq!(out[0]["total_minutes"], 105),
        64 => {
            assert_eq!(out[0]["done_minutes"], 1);
            assert_eq!(out[1]["done_minutes"], 2);
            assert_eq!(out[3], json!({"line":"checking"}));
        }
        _ => unreachable!(),
    });
    replay_json(replays::cache(), prompt_cache::project_json, |out| {
        assert_eq!(
            out.iter().filter(|v| v["expired"] == true).count(),
            if out.len() == 6 { 5 } else { 48 }
        );
    });
    #[cfg(feature = "agent-bots")]
    for (name, batch) in replays::bots() {
        use persona_core::agent_bots;
        let requests: Vec<agent_bots::Input> = batch.into_iter().map(|r| serde_json::from_value(r).unwrap()).collect();
        let first = json!(agent_bots::project(&requests[0]).unwrap());
        match name {
            "bots.preview" => assert_eq!(first["previewText"].as_str().unwrap().chars().count(), 201),
            "bots.order256" => assert_eq!(first["needsYou"], 64),
            "bots.chats201" => assert_eq!(first["chats"].as_array().unwrap().len(), 200),
            _ => (),
        }
        corpus(name, &requests, |r| agent_bots::project(r).unwrap());
    }
    for ((name, batch), (total, more)) in replays::attention()
        .into_iter()
        .zip([(1, 0), (8, 0), (56, 0), (224, 204)])
    {
        let requests: Vec<attention::Input> = batch.into_iter().map(|r| serde_json::from_value(r).unwrap()).collect();
        let first = json!(attention::project(&requests[0]).unwrap());
        assert_eq!(first["needs_you"], total);
        assert_eq!(first["more"], more);
        corpus(name, &requests, |r| attention::project(r).unwrap());
    }
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn shared_projection_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    inventory();
    background();
    summaries();
    navigation();
    labels();
    pending();
    counts();
}
