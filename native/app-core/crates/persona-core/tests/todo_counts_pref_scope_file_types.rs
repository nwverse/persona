//! The hosts supply filed rows, untouched snapshots and raw bytes. Only the tests read the fixtures.

#![forbid(unsafe_code)]

use std::collections::{BTreeMap, BTreeSet};
use std::process::{Command, Stdio};

use persona_core::file_types::{self, FileType, SCRIPT_OR_STREAM_PROBE, script_or_stream, script_or_stream_ext};
use persona_core::{pref_scope, todo_counts};
use serde_json::{Value, json};

const MANIFEST: &str = include_str!("../../../tests/todo_counts_pref_scope_file_types_manifest.json");
const TODOS: &str = include_str!("../../../../../spec/fixtures/todo-counts/todo_counts.json");
const PREFS: &str = include_str!("../../../../../spec/fixtures/pref-scope/cases.json");
const SCRIPT: &[u8] = include_bytes!("../../../../../spec/fixtures/file-types/typescript.ts");
const SEGMENT: &[u8] = include_bytes!("../../../../../spec/fixtures/file-types/segment.ts");
const SECTIONS: [&str; 8] = [
    "needs_you",
    "can_wait",
    "working",
    "waiting",
    "todo",
    "just_finished",
    "someday",
    "done",
];
const EXTS: [&str; 12] = [
    ".ts", ".mts", ".cts", "ts", ".TS", ".Mts", ".m2ts", ".js", ".tsx", "x.ts", "", ".ts\0",
];

fn cases(domain: &str, raw: &str, count: usize) -> Vec<Value> {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    let mut doc: Value = serde_json::from_str(raw).unwrap();
    assert_eq!(doc["version"], 1);
    let cases = doc["cases"].as_array_mut().unwrap();
    let names: Vec<_> = cases.iter().map(|case| case["name"].as_str().unwrap()).collect();
    assert_eq!(names.len(), count);
    assert!(names.iter().all(|name| !name.is_empty()));
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
    assert_eq!(json!(names), manifest[domain]);
    std::mem::take(cases)
}

// Same boundary as TodoCountsFallbackTests.filed. No ranks, session state or expected counts
// cross into the projection. Check that every listed row has exactly one placement.
fn filed(case: &Value) -> Value {
    let mut sections = BTreeMap::new();
    if let Some(order) = case["expected"]["order"].as_object() {
        for (s, ids) in order {
            for id in ids.as_array().unwrap() {
                assert!(sections.insert(id.as_str().unwrap(), s.as_str()).is_none());
            }
        }
    }
    let mut rows = Vec::new();
    for t in case["input"]["todos"].as_array().unwrap() {
        let section = sections.remove(t["id"].as_str().unwrap()).unwrap();
        let (ask, delivery) = (&t["ask"], &t["delivery"]);
        let reason = if ask["outcome"] == "decide" && ask["for_briefing"] == true {
            "can_wait"
        } else if ask.is_object() {
            "owner_decides"
        } else {
            "rest"
        };
        rows.push(json!({
            "id":t["id"], "part_of":t["part_of"], "project":t["project"], "quiet":t["quiet"], "section":section,
            "closed":!t["done_at"].is_null() && matches!(section, "done" | "just_finished"),
            "reason":reason, "for_briefing":ask["for_briefing"], "independent_ask":false,
            "ask_present":t["done_at"].is_null() && ask["asked_at"].as_str().is_some_and(|s| !s.is_empty()),
            "supervision_needs_user":t["supervision"]["state"] == "needs_user",
            "delivery_owner":delivery["unblock"] == "user" && matches!(delivery["state"].as_str(), Some("pr" | "merged" | "off"))
        }));
    }
    assert!(sections.is_empty());
    json!({"rows": rows, "projects":case["input"].get("projects").cloned().unwrap_or(json!({}))})
}

fn places(input: &Value) -> Value {
    serde_json::from_str(&todo_counts::project_json(&input.to_string()).unwrap()).unwrap()
}

fn pref(input: &Value) -> Value {
    serde_json::from_str(&pref_scope::project_json(&input.to_string()).unwrap()).unwrap()
}

fn batch(operation: &str, enabled: bool, preferences: &[Value]) -> Value {
    json!({"operation":operation, "enabled":enabled, "preferences":preferences})
}

#[test]
fn all_three_corpora_in_order() {
    let mut rows = 0;
    for case in cases("todo-counts", TODOS, 11) {
        let input = filed(&case);
        rows += input["rows"].as_array().unwrap().len();
        let actual = places(&input);
        assert_eq!(actual["counts"], case["expected"]["counts"], "{}", case["name"]);
        assert_eq!(actual, case["expected"]["places"], "{}", case["name"]);
    }
    assert_eq!(rows, 71);
    for case in cases("pref-scope", PREFS, 9) {
        let (input, expected) = (&case["input"], &case["expected"]);
        let enabled = input["enabled"].as_bool().unwrap();
        let p = &input["preference"];
        assert_eq!(&pref(input), expected);
        let list = std::slice::from_ref(p);
        assert_eq!(pref(&batch("resolve_all", enabled, list)), json!({"items":[expected]}));
        let mut drift = Vec::new();
        if case["expected_drift"].as_bool().unwrap() {
            let mut entry = expected.clone();
            entry["account_value"] = p["account_value"].clone();
            entry["device_value"] = p["device_value"].clone();
            drift.push(entry);
        }
        assert_eq!(pref(&batch("drift", enabled, list)), json!({"items":drift}));
    }
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(manifest["file-types"], json!(["typescript.ts", "segment.ts"]));
    for (bytes, mime) in [(SCRIPT, "text/typescript"), (SEGMENT, "video/mp2t")] {
        for n in [bytes.len(), 512, SCRIPT_OR_STREAM_PROBE] {
            assert_eq!(file_types::project_json(&bytes[..n]).unwrap(), json!(mime).to_string());
        }
    }
    for (i, ext) in EXTS.iter().enumerate() {
        let request = json!({"ext":ext}).to_string();
        assert_eq!(file_types::project_ext_json(&request).unwrap(), (i < 3).to_string());
    }
}

fn attention_matrix(mut visit: impl FnMut(Value, bool)) {
    for section in SECTIONS {
        for reason in ["can_wait", "owner_decides", "interrupted", "future"] {
            for briefing in [None, Some(false), Some(true)] {
                for flags in 0..32 {
                    let flag = |mask| flags & mask != 0;
                    let suppressed = matches!((reason, briefing), ("can_wait", None | Some(true)))
                        && flags & 6 != 0
                        && flags & 24 == 0;
                    let alert = section == "needs_you" && !flag(1) && !suppressed;
                    visit(
                        json!({"rows":[{
                            "id":"x", "project":"p", "section":section, "closed":section=="done", "quiet":flag(1),
                            "reason":reason, "for_briefing":briefing, "ask_present":flag(2), "supervision_needs_user":flag(4),
                            "delivery_owner":flag(8), "independent_ask":flag(16)
                        }]}),
                        alert,
                    );
                }
            }
        }
    }
}

fn rollup_matrix(mut visit: impl FnMut(Value, bool)) {
    for parent in ["absent", "self", "working", "someday", "done"] {
        for section in SECTIONS {
            for flags in 0..8 {
                let outside = flags & 1 != 0;
                let child = if outside { "todo_od_x" } else { "step" };
                let mut rows = vec![json!({"id":child, "section":section, "quiet":flags&2!=0,
                    "closed":section=="done", "part_of":if parent=="self" {child} else {"p"}, "project":"step"})];
                if !matches!(parent, "self" | "absent") {
                    rows.push(json!({"id":"p", "section":parent, "quiet":flags&4!=0,"closed":parent=="done", "project":"parent"}));
                }
                visit(
                    json!({"rows":rows}),
                    !outside && matches!(parent, "working" | "someday"),
                );
            }
        }
    }
}

// A deferred decision and its steps can all be filed in Needs you. The same step can
// supply the carrier's only alert in the hub but not in the legacy Apple fallback.
fn held_parent_matrix(mut visit: impl FnMut(Value, bool, bool)) {
    for flags in 0..64 {
        let bit = |mask| flags & mask != 0;
        let parent = json!({"id":"p", "section":"needs_you", "closed":false, "quiet":bit(1),
            "reason":"can_wait", "for_briefing":true, "ask_present":true, "project":"parent"});
        let outside = bit(8);
        let step = json!({"id":if outside {"todo_od_c"} else {"c"}, "part_of":"p", "project":"child",
            "section":"needs_you", "closed":false, "quiet":bit(2), "ask_present":true,
            "reason":if bit(4) {"can_wait"} else {"owner_decides"}, "for_briefing":bit(4)});
        let mut rows = vec![parent, step];
        if bit(16) {
            rows.push(
                json!({"id":"sibling", "part_of":"p", "project":"child", "section":"needs_you",
                "closed":false, "quiet":false, "ask_present":true, "reason":"owner_decides", "for_briefing":false}),
            );
        }
        if bit(32) {
            rows.reverse();
        }
        let live = !bit(2) && !bit(4);
        visit(
            json!({"rows":rows}),
            !bit(1) && (bit(16) || (!outside && live)),
            outside && live,
        );
    }
}

#[test]
fn immediate_steps_alert_the_carrier_and_its_project_only_once() {
    let mut lifted = 0;
    held_parent_matrix(|mut input, parent_alert, outside_alert| {
        let hub = places(&input);
        let count = usize::from(parent_alert) + usize::from(outside_alert);
        assert_eq!(hub["counts"]["needs_you"], count, "{input}");
        assert_eq!(hub["places"][0]["needs_you"], count);
        let projects = &hub["places"].as_array().unwrap()[3..];
        assert_eq!(projects.last().unwrap()["project"], "parent");
        assert_eq!(projects.last().unwrap()["needs_you"], usize::from(parent_alert));
        assert_eq!(hub["counts"]["open"], projects.len());
        assert_eq!(hub["counts"]["sections"]["needs_you"], projects.len());
        if parent_alert {
            lifted += 1;
        }
        input["reader"] = json!("apple_fallback");
        let apple = places(&input);
        assert_eq!(apple["counts"]["needs_you"], usize::from(outside_alert));
        assert_eq!(apple["counts"]["sections"], hub["counts"]["sections"]);
    });
    assert_eq!(lifted, 18);

    let held = json!({"id":"p", "section":"needs_you", "closed":false, "quiet":false,
        "reason":"can_wait", "supervision_needs_user":true, "project":"a"});
    let step = json!({"id":"s", "part_of":"p", "section":"needs_you", "closed":false, "quiet":false});
    let mut list = json!({"rows":[held, step], "reader":"hub"});
    let merged = places(&managers(&list, &json!({"rows":[held]})));
    assert_eq!(merged["counts"]["needs_you"], 1);
    assert_eq!(merged["places"][3]["needs_you"], 1);
    assert_eq!(merged["places"][4]["needs_you"], 0);
    list["rows"][1]["closed"] = json!(true);
    assert_eq!(places(&list)["counts"]["needs_you"], 0);
    list["reader"] = json!("unknown");
    assert!(todo_counts::project_json(&list.to_string()).is_err());
}

#[test]
fn bounded_attention_and_rollup_keep_independent_counts() {
    let mut n = 0;
    attention_matrix(|input, alert| {
        n += 1;
        let section = input["rows"][0]["section"].as_str().unwrap();
        let actual = places(&input);
        let c = &actual["counts"];
        let open = !matches!(section, "done" | "someday");
        assert_eq!(c["open"], u8::from(open));
        assert_eq!(c["needs_you"], u8::from(alert), "{input}");
        assert_eq!(c["in_progress"], u8::from(matches!(section, "working" | "waiting")));
        assert_eq!(c["sections"].as_object().unwrap().len(), 8);
        for key in SECTIONS {
            assert_eq!(c["sections"][key], u8::from(key == section));
        }
        let p = &actual["places"];
        assert_eq!(p[0]["needs_you"], c["needs_you"]);
        assert_eq!(p.as_array().unwrap().len(), 3 + usize::from(open));
        if open {
            assert_eq!(p[3]["needs_you"], c["needs_you"]);
        }
    });
    assert_eq!(n, 3072);
    let mut n = 0;
    rollup_matrix(|mut input, carried| {
        n += 1;
        let actual = places(&input);
        let rows = input["rows"].as_array_mut().unwrap();
        rows.reverse();
        let mut expected = rows.clone();
        if carried {
            expected.pop();
        } else {
            expected.last_mut().unwrap().as_object_mut().unwrap().remove("part_of");
        }
        assert_eq!(actual, places(&input));
        assert_eq!(actual, places(&json!({"rows":expected})), "{input}");
    });
    assert_eq!(n, 320);
}

fn managers(a: &Value, b: &Value) -> Value {
    let (mut first, mut second) = (a.clone(), b.clone());
    first["manager"] = json!("primary");
    second["manager"] = json!("other");
    json!({"managers":[first,second]})
}

#[test]
fn all_manager_pairs_add_every_counter_and_keep_scoped_project_identity() {
    let cases = cases("todo-counts", TODOS, 11);
    for a in &cases {
        for b in &cases {
            let merged = places(&managers(&filed(a), &filed(b)));
            let mut expected = a["expected"]["places"].clone();
            let right = &b["expected"]["places"];
            let totals = ["open", "needs_you", "in_progress"].map(|field| format!("/counts/{field}"));
            for key in totals
                .into_iter()
                .chain(SECTIONS.map(|field| format!("/counts/sections/{field}")))
            {
                let sum =
                    expected.pointer(&key).unwrap().as_u64().unwrap() + right.pointer(&key).unwrap().as_u64().unwrap();
                *expected.pointer_mut(&key).unwrap() = json!(sum);
            }
            expected["places"][0]["needs_you"] = expected["counts"]["needs_you"].clone();
            let projects = expected["places"].as_array_mut().unwrap();
            for place in &mut projects[3..] {
                place["manager"] = json!("primary");
            }
            for mut place in right["places"].as_array().unwrap()[3..].iter().cloned() {
                place["manager"] = json!("other");
                projects.push(place);
            }
            assert_eq!(merged, expected, "{} + {}", a["name"], b["name"]);
        }
    }
}

fn preference_matrix(mut visit: impl FnMut(Value, bool)) {
    for (key, values) in [
        ("device.theme", &["", "system", "light", "dark", "on"][..]),
        ("device.language", &["", "system", "en", "zh-Hans", "ja", "dark"]),
        ("device.text_size", &["", "small", "standard", "large", "ja"]),
        ("device.settings_scroll_mode", &["", "on", "off", "large"]),
    ] {
        let bad = *values.last().unwrap();
        for enabled in [false, true] {
            for policy in ["", "account-only", "device-only", "follow-account", "future"] {
                for &a in values {
                    for &d in values {
                        for &f in values {
                            let valid = d != bad && f != bad && (!enabled || (a != bad && policy != "future"));
                            visit(
                                json!({"enabled":enabled,"preference":{"key":key,"policy":policy,"account_value":a,
                                "device_value":d,"default_value":f}}),
                                valid,
                            );
                        }
                    }
                }
            }
        }
    }
}

#[test]
fn bounded_policy_value_validation_fallback_and_drift() {
    let mut n = 0;
    preference_matrix(|input, valid| {
        n += 1;
        let enabled = input["enabled"].as_bool().unwrap();
        let raw = &input["preference"];
        let p: pref_scope::Preference = serde_json::from_value(raw.clone()).unwrap();
        let list = std::slice::from_ref(&p);
        let result = pref_scope::resolve(enabled, &p);
        let all = pref_scope::resolve_all(enabled, list);
        let drift = pref_scope::drift(enabled, list);
        assert_eq!(result.is_ok(), valid, "{input}");
        assert_eq!(all.is_ok(), valid);
        assert_eq!(drift.is_ok(), !enabled || valid);
        if !enabled {
            assert!(drift.as_ref().unwrap().is_empty());
        }
        if !valid {
            return;
        }
        let result = result.unwrap();
        assert_eq!(all.unwrap(), [result]);
        let (a, d, f) = (&raw["account_value"], &raw["device_value"], &raw["default_value"]);
        let account = enabled && matches!(raw["policy"].as_str(), Some("follow-account" | "account-only"));
        let device = !enabled || raw["policy"] != "account-only";
        let (source, value) = if account && a != "" {
            ("account", a)
        } else if device && d != "" {
            ("device", d)
        } else if f != "" {
            ("default", f)
        } else {
            ("none", f)
        };
        let actual = json!(result);
        assert_eq!(actual["source"], source, "{input}");
        assert_eq!(&actual["effective_value"], value, "{input}");
        let differs = enabled && a != "" && d != "" && a != d;
        let entries = drift.unwrap();
        assert_eq!(entries.len(), usize::from(differs));
        assert_eq!(
            actual["reason"] == "account_device_conflict",
            differs && raw["policy"] == "follow-account"
        );
        if differs {
            assert_eq!(entries[0].resolution, result);
            assert_eq!(&json!(entries[0].device_value), d);
            assert_eq!(&json!(entries[0].account_value), a);
        }
    });
    assert_eq!(n, 5300);
}

fn list_probes() -> Vec<Value> {
    let theme = json!({"key":"device.theme", "device_value":"dark", "account_value":"light"});
    let language = json!({"key":"device.language", "device_value":"ja", "account_value":"en"});
    let size = json!({"key":"device.text_size", "device_value":"large", "account_value":"large"});
    let bad = json!({"key":"unknown", "device_value":"future", "policy":"future", "account_value":"future"});
    let mut probes = Vec::new();
    for list in [
        vec![],
        vec![language, size, theme.clone()],
        vec![theme.clone(), bad.clone()],
        vec![bad.clone(), bad],
        vec![theme.clone(); 64],
        vec![theme; 65],
    ] {
        for enabled in [false, true] {
            for op in ["resolve_all", "drift"] {
                probes.push(batch(op, enabled, &list));
            }
        }
    }
    probes
}

#[test]
fn list_errors_precede_snapshot_errors_except_for_disabled_drift() {
    let lists = list_probes();
    let (groups, remainder) = lists.as_chunks::<4>();
    assert!(remainder.is_empty());
    assert_eq!(groups.len(), 6);
    for (i, (list, expected)) in groups
        .iter()
        .zip([
            None,
            None,
            Some("unsupported key"),
            Some("duplicate key"),
            Some("duplicate key"),
            Some("too many preferences"),
        ])
        .enumerate()
    {
        assert_eq!(pref(&list[1]), json!({"items":[]}));
        for index in [0, 2, 3] {
            let result = pref_scope::project_json(&list[index].to_string());
            match expected {
                Some(reason) => assert_eq!(result.unwrap_err(), format!("pref_scope: {reason}")),
                None if i == 0 => assert_eq!(result.unwrap(), r#"{"items":[]}"#),
                None => {
                    let output: Value = serde_json::from_str(&result.unwrap()).unwrap();
                    let keys: Vec<_> = output["items"]
                        .as_array()
                        .unwrap()
                        .iter()
                        .map(|v| v["key"].as_str().unwrap())
                        .collect();
                    let mut expected = vec!["device.language", "device.text_size", "device.theme"];
                    if index == 3 {
                        expected.remove(1);
                    }
                    assert_eq!(keys, expected);
                }
            }
        }
    }
}

fn byte_matrix(mut visit: impl FnMut(&[u8], FileType)) {
    use FileType::*;
    // An independent UTF-8 oracle: can a short tail be completed to one legal string?
    // 80, 90, A0 cover every possible lower bound on the first missing continuation.
    let mut tail = |bytes: &[u8]| {
        let mut completed = [0; 7];
        completed[..bytes.len()].copy_from_slice(bytes);
        let valid = str::from_utf8(bytes).is_ok()
            || [0x80, 0x90, 0xa0].into_iter().any(|next| {
                completed[bytes.len()..].fill(0x80);
                completed[bytes.len()] = next;
                (1..=3).any(|n| str::from_utf8(&completed[..bytes.len() + n]).is_ok())
            });
        visit(
            bytes,
            if valid && !bytes.contains(&0) {
                TypeScript
            } else {
                Unknown
            },
        );
    };
    tail(&[]);
    for a in 0..=u8::MAX {
        tail(&[a]);
        for b in 0..=u8::MAX {
            tail(&[a, b]);
        }
        for (lead, second) in [(0xf0, 0x90), (0xf4, 0x8f), (0xf4, 0x90), (0xed, 0x9f), (0xed, 0xa0)] {
            tail(&[b'x', lead, second, a]);
        }
    }
    for (offset, size) in [(0, 188), (4, 192)] {
        for starts in 1..=4 {
            for extra in [0, 1, size - 1] {
                for mask in 0..(1 << starts) {
                    let mut bytes = vec![0; offset + (starts - 1) * size + extra];
                    for (i, b) in bytes[offset..].iter_mut().step_by(size).enumerate() {
                        if mask & (1 << i) != 0 {
                            *b = 0x47;
                        }
                    }
                    let n = starts - usize::from(extra == 0);
                    let synced = n >= 2 && mask & ((1 << n) - 1) == (1 << n) - 1;
                    visit(
                        &bytes,
                        if !bytes.contains(&0) {
                            TypeScript
                        } else if synced {
                            TransportStream
                        } else {
                            Unknown
                        },
                    );
                }
            }
        }
    }
    // The ASCII fast path cannot reset the packet origin, skip a NUL, or
    // start validating in the middle of a code point across a block boundary.
    for n in 60..=132 {
        let prefix = vec![b'x'; n];
        for (suffix, expected) in [
            ("🦀".as_bytes(), TypeScript),
            (&[0xf0, 0x90, 0x80], TypeScript),
            (&[0xed, 0xa0], Unknown),
            (&[0x80], Unknown),
            (&[0], Unknown),
        ] {
            visit(&[prefix.as_slice(), suffix].concat(), expected);
        }
        for (offset, width) in [(0, 188), (4, 192)] {
            let mut packet = vec![b'x'; 577];
            packet[n] = 0;
            for byte in packet[offset..].iter_mut().step_by(width) {
                *byte = 0x47;
            }
            visit(&packet, TransportStream);
        }
    }
    visit(&[b'G'; 600], TypeScript);
    visit(&[0xf0, 0x9f, 0x98, b' '], Unknown);
    for n in 0..=SCRIPT_OR_STREAM_PROBE {
        visit(&SCRIPT[..n], TypeScript);
        visit(
            &SEGMENT[..n],
            if n <= 4 {
                TypeScript
            } else if n <= 188 {
                Unknown
            } else {
                TransportStream
            },
        );
    }
    visit(SCRIPT, TypeScript);
    visit(SEGMENT, TransportStream);
}

#[test]
fn every_byte_pair_truncated_rune_and_packet_start() {
    let mut n = 0;
    byte_matrix(|head, expected| {
        n += 1;
        assert_eq!(script_or_stream(head), expected, "{head:x?}");
    });
    assert_eq!(n, 68_411 + 73 * 7);
    assert_eq!(file_types::project_json(&[0]).unwrap(), "\"\"");
    assert!(file_types::project_json(&vec![0; 65536]).is_ok());
    assert!(file_types::project_json(&vec![0; 65537]).is_err());
}

fn ordered_projects() -> Value {
    let rows = ["z", "\u{10000}", "A", "\u{e000}", "z", ""]
        .into_iter().enumerate().map(|(i, project)| {
            json!({"id":i.to_string(), "section":"needs_you", "quiet":i==4, "closed":false, "project":project})
        }).collect::<Vec<_>>();
    json!({"rows":rows, "projects":{"z":"Zed", "A":"", "absent":"Absent"}})
}

#[test]
fn project_order_is_utf8_not_utf16_or_title_order() {
    let actual = places(&ordered_projects());
    let p = actual["places"].as_array().unwrap();
    assert_eq!(actual["counts"]["needs_you"], 5);
    assert_eq!(p.len(), 7);
    for (place, title) in p[3..].iter().zip(["A", "Zed", "\u{e000}", "\u{10000}"]) {
        assert_eq!(place["title"], title);
        assert_eq!(place["needs_you"], 1);
    }
}

#[test]
#[ignore = "requires Go, Swift 6.2+ and Node 24; see native/app-core/README.md"]
fn differential_against_go_swift_and_harmony() {
    let filed: Vec<_> = cases("todo-counts", TODOS, 11).iter().map(filed).collect();
    let mut lists = vec![ordered_projects()];
    attention_matrix(|list, _| lists.push(list));
    rollup_matrix(|list, _| lists.push(list));
    let mut held = Vec::new();
    held_parent_matrix(|list, _, _| held.push(list));
    assert_eq!(held.len(), 64);
    let mut preferences = list_probes();
    let mut push = |input: Value| {
        let enabled = input["enabled"].as_bool().unwrap();
        for operation in ["resolve_all", "drift"] {
            preferences.push(batch(operation, enabled, std::slice::from_ref(&input["preference"])));
        }
        preferences.push(input);
    };
    for case in cases("pref-scope", PREFS, 9) {
        push(case["input"].clone());
    }
    preference_matrix(|input, _| push(input));
    let mut probes = Vec::new();
    byte_matrix(|head, _| probes.push(head.to_vec()));
    #[derive(serde::Serialize)]
    struct Batch<'a> {
        filed: &'a [Value],
        lists: &'a [Value],
        held: &'a [Value],
        preferences: &'a [Value],
        probes: &'a [Vec<u8>],
        extensions: &'a [&'a str],
    }
    let mut child = Command::new("node")
        .arg("../../tests/todo_counts_pref_scope_file_types_differential.mjs")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    // Buffer small JSON tokens instead of doing a pipe write per token in the probe corpus.
    let mut pipe = std::io::BufWriter::new(child.stdin.take().unwrap());
    let sent = serde_json::to_writer(
        &mut pipe,
        &Batch {
            filed: &filed,
            lists: &lists,
            held: &held,
            preferences: &preferences,
            probes: &probes,
            extensions: &EXTS,
        },
    );
    let flushed = std::io::Write::flush(&mut pipe);
    drop(pipe);
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success(), "reference process: {}", output.status);
    sent.unwrap();
    flushed.unwrap();
    let go: Value = serde_json::from_slice(&output.stdout).unwrap();
    let total = filed.len() + lists.len();
    assert_eq!(go["lists"].as_array().unwrap().len(), total);
    for (i, list) in filed.iter().chain(&lists).enumerate() {
        assert_eq!(places(list), go["lists"][i], "list {i}: {list}");
    }
    assert_eq!(go["held"].as_array().unwrap().len(), held.len());
    assert_eq!(go["apple"].as_array().unwrap().len(), held.len());
    let mut divergences = 0;
    for (i, mut list) in held.iter().cloned().enumerate() {
        let hub = places(&list);
        assert_eq!(hub, go["held"][i], "Go carrier {i}: {list}");
        list["reader"] = json!("apple_fallback");
        let fallback = places(&list);
        assert_eq!(
            fallback["counts"], go["apple"][i]["counts"],
            "Swift carrier {i}: {list}"
        );
        let mut alerts = json!({});
        for p in &fallback["places"].as_array().unwrap()[3..] {
            if p["needs_you"] != 0 {
                alerts[p["project"].as_str().unwrap()] = p["needs_you"].clone();
            }
        }
        assert_eq!(alerts, go["apple"][i]["projects"], "Swift projects {i}: {list}");
        divergences += usize::from(hub != fallback);
    }
    assert_eq!(divergences, 18);
    let total = total + held.len();
    println!(
        "Held parents: {} real Go and Swift comparisons, {divergences} different reference answers",
        held.len()
    );
    assert_eq!(go["merged"].as_array().unwrap().len(), filed.len().pow(2));
    for (i, a) in filed.iter().enumerate() {
        for (j, b) in filed.iter().enumerate() {
            assert_eq!(
                places(&managers(a, b)),
                go["merged"][i * filed.len() + j],
                "manager pair {i}/{j}"
            );
        }
    }
    assert_eq!(go["preferences"].as_array().unwrap().len(), preferences.len());
    for (i, input) in preferences.iter().enumerate() {
        let actual = pref_scope::project_json(&input.to_string()).map(|s| serde_json::from_str::<Value>(&s).unwrap());
        assert_eq!(
            actual.unwrap_or(Value::Null),
            go["preferences"][i],
            "preference {i}: {input}"
        );
    }
    assert_eq!(go["probes"].as_array().unwrap().len(), probes.len());
    for (i, head) in probes.iter().enumerate() {
        assert_eq!(json!(script_or_stream(head)), go["probes"][i], "probe {i}: {head:x?}");
    }
    assert_eq!(json!(EXTS.map(script_or_stream_ext)), go["extensions"]);
    println!(
        "Go/Swift: {total} lists; Go hub: {} joins; HarmonyOS: {} counts; Go: {} preference requests, {} probes, {} extensions",
        filed.len().pow(2),
        total + filed.len().pow(2),
        preferences.len(),
        probes.len(),
        EXTS.len()
    );
}

#[test]
fn reject_ambiguous_snapshots_and_non_object_records() {
    for bad in ["null", "[]", "{}", "[[]]", "{}{}", "not json"] {
        assert!(todo_counts::project_json(bad).is_err());
        assert!(pref_scope::project_json(bad).is_err());
        assert!(file_types::project_ext_json(bad).is_err());
    }
    for bad in [
        r#"{"rows":[],"rows":[]}"#,
        r#"{"rows":[],"places":[]}"#,
        r#"{"rows":[],"managers":[]}"#,
        r#"{"rows":[["x",null,"done",true,false]]}"#,
        r#"{"rows":[],"projects":{"x":"x","\u0078":"y"}}"#,
        r#"{"rows":[{"id":"x","section":"future","closed":false,"quiet":false}]}"#,
        r#"{"rows":[{"id":"x","section":{"todo":null},"closed":false,"quiet":false}]}"#,
        r#"{"rows":[{"id":"","section":"done","closed":false,"quiet":false}]}"#,
        r#"{"rows":[{"id":"x","section":"todo","closed":false,"quiet":false},{"id":"x","section":"done","closed":true,"quiet":false}]}"#,
        r#"{"managers":[]}"#,
        r#"{"managers":[{"rows":[]}]}"#,
        r#"{"managers":[{"rows":[],"manager":"a"},{"rows":[],"manager":"a"}]}"#,
    ] {
        assert!(todo_counts::project_json(bad).is_err(), "{bad}");
    }
    for bad in [
        r#"{"preference":{"key":"device.theme","key":"device.language"}}"#,
        r#"{"preference":{"key":"device.theme","policy":{"device-only":null}}}"#,
        r#"{"preference":{"key":"device.theme","extra":false}}"#,
        r#"{"preference":{"key":"device.theme"},"preferences":null}"#,
        r#"{"preference":["device.theme"]}"#,
        r#"{"preference":{"key":"device.pwa_install"}}"#,
        r#"{"operation":"drift"}"#,
        r#"{"operation":"resolve_all","preferences":[],"expected":{}}"#,
        r#"{"operation":"drift","preferences":[]}{}"#,
    ] {
        assert!(pref_scope::project_json(bad).is_err(), "{bad}");
    }
    let mut big = r#"{"operation":"drift","preferences":[]}"#.to_owned();
    big.push_str(&" ".repeat(65536 - big.len()));
    assert!(pref_scope::project_json(&big).is_ok());
    big.push(' ');
    assert!(pref_scope::project_json(&big).is_err());
    for bad in [
        r#"{"ext":".ts","ext":".cts"}"#,
        r#"{"ext":".ts","result":true}"#,
        r#"[".ts"]"#,
    ] {
        assert!(file_types::project_ext_json(bad).is_err());
    }
}
