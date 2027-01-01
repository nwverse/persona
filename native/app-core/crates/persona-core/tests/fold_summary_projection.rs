//! Hand-counted fixtures and bounded oracles for the two projections of one unfolded work run.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::{fold_changes, fold_sources};
use serde_json::{Value, json};

const CHANGES: &str = include_str!("../../../../../spec/fixtures/fold-changes/cases.json");
const SOURCES: &str = include_str!("../../../../../spec/fixtures/fold-sources/cases.json");
const MANIFEST: &str = include_str!("../../../tests/fold_summary_manifest.json");
const CUT: &str = "\n…（已截断，点开看全文，共 9000 字节）"; // i18n-ignore: hub clipping marker

fn summaries(input: &Value) -> Value {
    let run: fold_changes::Input = serde_json::from_str(&input.to_string()).unwrap();
    json!({"changes": fold_changes::project(&run).changes, "sources": fold_sources::project(&run).sources})
}

#[test]
fn exact_manifests_and_complete_ordered_results() {
    let names: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(names.as_object().unwrap().len(), 2);
    for (key, raw, count) in [("changes", CHANGES, 13), ("sources", SOURCES, 11)] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        assert_eq!(doc["version"], 1);
        let cases = doc["cases"].as_array().unwrap();
        let pinned = names[format!("fold-{key}")].as_array().unwrap();
        assert_eq!(pinned.len(), count);
        assert_eq!(
            pinned
                .iter()
                .map(|v| v.as_str().unwrap())
                .collect::<BTreeSet<_>>()
                .len(),
            count
        );
        assert_eq!(cases.len(), count);
        for (case, name) in cases.iter().zip(pinned) {
            assert_eq!(case["name"], *name);
            let input = serde_json::from_value(case["input"].clone()).unwrap();
            let actual = if key == "changes" {
                serde_json::to_value(fold_changes::project(&input)).unwrap()
            } else {
                serde_json::to_value(fold_sources::project(&input)).unwrap()
            };
            assert_eq!(actual, case["expected"], "{name}");
            let mut wrong = case["expected"].clone();
            let rows = wrong[key].as_array_mut().unwrap();
            if rows.len() >= 2 {
                rows.swap(0, 1)
            } else {
                rows.push(json!({}))
            }
            assert_ne!(actual, wrong, "{name}");
        }
    }
}

#[test]
fn malformed_input_is_not_an_empty_summary() {
    for bad in [
        "not JSON",
        "{}",
        "null",
        "[[]]",
        r#"{"items":null}"#,
        r#"{"items":[],"expected":{}}"#,
        r#"{"items":[null]}"#,
        r#"{"items":[[]]}"#,
        r#"{"items":[{}]}"#,
        r#"{"items":[{"kind":0}]}"#,
        r#"{"items":[{"kind":2}]}"#,
        r#"{"items":[{"kind":0,"tool_use_id":"a","tool_name":"Edit"}]}"#,
        r#"{"items":[{"kind":"tool_use","tool_use_id":"x","tool_name":{"Edit":null}}]}"#,
        r#"{"items":[{"kind":"tool_use","tool_use_id":{},"tool_name":"Edit"}]}"#,
        r#"{"items":[{"kind":"tool_use","tool_use_id":"x","tool_name":0}]}"#,
        r#"{"items":[{"kind":"tool_result","tool_use_id":"x","full_size":"9000"}]}"#,
        r#"{"items":[{"kind":"tool_result","tool_use_id":false}]}"#,
        r#"{"items":[{"kind":"tool_result","tool_use_id":"x","is_error":1}]}"#,
        r#"{"items":[{"kind":"tool_result","tool_use_id":"x","text":{}}]}"#,
        r#"{"items":[{"kind":"tool_result","tool_use_id":"x","full_size":-1}]}"#,
        r#"{"items":[{"kind":"tool_result","tool_use_id":"x","full_size":1.5}]}"#,
    ] {
        assert!(
            serde_json::from_str::<fold_changes::Input>(bad).is_err(),
            "accepted {bad}"
        );
    }
    for items in [json!([]), json!([{"kind":"future","extra":7}, {"kind":"thinking"}])] {
        assert_eq!(summaries(&json!({"items":items})), json!({"changes":[],"sources":[]}));
    }
}

fn call(id: &str, name: &str, input: Value) -> Value {
    json!({"kind":"tool_use", "tool_use_id":id, "tool_name":name, "tool_input":input})
}

fn result(id: &str, text: &str) -> Value {
    json!({"kind":"tool_result", "tool_use_id":id, "text":text})
}

fn duplicate_receipts() -> Value {
    json!({"items":[
        call("a", "Write", json!({"path":"a", "content":"x"})), result("a", "ok"),
        call("b", "WebSearch", json!({})), result("b", "https://old.example.org"),
        result("b", "https://new.example.org"),
        {"kind":"tool_result", "tool_use_id":"a", "is_error":true},
        {"kind":"tool_result", "tool_use_id":"b", "is_error":true}
    ]})
}

#[test]
fn repeated_receipts_and_relative_root_follow_the_hub() {
    assert_eq!(
        summaries(&duplicate_receipts()),
        json!({
            "changes":[], "sources":[{"url":"https://new.example.org"}]
        })
    );
    let items = json!([
        result("c", "ok"),
        call("c", "Write", json!({"path":"a/..", "content":"x"}))
    ]);
    assert_eq!(
        summaries(&json!({"items":items}))["changes"],
        json!([change(".", 1, 0, true)])
    );
}

// Every generated run checks both domains, including that irrelevant tools cannot contribute.
type Trials = Vec<(Value, Value)>;

fn change(path: &str, add: usize, del: usize, exact: bool) -> Value {
    json!({"path":path,"add":add,"del":del,"exact":exact})
}

fn edit(args: Value, add: usize, del: usize) -> (Value, Value) {
    let input = json!({"items":[call("a", "Edit", args), result("a", "ok")]});
    (input, json!({"changes":[change("f", add, del, true)],"sources":[]}))
}

// Independent line oracle: split at every LF, then remove the synthetic final field only on
// compatible sides. A dynamic-programming longest common subsequence gives unchanged lines.
fn reference_lines<'a>(s: &'a str, opposite: &str) -> Vec<&'a str> {
    if s.is_empty() {
        return Vec::new();
    }
    let mut fields: Vec<_> = s.split('\n').collect();
    if s.ends_with('\n') && (opposite.is_empty() || opposite.ends_with('\n')) {
        fields.pop();
    }
    fields
}

fn line_matrix() -> Trials {
    let mut texts = vec![String::new()];
    for _ in 0..3 {
        texts = std::iter::once(String::new())
            .chain(texts.iter().flat_map(|s| ["a", "b", "\n"].map(|c| format!("{s}{c}"))))
            .collect();
    }
    texts.extend(["a\nb\n", "\r\n", "a\n\nb", "🙂\nβ", "b\na\na", "a\nb\na"].map(String::from));
    let mut trials = vec![];
    for old in &texts {
        for new in &texts {
            let (a, b) = (reference_lines(old, new), reference_lines(new, old));
            let mut lcs = vec![vec![0; b.len() + 1]; a.len() + 1];
            for (i, left) in a.iter().enumerate() {
                for (j, right) in b.iter().enumerate() {
                    lcs[i + 1][j + 1] = if left == right {
                        1 + lcs[i][j]
                    } else {
                        lcs[i][j + 1].max(lcs[i + 1][j])
                    };
                }
            }
            let same = lcs[a.len()][b.len()];
            trials.push(edit(
                json!({"path":"f","old_string":old,"new_string":new}),
                b.len() - same,
                a.len() - same,
            ));
        }
    }
    // Keep a common line so a full replacement is observable at both limits, including equality.
    for n in [29_999, 30_000, 30_001] {
        let args = json!({"path":"f","old_string":"a\n".repeat(30_000),"new_string":"a\n".repeat(n)});
        let (add, del) = if n > 30_000 { (n, 30_000) } else { (0, 30_000 - n) };
        trials.push(edit(args, add, del));
    }
    for n in [2_999, 3_000, 3_001] {
        let args = json!({"path":"f","old_string":format!("=\n{}", "x\n".repeat(3000)),
                                     "new_string":format!("=\n{}", "y\n".repeat(n))});
        let all = usize::from(n > 3000);
        trials.push(edit(args, n + all, 3000 + all));
    }
    trials
}

#[test]
fn consecutive_edits_keep_independent_frontiers_and_merge_clean_paths() {
    let mut edits = Vec::new();
    let mut expected = 0;
    for n in [1, 24, 3, 61, 5, 7, 1] {
        // Different frontier widths in one MultiEdit. Equal ends, a repeated line
        // and the final newline must not leak into the next replacement's counts.
        edits.push(json!({"old_string":format!("same\n{}tail\n", "old\n".repeat(n)),
                          "new_string":format!("same\n{}tail\n", "new\n".repeat(n))}));
        expected += n;
    }
    let items = json!([
        call("a", "MultiEdit", json!({"path":"/src/file","edits":edits})),
        result("a", "ok"),
        call(
            "b",
            "Edit",
            json!({"path":"/src/./file", "old_string":"one\n", "new_string":"one\ntwo\n"})
        ),
        result("b", "ok")
    ]);
    assert_eq!(
        summaries(&json!({"items":items}))["changes"],
        json!([change("/src/file", expected + 1, expected, true)])
    );
}

fn edit_matrix() -> Trials {
    let mut trials = vec![];
    for (raw, path) in [
        (" ./a// ", "a"),
        ("b/../a", "a"),
        (".././../b//../a", "../../a"),
        ("/../../a", "/a"),
        ("///", "/"),
        ("//src/./a", "/src/a"),
        ("./β/../a", "a"),
    ] {
        for field in ["file_path", "notebook_path", "path"] {
            for (note, exact) in [
                ("\n…（已截断，共 42 字节）", false), // i18n-ignore: hub clip note
                ("\n…（已截断，共 ≈9 字节）", false), // i18n-ignore: approximate hub clip note
                ("\n…（已截断，共 42 字节）!", true), // i18n-ignore: near miss
                ("\n…（已截断，共 ≈ 字节）", true),   // i18n-ignore: near misses
            ] {
                let mut args = json!({"file_path":" ","notebook_path":"", "path":"ignored", "extra":[{"note":note}],
                    "edits":[{"old_string":"x","new_string":"y"},{"old_string":"z\n"},{"new_string":"a\nb\n"}]});
                args[field] = json!(raw);
                let items = json!([
                    call("a", "MultiEdit", args),
                    call("b", "Write", json!({"path":"next", "content":"1\n"})),
                    call("c", "Write", json!({"file_path":path, "content":"2"})),
                    result("c", ""),
                    result("a", ""),
                    result("b", "")
                ]);
                trials.push((
                    json!({"items":items}),
                    json!({"changes":[change(path, 4, 2, exact),change("next", 1, 0, true)],"sources":[]}),
                ));
            }
        }
    }
    for kind in ["delete", "add", "update"] {
        for (patch, n) in [
            ("", 0),
            ("\n", 1),
            ("x", 1),
            ("a\nb\n", 2),
            ("a\n\n", 2),
            ("--- a\n+++ b\n", 2),
        ] {
            let (add, del) = if kind == "delete" { (0, n) } else { (n, 0) };
            trials.push(edit(
                json!({"path":"f","diff":patch,"change":kind,"new_string":"ignored"}),
                add,
                del,
            ));
        }
        for n in 0..=3 {
            let patch = format!(
                "--- a\n+++ b\n@@\n+++ text\n--- text\n{}diff --git a b\n--- a\n+++ b\n@@\n-x\n",
                "+y\n".repeat(n)
            );
            trials.push(edit(json!({"path":"f", "diff":patch, "change":kind}), n + 1, 2));
        }
    }
    trials
}

fn search(text: &str, full_size: u64, sources: Value) -> (Value, Value) {
    let mut output = result("s", text);
    output["full_size"] = json!(full_size);
    (
        json!({"items":[call("s", "WebSearch", json!({})), output]}),
        json!({"changes":[],"sources":sources}),
    )
}

fn links_matrix() -> Trials {
    let mut trials = vec![];
    let first = json!({"url":"https://a.example.org","title":"} \" \\ {🙂"});
    let second = json!({"url":"https://b.example.org","title":"B"});
    let list = format!("[{first}, {{\"nested\":{{\"x\":1}},{}]", &second.to_string()[1..]);
    // Cut at every character boundary, including within an escape and just after each closing brace.
    for end in list.char_indices().map(|(i, _)| i).chain([list.len()]) {
        let mut pages = vec![];
        if end > first.to_string().len() {
            pages.push(&first);
        }
        if end >= list.len() - 1 {
            pages.push(&second);
        }
        for marker in ["", CUT] {
            let text = format!("https://ignored.example.org\nLinks: {}{marker}", &list[..end]);
            trials.push(search(&text, 9000, json!(pages)));
        }
    }
    for count in 0usize..=3 {
        let mut lines = Vec::new();
        let mut pages = Vec::new();
        for n in 0..count {
            let url = format!("http://example.org/{n}");
            lines.push(format!("A  B  {url}"));
            pages.push(json!({"url":url,"title":"A  B"}));
        }
        for (size, note) in [(0, CUT), (9000, ""), (9000, CUT)] {
            let kept = count.saturating_sub(usize::from(size > 0 && !note.is_empty()));
            trials.push(search(
                &format!("{}{note}", lines.join("\n")),
                size,
                json!(pages[..kept]),
            ));
        }
    }
    trials
}

fn source_matrix() -> Trials {
    let mut trials = vec![];
    for n in [0, 1, 198, 199, 200, 201, 202, 401] {
        for glyph in ["x", "β", "🙂", "\u{301}"] {
            let url = "HTTPS://Page.example.org/";
            let title = glyph.repeat(n);
            let expected = if n == 0 {
                json!({"url":url})
            } else if n > 200 {
                json!({"url":url,"title":format!("{}…", glyph.repeat(199))})
            } else {
                json!({"url":url,"title":title})
            };
            let link = json!({"url":url,"title":format!("  {title}  ")});
            for text in [format!("Links: [{link}]"), format!("  {title}  {url} ")] {
                trials.push(search(&text, 0, json!([expected])));
            }
        }
    }
    for (scheme, web) in [("http", true), ("HtTpS", true), ("ftp", false), ("httpx", false)] {
        for (path, valid) in [
            ("", false),
            ("a b", false),
            ("a\tb", false),
            ("a\nb", false),
            ("a", true),
        ] {
            let url = format!("{scheme}://{path}");
            let expected = if web && valid { json!([{"url":url}]) } else { json!([]) };
            trials.push(search(
                &format!("Links: [{}]", json!({"url":format!(" {url} ")})),
                0,
                expected,
            ));
        }
    }
    for count in 0..=12 {
        for fetch_first in [false, true] {
            let url = "https://opened.example.org";
            let mut pages = vec![json!({"url":url,"title":"First"})];
            let mut lines = vec![];
            for n in 0..count {
                let hit = format!("http://example.org/{n}");
                lines.push(hit.clone());
                if n < 9 {
                    pages.push(json!({"url":hit}));
                }
            }
            let mut items = vec![
                call("c", "WebSearch", json!({})),
                result("c", &lines.join("\n")),
                call("l", "WebSearch", json!({})),
                result(
                    "l",
                    &format!(
                        "Links: [{}]\nLinks: [{}]",
                        json!({"url":url,"title":"First"}),
                        json!({"url":url,"title":"Later"})
                    ),
                ),
                call("f", "WebFetch", json!({"url":url})),
                result("f", "ok"),
            ];
            if fetch_first {
                items.rotate_right(2);
            }
            trials.push((json!({"items":items}), json!({"changes":[],"sources":pages})));
        }
    }
    trials
}

// Optional proto.Item fields may disappear or be null. An orphan or an opaque argument must
// neither supply a result nor discard later successful edits and web calls in the same run.
fn pairing_matrix() -> Trials {
    let mut trials = vec![];
    for opaque in [
        json!(null),
        json!([]),
        json!(["raw"]),
        json!(true),
        json!("raw"),
        json!(42),
    ] {
        for name in ["Other", "Edit", "WebFetch"] {
            for failed in [false, true] {
                let items = json!([
                    {"kind":"tool_result","text":"orphan"}, {"kind":"tool_use","tool_use_id":"unnamed"},
                    result("unnamed", "https://ignored.example.org"),
                    {"kind":"tool_use","tool_name":"WebSearch"}, {"kind":"tool_result","tool_use_id":null},
                    call("", "Write", json!({"path":"empty"})), call("", "WebSearch", json!({})),
                    result("", "https://empty.example.org"), call("o", name, opaque.clone()), result("o", "ok"),
                    call("w", "Write", json!({"path":"file", "content":"hi"})),
                    call("s", "WebSearch", json!({})),
                    {"kind":"tool_result","tool_use_id":"s","text":"https://example.org", "is_error":failed},
                    {"kind":"tool_result","tool_use_id":"w","is_error":failed}
                ]);
                let expected = if failed {
                    json!({"changes":[],"sources":[]})
                } else {
                    json!({"changes":[change("file",1,0,true)],"sources":[{"url":"https://example.org"}]})
                };
                trials.push((json!({"items":items}), expected));
            }
        }
    }
    trials
}

fn matrices() -> [(&'static str, Trials, usize); 5] {
    [
        ("Myers", line_matrix(), 2122),
        ("paths, clipping and patches", edit_matrix(), 114),
        ("truncated results", links_matrix(), 246),
        ("web sources", source_matrix(), 110),
        ("pairing and opaque arguments", pairing_matrix(), 36),
    ]
}

#[test]
fn bounded_invariants() {
    for (name, trials, count) in matrices() {
        assert_eq!(trials.len(), count, "{name}");
        for (i, (input, expected)) in trials.iter().enumerate() {
            assert_eq!(&summaries(input), expected, "{name} state {i}");
        }
        println!("{name}: {} states", trials.len());
    }
}

#[test]
#[ignore = "needs Go, Node 24 and web/npm ci; see native/app-core/README.md"]
fn differential_against_go_and_web() {
    let mut inputs = Vec::new();
    for raw in [CHANGES, SOURCES] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        inputs.extend(doc["cases"].as_array().unwrap().iter().map(|c| c["input"].clone()));
    }
    for (_, trials, _) in matrices() {
        inputs.extend(trials.into_iter().map(|(input, _)| input));
    }
    let shared = inputs.len();
    inputs.push(duplicate_receipts());
    // Give the synthetic runs normal transcript metadata so the real Web step builder can read them.
    for input in &mut inputs {
        for (i, item) in input["items"].as_array_mut().unwrap().iter_mut().enumerate() {
            if item.get("id").is_none() {
                item["id"] = json!(format!("row{i}#0"));
                item["seq"] = json!(i + 1);
                item["role"] = if item["kind"] == "tool_use" {
                    json!("assistant")
                } else {
                    json!("user")
                };
            }
        }
    }
    let mut child = Command::new("node")
        .arg(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../tests/fold_summary_oracles.mjs"
        ))
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    serde_json::to_writer(child.stdin.take().unwrap(), &inputs).unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success(), "Go/Web oracle failed");
    let oracles: Value = serde_json::from_slice(&output.stdout).unwrap();
    for key in ["go", "web"] {
        assert_eq!(oracles[key].as_array().unwrap().len(), inputs.len());
    }
    for (i, input) in inputs[..shared].iter().enumerate() {
        let rust = summaries(input);
        for key in ["go", "web"] {
            assert_eq!(oracles[key][i], rust, "{key} run {i}");
        }
    }
    println!("Go and Web: {shared} complete runs matched for both summaries");
    // A second, failed receipt is outside the common one-result contract. Pin both real
    // behaviors rather than re-pairing steps in the Web adapter to hide the difference.
    assert_eq!(oracles["go"][shared], summaries(&inputs[shared]));
    assert_eq!(oracles["web"][shared], json!({"changes":[],"sources":[]}));
    assert_ne!(oracles["go"][shared], oracles["web"][shared]);
    println!("Duplicate-receipt probe: Go/Rust retained the last successful search; Web saw the final error");
}
