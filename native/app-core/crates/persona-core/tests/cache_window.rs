//! Expectations come from the Apple sources listed in spec/fixtures/cache-window/README.md.

use persona_core::Item;
use persona_core::cache_window::{self, MAX_CHAT_BYTES};
use serde_json::{Value, json};
use std::sync::Arc;

fn items(json: &str) -> Vec<Arc<Item>> {
    Item::list_from_json(json).unwrap().into_iter().map(Arc::new).collect()
}

#[test]
fn apple_tail_cases() {
    let corpus: Value =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/cache-window/tails.json")).unwrap();
    assert_eq!(corpus["version"], 1);
    let cases = corpus["cases"].as_array().unwrap();
    assert_eq!(cases.len(), 7);
    for case in cases {
        let all = items(&case["items"].to_string());
        let window = cache_window::tail(&all);
        let ids: Vec<_> = window.iter().map(|item| &item.id).collect();
        assert_eq!(json!(ids), case["expected_ids"], "{}", case["name"]);
        assert_eq!(window.len() < all.len(), case["has_more"], "{}", case["name"]);
    }
}

#[test]
fn duplicates_in_window_metadata_keep_the_first_value_and_original_bytes() {
    let raw = r#"[{"id":"start","seq":1,"role":"user","kind":"text"},{ "id":"call","kind":"tool_use","seq":2,"tool_use_id":"t","tool_name":"Agent","tool_name":"Read"},{"id":"q1","seq":3,"kind":"text","role":"user"},{"id":"q2","seq":4,"kind":"text","role":"user"},{"id":"end","id":0,"seq":5,"task":{"kind":"agent","kind":false,"tool_use_id":"t"},"task":null}]"#;
    assert_eq!(cache_window::items_json(cache_window::tail(&items(raw)), 0), raw);
    let raw = r#"[{"id":"a","seq":1,"role":"user","kind":"text"},{"id":"b","seq":2,"role":"user","kind":"text"},{"id":"c","seq":3,"role":"user","kind":"text","queued":true,"queued":false}]"#;
    assert_eq!(cache_window::items_json(cache_window::tail(&items(raw)), 0), raw);
}

#[test]
fn drops_images_only_above_the_encoded_cap_and_never_trims_text_again() {
    let mixed = items(r#"[{"id":"q","kind":"text"},{"id":"i","kind":"image"},{"id":"j","kind":"image"}]"#);
    let json = cache_window::items_json(&mixed, 0);
    assert_eq!(cache_window::items_json(&mixed, MAX_CHAT_BYTES - json.len()), json);
    assert_eq!(
        cache_window::items_json(&mixed, MAX_CHAT_BYTES - json.len() + 1),
        r#"[{"id":"q","kind":"text"}]"#
    );
    let big = format!(r#"{{"id":"q","kind":"text","text":"{}"}}"#, "a".repeat(6 << 20));
    let mixed = items(&format!(r#"[{{"id":"first"}},{{"kind":"image","id":"pic"}},{big}]"#));
    assert_eq!(
        cache_window::items_json(&mixed, 13),
        format!(r#"[{{"id":"first"}},{big}]"#)
    );
}

#[test]
fn a_synthetic_projection_cannot_commit_a_partial_line_or_an_overlapping_fold() {
    let all = items(
        r#"[{"id":"ok","seq":1},{"id":"line","seq":2},{"id":"f","seq":2,"fold":{"through_seq":4}},{"id":"plan","seq":8,"fold":{"retained_from_seq":4,"through_seq":9}}]"#,
    );
    let (prefix, covered) = cache_window::committed(&all, 7);
    assert_eq!(covered, 1);
    assert_eq!(prefix.len(), 1);
    assert_eq!(prefix[0].id, "ok");
    assert_eq!(cache_window::committed(&all, 9).0.len(), all.len());
}

#[test]
fn bounded_question_and_line_sequences_keep_the_exact_suffix() {
    // All short interleavings of genuine questions, queued input, wakes and assistant lines. The oracle
    // selects whole sequence groups, independently of the implementation's item-level cursors.
    for len in 0..=6 {
        for digits in 0..4usize.pow(len) {
            let mut questions = Vec::new();
            let mut rows = Vec::new();
            for i in 0..len {
                let kind = (digits >> (2 * i)) & 3;
                let seq = i / 2 + 1;
                if kind == 0 {
                    questions.push(seq);
                }
                rows.push(json!({"id": i.to_string(), "seq": seq, "kind":"text",
                    "role": if kind == 3 {"assistant"} else {"user"}, "queued":kind == 1, "wake":kind == 2}));
            }
            let all = items(&json!(rows).to_string());
            let window = cache_window::tail(&all);
            let floor = questions.iter().rev().nth(1).copied().unwrap_or_default() as i64;
            assert!(
                window
                    .iter()
                    .map(|item| item.json())
                    .eq(all.iter().filter(|item| item.seq >= floor).map(|item| item.json()))
            );
        }
    }
}
