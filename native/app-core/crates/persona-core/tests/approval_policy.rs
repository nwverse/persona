use persona_core::approval_policy::project_json;
use serde_json::{Value, json};
use std::collections::HashSet;

#[test]
fn both_complete_matrices_with_all_optional_fields_and_explicit_nulls() {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/approval_screen_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 4);
    for (profile, raw) in [
        (
            "ios_current",
            include_str!("../../../../../spec/fixtures/approval/ios_current.json"),
        ),
        (
            "unified",
            include_str!("../../../../../spec/fixtures/approval/unified.json"),
        ),
    ] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        assert_eq!(doc["schema_version"], 1);
        let cases = doc["cases"].as_array().unwrap();
        let names: Vec<_> = cases.iter().map(|c| c["name"].as_str().unwrap()).collect();
        assert_eq!(manifest[profile], json!(names));
        assert_eq!(names.iter().collect::<HashSet<_>>().len(), 40);
        let mut cells = HashSet::new();
        for case in cases {
            let query = &case["input"];
            assert_eq!(query["profile"], profile);
            assert!(cells.insert(query));
            let actual: Value = serde_json::from_str(&project_json(&query.to_string()).unwrap()).unwrap();
            assert_eq!(actual, case["expected"], "{}", case["name"]);
            assert!(project_json(&case.to_string()).is_err());
        }
        assert_eq!(cells.len(), 40);
    }
}

#[test]
fn lock_changes_only_availability_and_never_grants_unknown_authentication() {
    for profile in ["ios_current", "unified"] {
        for entry in ["conversation", "notification", "lock_screen", "watch", "siri_shortcut"] {
            for kind in ["plan", "permission", "question", "screen"] {
                let actions = |locked: bool| {
                    let input = json!({"profile":profile,"entry":entry,"kind":kind,"locked":locked});
                    let policy: Value = serde_json::from_str(&project_json(&input.to_string()).unwrap()).unwrap();
                    policy["actions"].as_array().unwrap().clone()
                };
                let mut expected = actions(false);
                let mut ids = HashSet::new();
                assert!(!expected.is_empty());
                for a in &mut expected {
                    assert!(ids.insert(a["id"].clone()));
                    assert_eq!(a["requires_unlock"], false);
                    assert_eq!(a["available_now"], true);
                    if entry != "conversation" && a.get("mode").is_some() {
                        assert_eq!(kind, "plan");
                        assert_eq!(a["mode"], "acceptEdits");
                    }
                    let unlock = match a["authentication"].as_str().unwrap() {
                        "none" => Some(false),
                        "required" => Some(true),
                        "platform_default" | "unspecified" => None,
                        other => panic!("unknown authentication {other}"),
                    };
                    a["requires_unlock"] = json!(unlock);
                    a["available_now"] = json!(unlock.map(|v| !v));
                }
                assert_eq!(expected, actions(true));
            }
        }
    }
}

#[test]
fn escaped_routes_and_reordered_fields_keep_the_same_ordered_actions() {
    for profile in ["ios_current", "unified"] {
        for entry in ["conversation", "notification", "lock_screen", "watch", "siri_shortcut"] {
            for kind in ["plan", "permission", "question", "screen"] {
                for locked in [false, true] {
                    let cell = json!({"profile":profile,"entry":entry,"kind":kind,"locked":locked});
                    let expected = project_json(&cell.to_string()).unwrap();
                    let raw =
                        format!(r#"{{"locked":{locked},"kind":"{kind}","entry":"{entry}","profile":"{profile}"}}"#);
                    assert_eq!(project_json(&raw.replace('_', r"\u005f")).unwrap(), expected);
                    let injected = raw.replacen('{', r#"{"\u006bind":"permission","#, 1);
                    assert!(project_json(&injected).is_err());
                }
            }
        }
    }
}

#[test]
fn no_defaulting_or_injected_decisions() {
    let valid = json!({"profile":"ios_current","entry":"watch","kind":"permission","locked":true});
    for key in ["profile", "entry", "kind", "locked"] {
        let mut changed = valid.clone();
        changed.as_object_mut().unwrap().remove(key);
        assert!(project_json(&changed.to_string()).is_err());
        for bad in [
            Value::Null,
            json!(0),
            json!("unknown"),
            json!("false"),
            json!([]),
            json!({valid[key].as_str().unwrap_or("true"):null}),
        ] {
            changed[key] = bad;
            assert!(project_json(&changed.to_string()).is_err());
        }
    }
    for bad in [
        "",
        "not JSON",
        "{}",
        "null",
        r#"["ios_current","watch","permission",false]"#,
        r#"{"profile":"unified","entry":"watch","kind":"permission","locked":true,"locked":false}"#,
        r#"{"profile":"unified","entry":"watch","kind":"permission","locked":true,"actions":[]}"#,
    ] {
        assert!(project_json(bad).is_err());
    }
    assert!(project_json(&format!("{valid}{}", " ".repeat(persona_core::REPLAY_LIMIT))).is_err());
}
