//! The manifest pins only filenames. No scenario names, starts or expected answers enter the core.

use persona_core::screen_tiers::{ladder, policy, signals};
use serde_json::{Value, json};
use std::{fs, path::Path};

type Project = fn(&str) -> Result<String, &'static str>;

fn output(project: Project, input: &Value) -> Value {
    let raw = project(&input.to_string()).unwrap();
    serde_json::from_str(&raw).unwrap()
}

fn matches(actual: &Value, expected: &Value) -> bool {
    match (actual, expected) {
        (Value::Number(a), Value::Number(b)) => (a.as_f64().unwrap() - b.as_f64().unwrap()).abs() <= 1e-6,
        (Value::Array(a), Value::Array(b)) => a.len() == b.len() && a.iter().zip(b).all(|(x, y)| matches(x, y)),
        (Value::Object(a), Value::Object(b)) => {
            a.len() == b.len() && b.iter().all(|(key, y)| a.get(key).is_some_and(|x| matches(x, y)))
        }
        _ => actual == expected,
    }
}

fn scenarios(kind: &str, count: usize, project: Project) {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/screen_tiers_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    let root = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../../spec/fixtures/screen-tiers")
        .join(kind);
    let mut names: Vec<_> = fs::read_dir(&root)
        .unwrap()
        .map(|entry| entry.unwrap().path())
        .filter(|p| p.extension().is_some_and(|v| v == "json"))
        .map(|p| p.file_stem().unwrap().to_str().unwrap().to_owned())
        .collect();
    names.sort();
    assert_eq!(names.len(), count);
    assert_eq!(json!(names), manifest[kind]);
    let (mut replies, mut nulls) = (0, 0);
    for name in names {
        let source = fs::read(root.join(format!("{name}.json"))).unwrap();
        let mut row: Value = serde_json::from_slice(&source).unwrap();
        assert_eq!(row["name"], name);
        assert!(project(std::str::from_utf8(&source).unwrap()).is_err());
        let (input, want) = if kind == "ladder" {
            (row["input"].take(), row["expected"].take())
        } else {
            let mut answers = vec![];
            for step in row["steps"].as_array_mut().unwrap() {
                let obj = step.as_object_mut().unwrap();
                let responds = if kind == "policy" {
                    !obj.contains_key("helper")
                } else {
                    obj.contains_key("take")
                };
                let expected = obj.remove("expected");
                assert_eq!(expected.is_some(), responds, "{name}");
                assert_eq!(obj.len(), 1);
                if let Some(value) = expected {
                    replies += 1;
                    nulls += usize::from(value.is_null());
                    answers.push(value);
                }
            }
            if kind == "policy" {
                (
                    json!({"init": row["init"], "steps": row["steps"]}),
                    json!({"start": row["start"], "changes": answers}),
                )
            } else {
                assert!(!answers.is_empty());
                (json!({"steps": row["steps"]}), Value::Array(answers))
            }
        };
        let got = output(project, &input);
        assert!(matches(&got, &want), "{name}: {got} != {want}");
    }
    match kind {
        "signals" => assert_eq!((replies, nulls), (16, 0)),
        "policy" => assert_eq!((replies, nulls), (358, 333)),
        _ => (),
    }
}

#[test]
fn all_13_ladders() {
    scenarios("ladder", 13, ladder::project_json);
}

#[test]
fn all_14_measurement_timelines() {
    scenarios("signals", 14, signals::project_json);
}

#[test]
fn all_29_decision_timelines() {
    scenarios("policy", 29, policy::project_json);
}

#[test]
fn half_up_floor_and_last_distinct_tier_survive_caps() {
    let mut request = json!({"points":[825,250],"pixels":[1650,500],"maxSize":0,"capKbps":0,"maxFps":25,"bias":"auto"});
    let tiers = output(ladder::project_json, &request);
    assert_eq!(tiers[0]["minKbps"], 413); // 412.5
    assert_eq!(tiers[1]["width"], 1238); // 1237.5
    request["capKbps"] = json!(1);
    request["maxFps"] = json!(0);
    request["points"] = json!([0, 0]);
    request["maxSize"] = json!(99);
    let tiers = output(ladder::project_json, &request);
    assert_eq!(tiers.as_array().unwrap().len(), 1);
    assert_eq!(
        (tiers[0]["width"].as_i64(), tiers[0]["height"].as_i64()),
        (Some(98), Some(30))
    );
    assert_eq!(tiers[0]["fps"], 1);
    assert_eq!(tiers[0]["minKbps"], 200);
    assert_eq!(tiers[0]["maxKbps"], 200);
}

fn frame(at: u64, first: Option<u64>, key: bool) -> Value {
    json!({"frame":{"capture":1_000_000,"arrival":at,"firstByte":first,"bytes":32000,"refinement":false,"keyframe":key,"fps":60}})
}

#[test]
fn latest_keyframe_replaces_instead_of_extending_the_wake() {
    // Web uses the latest keyframe's deadline; Apple takes the maximum (1,333,333 here).
    let request = json!({"steps":[
        frame(1_000_000, Some(700_000), true), frame(1_050_000, None, true),
        frame(1_083_333, None, false), {"take":{"now":1_083_333}},
        frame(1_083_334, None, false), {"take":{"now":1_083_334}}
    ]});
    let takes = output(signals::project_json, &request);
    assert_eq!(takes[0].get("queueP95Ms"), Some(&Value::Null));
    assert_eq!(takes[1]["queueP95Ms"], 83.334);
    assert_eq!(takes[1]["frames"], 4);
}

#[test]
fn mixed_receiver_windows_match_retain_after_every_event() {
    // Independent model: eagerly filter all timestamps, sort each percentile and never
    // reintroduce expired samples when the input clock goes backwards.
    for seed in 0..16u64 {
        let mut steps = Vec::new();
        let mut expected = Vec::new();
        let mut frames = Vec::new();
        let mut decoded = Vec::new();
        let mut shown = Vec::new();
        let mut bursts = 0;
        for i in 0..160u64 {
            let at = match (i + seed) % 23 {
                0 => 0,
                1 => 2_000_000,
                2 => 2_000_001,
                3 => 500_000,
                4 => u64::MAX,
                _ => i * 50000,
            };
            match (i + 3 * seed) % 9 {
                0 | 3 | 5 => {
                    steps.push(frame(at, Some(0), false));
                    frames.push(at);
                    bursts += usize::from(at >= 5000);
                }
                1 | 6 => {
                    steps.push(json!({"decoded":{"ms":i,"at":at}}));
                    decoded.push((at, i));
                }
                2 => {
                    steps.push(json!({"shown":{"at":at,"replaced":i%2==0}}));
                    shown.push((at, i % 2 == 0));
                }
                7 if i % 4 == 0 => {
                    steps.push(json!({"pathChanged":{}}));
                    frames.clear();
                    continue;
                }
                _ => steps.push(json!({"take":{"now":at}})),
            }
            frames.retain(|&t| at.saturating_sub(t) <= 2_000_000);
            decoded.retain(|&(t, _)| at.saturating_sub(t) <= 2_000_000);
            shown.retain(|&(t, _)| at.saturating_sub(t) <= 2_000_000);
            if steps.last().unwrap().get("take").is_some() {
                let n = frames.iter().filter(|&&t| at.saturating_sub(t) <= 500_000).count();
                let mut values: Vec<_> = decoded.iter().map(|&(_, ms)| ms).collect();
                values.sort_unstable();
                let p95 = (!values.is_empty()).then(|| values[((values.len() - 1) * 95 + 50) / 100] as f64);
                let share =
                    (!shown.is_empty()).then(|| shown.iter().filter(|(_, b)| *b).count() as f64 / shown.len() as f64);
                expected.push((n, p95, share, bursts));
                bursts = 0;
            }
        }
        let actual = output(signals::project_json, &json!({"steps":steps}));
        let snapshots = actual.as_array().unwrap();
        assert_eq!(snapshots.len(), expected.len());
        for (snapshot, (n, p95, share, count)) in snapshots.iter().zip(expected) {
            assert_eq!(snapshot["frames"], n);
            assert_eq!(snapshot["decodeP95Ms"], json!(p95));
            assert_eq!(snapshot["replacedShare"], json!(share));
            assert_eq!(snapshot["burstKbps"].as_array().unwrap().len(), count);
        }
        steps.push(json!({"take":{"now":0,"future":true}}));
        assert!(signals::project_json(&json!({"steps":steps}).to_string()).is_err());
    }
}

#[test]
fn unread_bursts_cross_path_changes_and_are_taken_once_without_the_apple_256_sample_cap() {
    let mut steps = vec![
        json!({"decoded":{"ms":4,"at":0}}),
        json!({"shown":{"replaced":true,"at":0}}),
    ];
    for i in 0..257 {
        let mut sample = frame(5_000, Some(0), false);
        sample["frame"]["refinement"] = json!(true);
        sample["frame"]["bytes"] = json!(32_000 + i);
        steps.push(sample);
    }
    steps.extend([
        json!({"pathChanged":{}}),
        json!({"take":{"now":2_000_000}}),
        json!({"take":{"now":2_000_001}}),
    ]);
    let takes = output(signals::project_json, &json!({"steps":steps}));
    let bursts = takes[0]["burstKbps"].as_array().unwrap();
    assert_eq!(bursts.len(), 257);
    assert_eq!(bursts[0], 51_200.);
    assert_eq!(bursts[256], 51_609.6);
    assert_eq!(takes[0]["decodeP95Ms"], 4.);
    assert_eq!(takes[0]["replacedShare"], 1.);
    assert_eq!(takes[0]["frames"], 0);
    assert_eq!(takes[1]["burstKbps"], json!([]));
    assert!(takes[1]["decodeP95Ms"].is_null() && takes[1]["replacedShare"].is_null());
}

const INIT: &str = r#"{"display":{"points":[1200,800],"pixels":[2400,1600],"maxSize":0},"bias":"auto","capKbps":0,"maxFps":60,"link":{"kind":"ipv6","via":"wired","minRttMs":30,"srttMs":1},"now":0}"#;

#[test]
fn route_cutoff_uses_the_original_decimal_and_remembered_clamps_before_indexing() {
    let start = |init: &str| {
        let raw = policy::project_json(&format!(r#"{{"init":{init},"steps":[]}}"#)).unwrap();
        serde_json::from_str::<Value>(&raw).unwrap()["start"]["index"]
            .as_u64()
            .unwrap()
    };
    assert_eq!(start(INIT), 1);
    assert_eq!(start(&INIT.replace(":30,", ":29.999999999999996,")), 0);
    assert_eq!(start(&INIT.replace("\"now\"", "\"remembered\":-1,\"now\"")), 0);
    assert_eq!(start(&INIT.replace("\"now\"", "\"remembered\":99,\"now\"")), 4);
}

fn tick(now: f64, p50: f64, bursts: &[f64]) -> Value {
    json!({"tick":{"now":now,"signals":{
        "frames":1,"queueP50Ms":p50,"queueP95Ms":p50,"queueLastMs":null,"queueRising":false,"queueFalling":false,
        "deliveredKbps":null,"burstKbps":bursts,"lateShare":null,"decodeP95Ms":null,"replacedShare":null
    }}})
}

#[test]
fn repeated_ladder_rebuilds_preserve_fallbacks_and_validate_all_bursts() {
    let init: Value = serde_json::from_str(INIT).unwrap();
    let mut steps = Vec::new();
    for i in 0..48 {
        steps.push(json!({"setBudget":{"now":i,"capKbps":if i%2==0 {199} else {50000},
            "maxFps":60,"maxScale":if i%2==0 {0.01} else {4.0}}}));
        steps.push(json!({"helper":{"kbps":200}}));
        steps.push(tick(i as f64, 0., &[1., 2., 3., 4.]));
    }
    let text = json!({"init":init,"steps":steps}).to_string();
    let decisions = policy::project_json(&text).unwrap();
    let result: Value = serde_json::from_str(&decisions).unwrap();
    let changes = result["changes"].as_array().unwrap();
    assert_eq!(changes.len(), 96);
    for group in changes.as_chunks::<4>().0 {
        assert_eq!(group[0]["index"], 0);
        assert_eq!(group[0]["minKbps"], 200);
        assert_eq!(group[0]["maxKbps"], 200);
        assert!(group[1].is_null() && group[3].is_null());
        assert_eq!(group[2]["reason"], "network_changed");
    }
    assert_eq!(
        decisions,
        policy::project_json(&text.replace("4.0]", "4.00e0]")).unwrap()
    );
    for bad in ["1e999", "null", "[]", "true", r#""4""#] {
        let invalid = text.replacen("4.0]", &format!("{bad}]"), 1);
        assert_ne!(invalid, text);
        assert!(policy::project_json(&invalid).is_err());
    }
    let ladder =
        r#"{"points":[11,9],"pixels":[22,18],"maxSize":0,"bias":"auto","maxFps":30,"capKbps":0,"codec":"hevc"}"#;
    for name in ["HeVc", "h264", "H264", r"h\u0065vc"] {
        assert_eq!(
            ladder::project_json(ladder).unwrap(),
            ladder::project_json(&ladder.replace("hevc", name)).unwrap()
        );
    }
}

#[test]
fn helper_skips_expire_at_the_boundary_and_the_last_target_survives() {
    let init: Value = serde_json::from_str(INIT).unwrap();
    let steps = json!([
        {"helper":{"kbps":8000,"skipped":1,"targetKbps":8000}},
        tick(3., 151., &[]), tick(4.25, 151., &[]),
        {"setBias":{"bias":"sharper","now":5}},
        {"helper":{"kbps":100,"targetKbps":200}},
        tick(5.25, 150., &[]), tick(5.5, 151., &[])
    ]);
    let decisions = output(policy::project_json, &json!({"init":init,"steps":steps}));
    let changes = decisions["changes"].as_array().unwrap();
    assert_eq!(changes.len(), 5);
    assert!(changes[0].is_null() && changes[1].is_null());
    assert_eq!(changes[2]["reason"], "choice");
    assert_eq!(changes[2]["targetKbps"], 8000);
    assert!(changes[3].is_null());
    assert_eq!(changes[4]["reason"], "link_slowed");
}

#[test]
fn an_undone_upgrade_backs_off_per_tier_until_a_long_stay_resets_it() {
    let init: Value = serde_json::from_str(INIT).unwrap();
    let proof = [12000.; 3];
    let steps = json!([
        tick(0., 0., &proof),
        tick(3., 0., &[]),
        tick(4., 401., &[]),
        tick(4.25, 401., &[]),
        tick(5., 0., &proof),
        tick(20.75, 0., &[]),
        tick(21., 0., &[]),
        tick(141., 0., &[]),
        tick(142., 401., &[]),
        tick(142.25, 401., &[]),
        tick(143., 0., &proof),
        tick(151., 0., &[])
    ]);
    let decisions = output(policy::project_json, &json!({"init":init,"steps":steps}));
    let moves: Vec<_> = decisions["changes"]
        .as_array()
        .unwrap()
        .iter()
        .enumerate()
        .filter_map(|(i, v)| v.get("index").map(|index| (i, index.as_u64().unwrap())))
        .collect();
    assert_eq!(moves, [(1, 0), (3, 1), (6, 0), (9, 1), (11, 0)]);
}

// Bounded input products run in ordinary cargo test, independently of the Web differential.
#[test]
fn bounded_displays_keep_distinct_even_tiers_in_band() {
    for (points, pixels) in [
        ([0, 0], [1, 1]),
        ([825, 250], [1650, 500]),
        ([1920, 1080], [1920, 1080]),
        ([983, 1513], [1966, 3026]),
        ([i32::MAX; 2], [i32::MAX; 2]),
    ] {
        for bias in ["auto", "sharper", "smoother"] {
            for size in [0, 1, 99, 2869] {
                for fps in [0, 15, 24, 30, 61] {
                    for cap in [-1, 0, 199, 201, 1500, 50001] {
                        let input = json!({"points":points,"pixels":pixels,"maxSize":size,"bias":bias,"maxFps":fps,"capKbps":cap});
                        let tiers = output(ladder::project_json, &input);
                        let tiers = tiers.as_array().unwrap();
                        assert!((1..=5).contains(&tiers.len()), "{input}");
                        assert_eq!(tiers.last().unwrap()["minKbps"], 200);
                        let mut seen = std::collections::BTreeSet::new();
                        let limit = if cap <= 0 { 50_000 } else { cap.clamp(200, 50_000) };
                        for tier in tiers {
                            let field = |key: &str| tier[key].as_i64().unwrap();
                            let (w, h, f) = (field("width"), field("height"), field("fps"));
                            assert!(
                                seen.insert((w, h, f)) && (1..=fps.clamp(1, 60)).contains(&f),
                                "{input}: {tier}"
                            );
                            assert!(w >= 2 && h >= 2 && w % 2 == 0 && h % 2 == 0);
                            assert!(size == 0 || w.max(h) <= size.max(2));
                            let (min, max) = (field("minKbps"), field("maxKbps"));
                            assert!(200 <= min && min <= max && max <= limit, "{input}: {tier}");
                        }
                    }
                }
            }
        }
    }
}

#[test]
fn bounded_receiver_sequences_prune_inclusively_and_drain_only_bursts() {
    // Vary refinement and route changes independently. Only arrivals on the last route
    // count towards frames, while all eligible bursts must survive until the first take.
    for mask in 0..16 {
        for reset in 0..=4 {
            for age in [0, 1, 250_000, 500_000, 500_001, 2_000_001] {
                let now = 1_750_000 + age;
                let mut steps = vec![];
                let mut count = 0;
                for i in 0..4 {
                    if i == reset {
                        steps.push(json!({"pathChanged":{}}));
                        count = 0;
                    }
                    let at = 1_000_000 + i * 250_000;
                    let mut sample = frame(at, Some(at - 5000), false);
                    let refinement = mask & (1 << i) != 0;
                    sample["frame"]["refinement"] = json!(refinement);
                    steps.push(sample);
                    count += usize::from(!refinement && now - at <= 500_000);
                }
                steps.extend([json!({"take":{"now":now}}), json!({"take":{"now":now}})]);
                let mut result = output(signals::project_json, &json!({"steps":steps}));
                assert_eq!(result[0]["frames"], count, "mask={mask}, reset={reset}, age={age}");
                assert_eq!(result[0]["queueLastMs"].is_null(), count == 0);
                assert_eq!(result[0]["burstKbps"], json!(vec![51_200.; 4]));
                result[0]["burstKbps"] = json!([]);
                assert_eq!(result[0], result[1]);
            }
        }
    }
}

#[test]
fn bounded_undo_sequences_clamp_the_target_and_cap_backoff_at_sixty_seconds() {
    let init: Value = serde_json::from_str(INIT).unwrap();
    for rate in [6912., 12001., 100_000.] {
        for hold in [0.25, 1., 14.75] {
            let mut steps = vec![];
            let mut now = 0.;
            for wait in [3., 16., 32., 60., 60.] {
                steps.extend([
                    tick(now, 0., &[rate; 3]),
                    tick(now + wait - 0.25, 0., &[]),
                    tick(now + wait, 0., &[]),
                ]);
                now += wait + hold;
                steps.extend([tick(now - 0.25, 401., &[]), tick(now, 401., &[])]);
                now += 0.25;
            }
            let result = output(policy::project_json, &json!({"init":init,"steps":steps}));
            let changes = result["changes"].as_array().unwrap();
            let (cycles, remainder) = changes.as_chunks::<5>();
            assert_eq!(cycles.len(), 5);
            assert!(remainder.is_empty());
            for [first, before, up, queued, down] in cycles {
                assert!(first.is_null() && before.is_null() && queued.is_null());
                assert_eq!(up["index"], 0);
                assert_eq!(up["targetKbps"], ((rate / 1.5) as u32).clamp(4608, 18432));
                assert_eq!(down["index"], 1);
                assert_eq!(down["targetKbps"], 2592);
            }
        }
    }
}

#[test]
fn omitted_scale_clears_the_limit_just_like_explicit_null() {
    let mut init: Value = serde_json::from_str(INIT).unwrap();
    init["maxScale"] = json!(1);
    let mut request = json!({"init":init,"steps":[{"setBudget":{"capKbps":0,"maxFps":60,"now":1}}]});
    let result = output(policy::project_json, &request);
    assert_eq!(result["changes"][0]["reason"], "network_changed");
    request["steps"][0]["setBudget"]["maxScale"] = Value::Null;
    assert_eq!(result, output(policy::project_json, &request));
}

#[test]
fn malformed_or_ambiguous_requests_never_select_a_default() {
    for project in [
        ladder::project_json as Project,
        signals::project_json,
        policy::project_json,
    ] {
        for bad in [
            "",
            "[",
            "null",
            "{}",
            "[]",
            "true",
            "{}{}",
            r#"{"steps":[],"steps":[]}"#,
        ] {
            assert!(project(bad).is_err(), "{bad}");
        }
    }
    let q = r#"{"points":[9,9],"pixels":[18,18],"maxSize":0,"capKbps":0,"maxFps":60,"bias":"auto"}"#;
    for spelling in ["HEVC", "h264", "H264", "HeVc"] {
        let mut input: Value = serde_json::from_str(q).unwrap();
        input["codec"] = json!(spelling);
        assert_eq!(ladder::project_json(q), ladder::project_json(&input.to_string()));
    }
    for tag in [
        r#""future""#,
        r#"{"auto":null}"#,
        r#""auto","codec":null"#,
        r#""auto","codec":"vp9""#,
        r#""auto","expected":[]"#,
    ] {
        assert!(ladder::project_json(&q.replace(r#""auto""#, tag)).is_err());
    }
    for step in [
        r#"{"pathChanged":[]}"#,
        r#"{"pathChanged":{"extra":true}}"#,
        r#"{"take":[0]}"#,
        r#"{"frame":{"arrival":0,"capture":0,"bytes":0,"fps":60,"keyframe":false,"refinement":false}}"#,
        r#"{"take":{"now":0},"expected":null}"#,
        r#"{"decoded":{"ms":1e400,"at":0}}"#,
        r#"{"future":{}}"#,
        r#"{"take":{"now":0},"pathChanged":{}}"#,
        r#"{"take":{"now":0,"now":1}}"#,
    ] {
        assert!(
            signals::project_json(&format!(r#"{{"steps":[{step}]}}"#)).is_err(),
            "{step}"
        );
    }
    for init in [
        INIT.replace("wired", "future"),
        INIT.replace("ipv6", "future"),
        INIT.replace("auto", "unknown"),
        INIT.replace(":30,", ":\"30\","),
        INIT.replace(":0}", ":1e500}"),
    ] {
        assert!(policy::project_json(&format!(r#"{{"init":{init},"steps":[]}}"#)).is_err());
    }
    let req = r#"{"steps":[]}"#;
    let at_limit = req.to_owned() + &" ".repeat(persona_core::REPLAY_LIMIT - req.len());
    assert_eq!(signals::project_json(&at_limit).unwrap(), "[]");
    assert!(signals::project_json(&(at_limit + " ")).is_err());
}
