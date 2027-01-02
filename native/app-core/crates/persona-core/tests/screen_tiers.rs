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
    for tag in [
        r#""future""#,
        r#"{"auto":null}"#,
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
