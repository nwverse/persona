//! The trace for the optional real-reader differential contains requests only, never answers.
use std::collections::BTreeSet;

use persona_core::{counts_views, token_count};
use serde_json::{Value, json};

const MANIFEST: &str = include_str!("../../../tests/counts_manifest.json");
const VIEWS: &str = include_str!("../../../../../spec/fixtures/counts/views.json");
const TOKENS: &str = include_str!("../../../../../spec/fixtures/token-count/cases.json");

fn check(kind: &str, source: &str, input: &Value, expected: &Value) -> Value {
    if std::env::var_os("PERSONA_COUNTS_TRACE").is_some() {
        println!("counts-input: {kind} {source} {input}");
    }
    let raw = match kind {
        "counts_views" => counts_views::project_json(&input.to_string()),
        "token_count" => token_count::project_json(&input.to_string()),
        _ => unreachable!(),
    }
    .unwrap_or_else(|e| panic!("{e}: {input}"));
    let actual: Value = serde_json::from_str(&raw).unwrap();
    assert_eq!(&actual, expected, "{input}");
    actual
}

#[test]
fn every_fixture_in_order_with_its_complete_answer() {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 2);
    for (kind, raw, count) in [("counts_views", VIEWS, 14), ("token_count", TOKENS, 26)] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        assert_eq!(doc["version"], 1);
        let cases = doc["cases"].as_array().unwrap();
        let names = manifest[kind].as_array().unwrap();
        assert_eq!((cases.len(), names.len()), (count, count));
        let mut seen = BTreeSet::new();
        for (case, name) in cases.iter().zip(names) {
            assert_eq!(&case["name"], name);
            assert!(seen.insert(name.as_str().unwrap()));
            if kind == "counts_views" {
                let input = json!({"given":case["given"], "when":case["when"]});
                check(kind, "fixture", &input, &case["then"]);
            } else {
                check(kind, "fixture", &case["input"], &case["expected"]);
                let n = case["input"]["tokens"].as_i64().unwrap();
                assert_eq!(token_count::Rounding::Binary64.count(n), case["expected"]["text"]);
            }
        }
    }
}

// A four-slot model, in canonical order. The inputs deliberately arrive in reverse order.
const SLOTS: [(&str, &str); 4] = [("a", "m"), ("a", "z"), ("b", "m"), ("b", "z")];

fn row(slot: usize, epoch: &str, rev: u32, n: u32) -> Value {
    let (hub, manager) = SLOTS[slot];
    let mut counts = json!({"agents_needs_you":{"n":n}});
    if slot % 2 == 1 {
        counts["todos_needs_you"] = json!({"n":0});
    }
    if slot >= 2 {
        counts["persona_cards"] = json!({"n":2,"more":2});
    }
    json!({"hub":hub, "manager":manager, "view":{
        "epoch":epoch, "rev":rev, "as_of":100 - n, "build":"sample", "counts":counts
    }})
}

fn answer(slots: &[Option<Value>; 4]) -> Value {
    let kept: Vec<_> = slots.iter().flatten().collect();
    let mut totals = json!({});
    if !kept.is_empty() {
        let sum: u64 = kept
            .iter()
            .map(|v| v["view"]["counts"]["agents_needs_you"]["n"].as_u64().unwrap())
            .sum();
        totals["agents_needs_you"] = json!(sum);
    }
    if slots[1].is_some() || slots[3].is_some() {
        totals["todos_needs_you"] = json!(0);
    }
    let cards = slots[2..].iter().flatten().count() * 2;
    if cards > 0 {
        totals["persona_cards"] = json!(cards);
    }
    json!({"kept":kept,"totals":totals})
}

fn arrival(mut row: Value) -> Value {
    row["event"] = json!("arrived");
    row
}

#[test]
fn every_source_subset_target_epoch_revision_and_lifecycle_event() {
    for mask in 0..16 {
        let slots: [Option<Value>; 4] =
            std::array::from_fn(|i| (mask & (1 << i) != 0).then(|| row(i, "e", 3, (i + 1) as u32)));
        let given = json!({"kept":slots.iter().rev().flatten().collect::<Vec<_>>()});
        let verify = |event: Value, after: &[Option<Value>; 4]| {
            let request = json!({"given":given, "when":event});
            check("counts_views", "matrix", &request, &answer(after));
        };
        for (i, (hub, manager)) in SLOTS.into_iter().enumerate() {
            for epoch in ["e", "other"] {
                for rev in [0, 3, 4] {
                    let candidate = row(i, epoch, rev, 0);
                    let mut after = slots.clone();
                    if slots[i].is_none() || epoch == "other" || rev == 4 {
                        after[i] = Some(candidate.clone());
                    }
                    verify(arrival(candidate), &after);
                }
            }
            // The transport also sends an explicit null before the adapter emits arrivedEmpty.
            verify(
                json!({"event":"arrived","hub":hub,"manager":manager,"view":null}),
                &slots,
            );
            for event in ["arrivedEmpty", "wentOffline", "leftRoster", "unavailable"] {
                let mut after = slots.clone();
                if matches!(event, "leftRoster" | "unavailable") {
                    after[i] = None;
                }
                verify(json!({"event":event,"hub":hub,"manager":manager}), &after);
            }
        }
        for (hub, range) in [("a", 0..2), ("b", 2..4)] {
            verify(json!({"event":"restarted","hub":hub}), &slots);
            let mut after = slots.clone();
            after[range].fill(None);
            for event in ["signedOut", "unsupported"] {
                verify(json!({"event":event,"hub":hub}), &after);
            }
        }
    }
}

#[test]
fn interleaved_events_use_the_actual_previous_snapshot_and_do_not_resurrect_dropped_sources() {
    let mut slots = [None, None, None, None];
    let mut kept = json!([]);
    let mut step = |when: Value, change: Option<(usize, Option<Value>)>| {
        if let Some((i, view)) = change {
            slots[i] = view;
        }
        let request = json!({"given":{"kept":kept}, "when":when});
        kept = check("counts_views", "sequence", &request, &answer(&slots))["kept"].take();
    };
    for i in [2, 1, 0] {
        let value = row(i, "e", 3, 4);
        step(arrival(value.clone()), Some((i, Some(value))));
    }
    step(json!({"event":"arrivedEmpty","hub":"a","manager":"m"}), None);
    step(json!({"event":"restarted","hub":"b"}), None);
    step(arrival(row(0, "e", 3, 2)), None);
    let next = row(0, "new", 0, 8);
    step(arrival(next.clone()), Some((0, Some(next))));
    step(json!({"event":"unavailable","hub":"a","manager":"z"}), Some((1, None)));
    step(json!({"event":"signedOut","hub":"b"}), Some((2, None)));
    step(json!({"event":"wentOffline","hub":"b","manager":"m"}), None);
    step(json!({"event":"leftRoster","hub":"a","manager":"m"}), Some((0, None)));
    let reconnect = row(2, "e", 1, 1);
    step(arrival(reconnect.clone()), Some((2, Some(reconnect))));
    step(json!({"event":"unsupported","hub":"b"}), Some((2, None)));
}

#[test]
fn raw_views_keep_unknown_ids_rows_optional_totals_and_exact_extension_numbers() {
    let view = r#"{"epoch":"x","rev":7,"build":"old","as_of":10,"extra":1234567890123456789012345,"counts":{"future":{"n":2,"bot_homes":1,"more":1,"keys":[{"id":"card:c","cards":["c"],"extra":true}],"held":[{"id":"card:h","why":"later"}]}},"totals":{"not_in_counts":42}}"#;
    let given = format!(r#"{{"kept":[{{"hub":"a","manager":"m","view":{view}}}]}}"#);
    for when in [
        json!({"event":"arrived","hub":"a","manager":"m","view":null}),
        json!({"event":"arrivedEmpty","hub":"a","manager":"m","view":null}),
        json!({"event":"arrived","hub":"a","manager":"m","view":{
            "epoch":"x","rev":7,"as_of":11,"build":"new","counts":{}}}),
    ] {
        let raw = counts_views::project_json(&format!(r#"{{"given":{given},"when":{when}}}"#)).unwrap();
        assert!(raw.contains(view));
        let result: Value = serde_json::from_str(&raw).unwrap();
        assert_eq!(result["totals"], json!({"future":2}));
    }
}

#[test]
fn escaped_ids_share_totals_and_cannot_bypass_duplicate_checks() {
    let view = r#"{"epoch":"\u0065","rev":2,"build":"t","as_of":0,"counts":{"\u0078":{"n":2}}}"#;
    let request = format!(
        r#"{{"given":{{"kept":[{{"hub":"a","manager":"m","view":{view}}}]}},
        "when":{{"event":"arrived","hub":"b","manager":"m","view":{view}}}}}"#
    );
    let plain = request.replacen(r"\u0078", "x", 1);
    let out = counts_views::project_json(&plain).unwrap();
    assert!(out.contains(view));
    assert_eq!(serde_json::from_str::<Value>(&out).unwrap()["totals"], json!({"x":4}));
    let duplicate = request.replacen(r#""counts":{"#, r#""counts":{"x":{"n":1},"#, 1);
    assert_eq!(
        counts_views::project_json(&duplicate),
        Err("counts_views: invalid input")
    );
}

#[test]
fn extension_ids_contribute_only_while_present_and_never_come_from_copied_totals() {
    for mask in 0..16 {
        for n in [0, 7] {
            let mut kept = vec![];
            for i in 0..4 {
                let mut source = row(i, "first", 2, 1);
                source["view"]["totals"] = json!({"stale":99});
                if mask & (1 << i) != 0 {
                    source["view"]["counts"]["future"] = json!({"n":n, "scope":{"id":i}});
                }
                kept.push(source);
            }
            let mut next = row(0, "next", 0, 1);
            next["view"]["counts"] = json!({"new_id":{"n":4,"extra":[{"v":"a"},null]}});
            let input = json!({"given":{"kept":kept},"when":arrival(next.clone())});
            kept[0] = next;
            let mut totals = json!({"agents_needs_you":3,"todos_needs_you":0,"persona_cards":4,"new_id":4});
            let remaining = (mask & 0b1110_u32).count_ones();
            if remaining != 0 {
                totals["future"] = json!(remaining * n);
            }
            check(
                "counts_views",
                "extension",
                &input,
                &json!({"kept":kept,"totals":totals}),
            );
        }
    }
}

#[test]
fn relay_limit_is_per_view_not_per_snapshot() {
    let mut value = row(0, "a", 0, 1)["view"].take();
    value["padding"] = json!("");
    let room = (16 << 10) - value.to_string().len();
    value["padding"] = json!("x".repeat(room));
    assert_eq!(value.to_string().len(), 16 << 10);
    let exact = json!({"hub":"a","manager":"m","view":value});
    let mut request = json!({"given":{"kept":[exact]},"when":{"event":"arrived","hub":"b","manager":"m","view":value}});
    let result = counts_views::project_json(&request.to_string()).unwrap();
    assert_eq!(
        serde_json::from_str::<Value>(&result).unwrap()["totals"],
        json!({"agents_needs_you":2})
    );
    value["padding"] = json!("x".repeat(room + 1));
    request["when"]["view"] = value;
    assert!(counts_views::project_json(&request.to_string()).is_err());
}

#[test]
fn malformed_or_ambiguous_inputs_are_not_noops_or_zeroes() {
    for bad in ["", "bad", "null", "[]", "{}"] {
        assert!(counts_views::project_json(bad).is_err());
        assert!(token_count::project_json(bad).is_err());
    }
    let reject = |input: Value| assert!(counts_views::project_json(&input.to_string()).is_err(), "{input}");
    let valid = row(0, "e", 3, 1);
    let restart = json!({"event":"restarted","hub":"a"});
    for when in [
        json!(["signedOut", "a"]),
        json!({"event":"unknown","hub":"a"}),
        json!({"event":{"signedOut":null},"hub":"a"}),
        json!({"event":"restarted","hub":""}),
        json!({"event":"unsupported","hub":"a","manager":"m"}),
        json!({"event":"unavailable","hub":"a"}),
        json!({"event":"leftRoster","hub":"a","manager":" "}),
        json!({"event":"arrived","hub":"a","manager":"m"}),
        json!({"event":"arrivedEmpty","hub":"a","manager":"m","view":valid["view"]}),
    ] {
        reject(json!({"given":{"kept":[]},"when":when}));
    }
    reject(json!({"given":{"kept":[]},"when":restart,"then":{}}));
    reject(json!({"given":{"kept":[valid,valid]},"when":restart}));
    reject(json!({"given":{"kept":[["a","m",valid["view"]]]},"when":restart}));
    for (field, value) in [
        ("epoch", json!("")),
        ("rev", json!(-1)),
        ("as_of", json!(-1)),
        ("build", json!(false)),
        ("counts", json!([])),
        ("counts", json!({"x":{}})),
        ("counts", json!({"x":[4]})),
        ("counts", json!({"x":{"n":-1}})),
        ("counts", json!({"x":{"n":1.5}})),
        ("totals", json!(null)),
    ] {
        let mut bad = valid.clone();
        bad["view"][field] = value;
        reject(json!({"given":{"kept":[bad]},"when":restart}));
        reject(json!({"given":{"kept":[]},"when":arrival(bad)}));
    }
    let mut huge = row(2, "other", 0, 0);
    huge["view"]["counts"]["agents_needs_you"]["n"] = json!(u64::MAX);
    reject(json!({"given":{"kept":[valid]},"when":arrival(huge)}));
    for fields in [
        r#""rev":1,"rev":2,"counts":{}"#,
        r#""rev":1,"counts":{"x":{"n":1},"x":{"n":2}}"#,
        r#""rev":1,"counts":{"x":{"n":1,"n":2}}"#,
        r#""rev":1,"counts":{},"totals":{"x":1,"x":2}"#,
    ] {
        let raw = format!(
            r#"{{"given":{{"kept":[]}},"when":{{"event":"arrived","hub":"a","manager":"m","view":{{"epoch":"e","build":"b","as_of":0,{fields}}}}}}}"#
        );
        assert!(counts_views::project_json(&raw).is_err());
    }
    for bad in [
        r#"[1]"#,
        r#"{"tokens":1.5}"#,
        r#"{"tokens":"1"}"#,
        r#"{"tokens":null}"#,
        r#"{"tokens":9223372036854775808}"#,
        r#"{"tokens":-9223372036854775809}"#,
        r#"{"tokens":1,"tokens":2}"#,
        r#"{"tokens":1,"expected":{}}"#,
        r#"{"tokens":0,"rounding":"future"}"#,
        r#"{"tokens":0,"rounding":{"decimal":null}}"#,
    ] {
        assert!(token_count::project_json(bad).is_err(), "{bad}");
    }
}

#[test]
fn signed_decimal_half_steps_rollovers_and_last_unit() {
    let label = |n: i64, text: &str| {
        check("token_count", "matrix", &json!({"tokens":n}), &json!({"text":text}));
    };
    label(0, "0");
    for sign in [1, -1] {
        let prefix = if sign == 1 { "" } else { "-" };
        let both = |n, text: &str| label(sign * n, &format!("{prefix}{text}"));
        for n in [1, 9, 10, 99, 100, 998, 999] {
            both(n, &n.to_string());
        }
        for (factor, unit, next) in [
            (1, "K", "1M"),
            (1_000, "M", "1B"),
            (1_000_000, "B", "1T"),
            (1_000_000_000, "T", "1000T"),
        ] {
            for (midpoint, below, above) in [
                (1_005, "1", "1.01"),
                (1_015, "1.01", "1.02"),
                (1_055, "1.05", "1.06"),
                (1_255, "1.25", "1.26"),
                (1_995, "1.99", "2"),
                (9_995, "9.99", "10"),
                (10_050, "10", "10.1"),
                (12_350, "12.3", "12.4"),
                (99_950, "99.9", "100"),
                (100_500, "100", "101"),
                (999_500, "999", ""),
            ] {
                let before = format!("{below}{unit}");
                let after = if above.is_empty() {
                    next.to_owned()
                } else {
                    format!("{above}{unit}")
                };
                both(midpoint * factor - 1, &before);
                both(midpoint * factor, &after);
                both(midpoint * factor + 1, &after);
            }
            for n in [1_000, 10_000, 100_000] {
                both(n * factor, &format!("{}{unit}", n / 1_000));
            }
        }
        for (n, text) in [
            (1_234_999_999_999_999, "1230T"),
            (1_235_000_000_000_000, "1240T"),
            (9_007_199_254_740_991, "9010T"),
            (9_007_199_254_740_992, "9010T"),
            (9_007_199_254_740_993, "9010T"),
            (9_214_999_999_999_999_999, "9210000T"),
            (9_215_000_000_000_000_000, "9220000T"),
            (i64::MAX, "9220000T"),
        ] {
            both(n, text);
        }
    }
    label(i64::MIN, "-9220000T");
}

#[test]
fn older_binary_readers_round_after_scaling_and_cap_at_whole_trillions() {
    for (n, text) in [
        (1005, "1K"),
        (-1255, "-1.25K"),
        (9995, "9.99K"),
        (999_500, "1M"),
        (9_007_199_254_740_991, "9007T"),
        (i64::MAX, "9223372T"),
        (i64::MIN, "-9223372T"),
    ] {
        let input = json!({"tokens":n, "rounding":"binary64"});
        let raw = token_count::project_json(&input.to_string()).unwrap();
        assert_eq!(serde_json::from_str::<Value>(&raw).unwrap(), json!({"text":text}));
    }
}
