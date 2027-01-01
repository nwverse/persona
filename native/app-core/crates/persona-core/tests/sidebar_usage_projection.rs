//! The manifest pins identities and supplementary answers the four original fixtures do not carry.
//! All references (including the opt-in external readers) receive inputs only.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::{
    agent_names::{self, AgentKind, Reader},
    navigation, usage_windows,
};
use serde_json::{Value, json};

const SIDEBAR: &str = include_str!("../../../../../spec/fixtures/navigation/sidebar-default-hidden.json");
const ALIASES: &str = include_str!("../../../../../spec/fixtures/navigation/sidebar-page-aliases.json");
const USAGE: &str = include_str!("../../../../../spec/fixtures/usage-windows/visibility.json");
const AGENTS: &str = include_str!("../../../../../spec/fixtures/agent-names/names.json");
const MANIFEST: &str = include_str!("../../../tests/sidebar_usage_manifest.json");
const NOW: &str = "2026-12-01T12:00:00Z";

type Project = fn(&str) -> Result<String, &'static str>;

fn read(doc: &str) -> Value {
    serde_json::from_str(doc).unwrap()
}

fn project(f: Project, input: &Value) -> Value {
    read(&f(&input.to_string()).unwrap_or_else(|e| panic!("{e}: {input}")))
}

fn keys(array: &Value) -> Vec<&str> {
    array.as_array().unwrap().iter().map(|k| k.as_str().unwrap()).collect()
}

fn alias_inputs() -> Vec<Value> {
    let fixture = read(ALIASES);
    let web = &fixture["web"];
    let mut old = web.clone();
    old.as_object_mut()
        .unwrap()
        .extend(fixture["harmonyAliases"].as_object().unwrap().clone());
    let mut mixed = web.clone();
    mixed["order"]
        .as_array_mut()
        .unwrap()
        .extend([json!("schedules"), json!("knowledge")]);
    mixed["assign"]["knowledge"] = json!("");
    vec![
        web.clone(),
        old,
        mixed,
        json!({"order":null,"shown":null,"hidden":null,"groups":null,"assign":null,"removed":null}),
        json!({"groups":[{"id":"notes","title":"","appearance":{"accent":"blue"}},{"id":"","title":" My pages "}],
            "assign":{"kb":""},"more":false,"layoutHint":{"compact":true}}),
    ]
}

fn usage_input() -> Value {
    let fixture = read(USAGE);
    json!({"now":fixture["now"],"accounts":fixture["accounts"]})
}

#[test]
fn every_fixture_and_complete_ordered_result() {
    let manifest = read(MANIFEST);
    let sidebar = read(SIDEBAR);
    assert_eq!(sidebar["version"], 1);
    assert_eq!(sidebar["capability"], "navigation_sidebar_visibility_v2");
    let cases = sidebar["cases"].as_array().unwrap();
    assert_eq!(cases.len(), 5);
    let names: Vec<_> = cases.iter().map(|c| c["name"].as_str().unwrap()).collect();
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), 5);
    assert_eq!(keys(&manifest["navigation"]), names);
    assert_eq!(manifest["sections"].as_array().unwrap().len(), 5);
    for (i, case) in cases.iter().enumerate() {
        let mut expected = case["expected"].clone();
        expected["sections"] = manifest["sections"][i].clone();
        assert_eq!(
            project(navigation::project_json, &case["input"]),
            expected,
            "{}",
            names[i]
        );
    }
    assert_eq!(manifest["aliases"], json!(["web", "harmonyAliases"]));
    let arrangements = alias_inputs();
    for pages in &arrangements[..3] {
        assert_eq!(
            project(navigation::project_json, &json!({"pages":pages})),
            read(ALIASES)["web"]
        );
    }
    assert_eq!(
        project(navigation::project_json, &json!({"pages":arrangements[3]})),
        json!({"order":[],"shown":[],"hidden":[]})
    );
    assert_eq!(
        project(navigation::project_json, &json!({"pages":arrangements[4]})),
        json!({
            "order":[], "shown":[], "hidden":[], "assign":{"kb":""}, "more":false,"layoutHint":{"compact":true},
            "groups":[{"id":"notes","appearance":{"accent":"blue"}},{"id":"","title":" My pages "}]
        })
    );
    let usage = usage_input();
    let rows = &manifest["usage_windows"];
    assert_eq!(usage["accounts"].as_array().unwrap().len(), 4);
    assert_eq!(
        project(usage_windows::project_json, &usage),
        json!({"visible": read(USAGE)["visible"], "rows":rows})
    );
    for (i, account) in usage["accounts"].as_array().unwrap().iter().enumerate() {
        let request = json!({"now":usage["now"],"account":account});
        assert_eq!(project(usage_windows::project_json, &request), rows[i]["stale"]);
    }
    let agents = read(AGENTS);
    assert_eq!(agents["version"], 1);
    let kinds = keys(&manifest["agent_names"]);
    assert_eq!(kinds.len(), 10);
    assert_eq!(kinds.iter().collect::<BTreeSet<_>>().len(), 10);
    assert_eq!(agents["names"].as_object().unwrap().len(), 10);
    let expected: Vec<_> = kinds.iter().map(|k| agents["names"][k].as_str().unwrap()).collect();
    for reader in ["session", "apple_usage", "android_usage"] {
        assert_eq!(
            project(agent_names::project_json, &json!({"reader":reader,"kinds":kinds})),
            json!(expected)
        );
        for kind in &kinds {
            assert_eq!(
                project(agent_names::project_json, &json!({"reader":reader,"kind":kind})),
                agents["names"][kind]
            );
        }
    }
}

fn selection(keys: &[&str], mask: usize) -> Vec<String> {
    keys.iter()
        .enumerate()
        .filter(|(i, _)| mask & (1 << i) != 0)
        .map(|(_, k)| k.to_string())
        .collect()
}

// Cartesian product of both visibility masks, contradictory placements, group removal and
// two partial orderings. Every omitted or disabled key must disappear from both lists.
fn sidebar_matrix() -> Vec<Value> {
    let catalog = json!([{"k":"home"}, {"k":"p:notes/a","group":{"id":"notes","title":"Notes"}}, {"k":"settings"}]);
    let keys = ["home", "p:notes/a", "settings"];
    let mut inputs = vec![];
    for enabled in 0..8 {
        for omitted in 0..8 {
            for placement in 0..8 {
                for removed in [false, true] {
                    for order in [
                        json!(["settings", "home"]),
                        json!(["home", "settings", "home", "absent"]),
                    ] {
                        inputs.push(json!({"catalog":catalog,"record":{
                            "sidebar_enabled":selection(&keys, enabled),"sidebar_omitted":selection(&keys, omitted),
                            "pages":{"order":order,"shown":selection(&keys, placement),"hidden":selection(&keys, placement >> 1),
                                "groups":[{"id":"u:1","title":" Work "},{"id":"notes","title":"Renamed"},{"id":""}],
                                "assign":{"home":"notes","settings":"u:1"},"removed":if removed {vec!["notes"]} else {vec![]}}
                        }}));
                    }
                }
            }
        }
    }
    inputs
}

fn cap_matrix() -> Vec<Value> {
    let keys = ["p:x/a", "p:x/b", "p:x/c", "p:x/d", "p:x/e"];
    let catalog: Vec<_> = keys
        .iter()
        .map(|k| json!({"k":k,"group":{"id":"x","title":"Group"}}))
        .collect();
    let mut inputs = Vec::new();
    for shown in 0..32 {
        for omitted in 0..32 {
            inputs.push(
                json!({"catalog":catalog,"record":{"sidebar_enabled":keys,"sidebar_omitted":selection(&keys, omitted),
                "pages":{"shown":selection(&keys, shown)}}}),
            );
        }
    }
    inputs
}

#[test]
fn placement_is_not_consent_and_sections_do_not_reorder_visible_keys() {
    let inputs = sidebar_matrix();
    assert_eq!(inputs.len(), 2048);
    for input in inputs {
        let got = project(navigation::project_json, &input);
        let prefs = &input["record"];
        let enabled = keys(&prefs["sidebar_enabled"]);
        let omitted = keys(&prefs["sidebar_omitted"]);
        let pages = &prefs["pages"];
        let order = if pages["order"][0] == "home" {
            ["home", "p:notes/a", "settings"]
        } else {
            ["p:notes/a", "settings", "home"]
        };
        let visible: Vec<_> = order
            .into_iter()
            .filter(|k| enabled.contains(k) && !omitted.contains(k))
            .collect();
        assert_eq!(keys(&got["visible_keys"]), visible, "{input}");
        let sections = got["sections"].as_array().unwrap();
        let removed = pages["removed"] == json!(["notes"]);
        assert_eq!(sections[0]["title"], "Work");
        assert_eq!(sections.len(), if removed { 2 } else { 3 });
        if !removed {
            assert_eq!(sections[1]["title"], "Renamed");
        }
        let shown: Vec<_> = sections.iter().flat_map(|s| keys(&s["pages"])).collect();
        assert_eq!(keys(&got["shown"]), shown);
        let hidden = keys(&pages["hidden"]);
        let explicit = keys(&pages["shown"]);
        let folded: Vec<_> = visible
            .iter()
            .copied()
            .filter(|k| hidden.contains(k) || (removed && *k != "settings" && !explicit.contains(k)))
            .collect();
        assert_eq!(keys(&got["more"]), folded, "{input}");
        assert_eq!(shown.len() + folded.len(), visible.len());
        assert_eq!(
            shown.iter().chain(&folded).collect::<BTreeSet<_>>(),
            visible.iter().collect()
        );
    }
}

#[test]
fn explicit_extensions_reserve_room_before_automatic_placement_and_omission() {
    let inputs = cap_matrix();
    assert_eq!(inputs.len(), 1024);
    for input in inputs {
        let record = &input["record"];
        let explicit = keys(&record["pages"]["shown"]);
        let omitted = keys(&record["sidebar_omitted"]);
        let all = keys(&record["sidebar_enabled"]);
        let auto: Vec<_> = all
            .iter()
            .copied()
            .filter(|k| !explicit.contains(k))
            .take(3usize.saturating_sub(explicit.len()))
            .collect();
        let visible: Vec<_> = all.into_iter().filter(|k| !omitted.contains(k)).collect();
        let (shown, more): (Vec<_>, Vec<_>) = visible
            .iter()
            .copied()
            .partition(|k| explicit.contains(k) || auto.contains(k));
        let actual = project(navigation::project_json, &input);
        assert_eq!(
            actual,
            json!({"shown":shown,"more":more,"visible_keys":visible,
            "sections":[{"id":"","pages":[]},{"id":"x","title":"Group","pages":shown}]}),
            "{input}"
        );
    }
}

#[test]
fn the_default_section_is_not_an_extension_declaration() {
    let input = json!({"catalog":[
        {"k":"p:x/a","group":{"id":"","title":"Invalid"}},
        {"k":"p:x/b","group":{"id":"notes","title":"Notes"}},
        {"k":"p:x/c","group":{"id":"notes","title":"Other"}},
        {"k":"p:x/d","group":{"id":"notes","title":"Other"}}],
        "record":{"sidebar_enabled":["p:x/a","p:x/b","p:x/c","p:x/d"],"pages":{
            "groups":[{"id":"","title":" My pages "}],"assign":null,"removed":null}}});
    let result = project(navigation::project_json, &input);
    assert_eq!(result["more"], json!(["p:x/a"]));
    assert_eq!(result["shown"], json!(["p:x/b", "p:x/c", "p:x/d"]));
    assert_eq!(result["sections"][0], json!({"id":"","title":"My pages","pages":[]}));
    assert_eq!(result["sections"][1]["title"], "Notes");
}

#[test]
fn page_keys_are_canonical_everywhere_and_opaque_values_survive() {
    let pairs = [
        ("schedules", "routines"),
        ("knowledge", "kb"),
        ("token_usage", "machines"),
        ("resources", "machines"),
        ("devices", "machines"),
        ("review_center", "review-center"),
        ("todo", "todos"),
        ("overview", "home"),
        ("extension:Team/Board", "p:Team/Board"),
        ("future-page", "future-page"),
        ("p:Future/Item", "p:Future/Item"),
    ];
    for (alias, shared) in pairs {
        for spelling in [alias.to_owned(), format!(" {alias}\n")] {
            let pages = json!({"order":[spelling,shared,""],"shown":[shared,spelling],"hidden":null,
                "more":false, "assign":{&spelling:"gone",shared:""},"future":{"keep":true}});
            let normalized = project(navigation::project_json, &json!({"pages":pages}));
            assert_eq!(
                normalized,
                json!({"order":[shared],"shown":[shared],"hidden":[],"assign":{shared:""},"more":false,"future":{"keep":true}})
            );
            assert_eq!(
                project(navigation::project_json, &json!({"pages":normalized})),
                normalized
            );
            let mut input =
                json!({"catalog":[{"k":spelling},{"k":shared}],"record":{"pages":pages,"sidebar_enabled":[shared]}});
            assert_eq!(project(navigation::project_json, &input)["shown"], json!([shared]));
            input["record"]["sidebar_omitted"] = json!([alias]);
            assert_eq!(project(navigation::project_json, &input)["visible_keys"], json!([]));
        }
    }
    // A group and an open field may contain literal marker keys and numbers that are not doubles.
    let raw = r#"{"pages":{"groups":[{"id":"u:1","title":"Mine","opaque":{"$serde_json::private::RawValue":"not JSON"}}],"future":18446744073709551617}}"#;
    let output = navigation::project_json(raw).unwrap();
    assert!(output.contains(r#""opaque":{"$serde_json::private::RawValue":"not JSON"}"#));
    assert!(output.contains(r#""future":18446744073709551617"#));
    assert_eq!(navigation::canonical_page_key("extension:bad"), None);
    assert_eq!(navigation::canonical_page_key(" \n"), None);
    for raw in [
        r#"{"pages":{"assign":{"kb":"","knowledge":"a"}}}"#,
        r#"{"pages":{"assign":{"knowledge":"a","kb":""}}}"#,
    ] {
        assert_eq!(
            read(&navigation::project_json(raw).unwrap())["assign"],
            json!({"kb":""})
        );
    }
}

const DEADLINES: [&str; 3] = [
    "2026-12-01T11:59:59.999Z",
    "2026-12-01T13:00:00+01:00",
    "2026-12-01T12:00:00.001Z",
];

fn usage_matrix() -> Value {
    let mut accounts = vec![];
    for stale in [None, Some(false), Some(true)] {
        for hide in [None, Some(false), Some(true)] {
            for at in [None, Some(DEADLINES[0]), Some(DEADLINES[1]), Some(DEADLINES[2])] {
                for sampled in [
                    None,
                    Some("2026-11-28T11:59:59.999Z"),
                    Some("2026-11-28T12:00:00Z"),
                    Some(NOW),
                ] {
                    for windows in [
                        json!([]),
                        json!([{}]),
                        json!([{"resets_at":DEADLINES[1]}]),
                        json!([{"resets_at":DEADLINES[0]}, {"resets_at":DEADLINES[2]}, {}, {"resets_at":DEADLINES[1]}]),
                    ] {
                        let mut a = json!({"id":format!("row-{}",accounts.len()),"windows":windows});
                        for (name, value) in [
                            ("stale", json!(stale)),
                            ("hide_stale_windows", json!(hide)),
                            ("stale_at", json!(at)),
                            ("sampled_at", json!(sampled)),
                        ] {
                            if !value.is_null() {
                                a[name] = value;
                            }
                        }
                        accounts.push(a);
                    }
                }
            }
        }
    }
    json!({"now":NOW,"accounts":accounts})
}

#[test]
fn expiry_is_inclusive_policy_is_explicit_and_window_indices_are_stable() {
    let input = usage_matrix();
    let rows = input["accounts"].as_array().unwrap();
    assert_eq!(rows.len(), 576);
    let result = project(usage_windows::project_json, &input);
    assert_eq!(result["rows"].as_array().unwrap().len(), rows.len());
    let mut visible = Vec::new();
    for (i, account) in rows.iter().enumerate() {
        let stale =
            account["stale"] == true || DEADLINES[..2].contains(&account["stale_at"].as_str().unwrap_or_default());
        let expired = account["sampled_at"] == "2026-11-28T11:59:59.999Z";
        let windows = if expired || stale && account["hide_stale_windows"] == true {
            json!([])
        } else {
            match i % 4 {
                1 => json!([0]),
                3 => json!([1, 2]),
                _ => json!([]),
            }
        };
        if windows != json!([]) {
            visible.push(&account["id"]);
        }
        assert_eq!(
            result["rows"][i],
            json!({"id":account["id"],"stale":stale,"windows":windows}),
            "{account}"
        );
        assert_eq!(
            project(usage_windows::project_json, &json!({"now":NOW,"account":account})),
            stale
        );
    }
    assert_eq!(result["visible"], json!(visible));
}

#[test]
fn missing_malformed_and_submillisecond_times() {
    let next = "2026-12-01T12:00:00.000000001Z";
    let input = json!({"now":NOW,"accounts":[
        {"id":"no-windows"}, {"id":"nil","windows":null},
        {"id":"bad","sampled_at":"bad","stale_at":"bad","hide_stale_windows":true,
            "windows":[{"resets_at":"bad"},{"resets_at":null},{"resets_at":""}]},
        {"id":"precise","stale_at":next,"windows":[{"resets_at":next}]}
    ]});
    assert_eq!(
        project(usage_windows::project_json, &input),
        json!({"visible":["bad","precise"],"rows":[
            {"id":"no-windows","windows":[],"stale":false},{"id":"nil","windows":[],"stale":false},
            {"id":"bad","windows":[1,2],"stale":false},{"id":"precise","windows":[0],"stale":false}
        ]})
    );
    assert_eq!(
        project(
            usage_windows::project_json,
            &json!({"now":next,"account":{"stale_at":next}})
        ),
        true
    );
}

fn agent_matrix() -> Vec<Value> {
    let mut rows = Vec::new();
    for id in keys(&read(MANIFEST)["agent_names"]).into_iter().chain([
        "My-Runtime",
        "",
        "claude-code",
        "codex_cli",
        "trae x",
        "TRAE CLI",
        "pi.web",
        "Gemini CLI",
        "Cursor Agent",
        "co-dex",
        "🚀 Other",
    ]) {
        for spelling in [id.to_string(), id.to_uppercase()] {
            for gap in ["", " \t", "\u{feff}", "\u{85}"] {
                let raw = format!("{gap}{spelling}{gap}");
                for label in ["", " Label "] {
                    for display in [" ", " Custom "] {
                        rows.push(json!({"kind":raw, "label":label, "display_name":display}));
                    }
                }
            }
        }
    }
    rows
}

#[test]
fn product_names_and_fallbacks_are_reader_specific() {
    use Reader::*;
    let matrix = agent_matrix();
    assert_eq!(matrix.len(), 672);
    for row in matrix {
        let id = row["kind"].as_str().unwrap();
        let value = project(agent_names::project_json, &row);
        if row["display_name"] == " Custom " {
            assert_eq!(value, "Custom");
        } else if let AgentKind::Unknown(raw) = AgentKind::parse(id) {
            assert_eq!(value, if row["label"] == "" { raw } else { "Label" });
        } else {
            assert_eq!(value, AgentKind::parse(id).name());
        }
    }
    assert_eq!(AgentKind::parse(" My-Runtime "), AgentKind::Unknown("My-Runtime"));
    let inputs = [
        "",
        "  ",
        " My-Runtime ",
        " Codex ",
        "PI",
        "OpenCode",
        "trae-cli",
        " OMP ",
        "trae",
        "trae",
    ]
    .map(String::from);
    for (reader, key, expected) in [
        (
            Session,
            "session",
            json!([
                "Claude Code",
                "Claude Code",
                "My-Runtime",
                "Codex",
                "pi",
                "opencode",
                "TRAE CLI",
                "Oh My Pi",
                "TRAE",
                "TRAE"
            ]),
        ),
        (
            AppleUsage,
            "apple_usage",
            json!([
                null,
                "  ",
                " My-Runtime ",
                "Codex",
                "pi",
                "opencode",
                "TRAE CLI",
                " OMP ",
                "TRAE",
                "TRAE"
            ]),
        ),
        (
            AndroidUsage,
            "android_usage",
            json!([
                null,
                "  ",
                " My-Runtime ",
                " Codex ",
                "PI",
                "OpenCode",
                "TRAE CLI",
                " OMP ",
                "TRAE",
                "TRAE"
            ]),
        ),
    ] {
        assert_eq!(json!(reader.names(&inputs)), expected);
        assert_eq!(
            project(agent_names::project_json, &json!({"kinds":inputs,"reader":key})),
            expected
        );
        for (i, id) in inputs.iter().enumerate() {
            assert_eq!(json!(reader.name(id)), expected[i]);
        }
    }
}

#[test]
fn absent_anchors_move_runs_and_invisible_groups_keep_titles() {
    let catalog = json!([{"k":"a"}, {"k":"knowledge"}, {"k":"b"}, {"k":"c"}, {"k":"todos"},
        {"k":"kb","group":{"id":"duplicate"}}, {"k":"p:x/tail","group":{"id":"x","title":"X"}}]);
    let pages = json!({"order":["missing", "todo", "another", "kb", "knowledge"],
                      "groups":[{"id":"u:1","title":" Work "}]});
    let mut request = json!({"catalog":catalog,"record":{"pages":pages}});
    let hidden = project(navigation::project_json, &request);
    assert_eq!(
        hidden["sections"],
        json!([{"id":"","pages":[]},{"id":"u:1","title":"Work","pages":[]},
        {"id":"x","title":"X","pages":[]}])
    );
    request["record"]["sidebar_enabled"] = json!(["kb", "a", "b", "c", "todos", "p:x/tail"]);
    let shown = project(navigation::project_json, &request);
    assert_eq!(shown["visible_keys"], json!(["b", "c", "todos", "a", "kb", "p:x/tail"]));
    assert_eq!(shown["shown"], json!(["p:x/tail"]));
}

#[test]
fn borrowed_and_escaped_names_agree_for_every_reader() {
    for reader in ["session", "apple_usage", "android_usage"] {
        let raw =
            format!(r#"{{"reader":"{reader}","kinds":["pi","p\u0069","X-β","X-\u03b2","TRAE CLI","TRAE\u0020CLI"]}}"#);
        let names = read(&agent_names::project_json(&raw).unwrap());
        let pairs = names.as_array().unwrap();
        assert_eq!(pairs.len(), 6);
        assert!(pairs.as_chunks::<2>().0.iter().all(|[plain, escaped]| plain == escaped));
        assert_eq!(names[2], "X-β");
    }
}

#[test]
fn rejects_positional_ambiguous_and_answer_bearing_requests() {
    for (project, invalid) in [
        (
            navigation::project_json as Project,
            vec![
                r#"{"catalog":[],"record":{},"expected":{}}"#,
                r#"{"pages":[]}"#,
                r#"{"pages":{"order":"home"}}"#,
                r#"{"catalog":[["home"]],"record":{}}"#,
                r#"{"catalog":[],"record":[]}"#,
                r#"{"pages":{},"pages":{}}"#,
                r#"{"catalog":[],"record":{"sidebar_enabled":[false]}}"#,
                r#"{"pages":{"assign":{"kb":1}}}"#,
                r#"{"pages":{"future":1,"future":2}}"#,
                r#"{"pages":{"groups":[],"groups":[]}}"#,
                r#"{"pages":{"groups":[{"id":"x","future":1,"future":2}]}}"#,
                r#"{"pages":{"assign":{"kb":"a","kb":"b"}}}"#,
                r#"{"catalog":[],"record":{"pages":{"assign":{"kb":"a","kb":"b"}}}}"#,
                r#"{"pages":{"groups":[["bad","title"]]}}"#,
                r#"{"catalog":[{"k":"home","group":["bad"]}],"record":{}}"#,
                r#"{"catalog":[],"record":{"pages":[]}}"#,
            ],
        ),
        (
            usage_windows::project_json as Project,
            vec![
                r#"{"now":"bad","accounts":[]}"#,
                r#"{"accounts":[]}"#,
                r#"{"now":"2026-01-01T00:00:00Z","account":[]}"#,
                r#"{"now":"2026-01-01T00:00:00Z","accounts":[],"visible":[]}"#,
                r#"{"now":"2026-01-01T00:00:00Z","accounts":[{"id":"x","windows":[[]]}]}"#,
                r#"{"now":"2026-01-01T00:00:00Z","account":{"stale":0}}"#,
                r#"{"now":"2026-01-01T00:00:00Z","account":{},"accounts":[]}"#,
            ],
        ),
        (
            agent_names::project_json as Project,
            vec![
                r#"{"kind":1}"#,
                r#"{"kinds":[null]}"#,
                r#"{"kind":"x","kind":"y"}"#,
                r#"{"kind":"x","kinds":[]}"#,
                r#"{"kind":"x","expected":"X"}"#,
                r#"{"kind":"x","reader":{"session":null}}"#,
                r#"{"kinds":[],"reader":"future"}"#,
            ],
        ),
    ] {
        for bad in ["", "not JSON", "null", "{}", "[]", "{} {}"].into_iter().chain(invalid) {
            assert!(project(bad).is_err(), "accepted {bad}");
        }
    }
}

#[test]
#[ignore = "requires Go, Node 24 and the Web client's locked dependencies; see native/app-core/README.md"]
fn differential_against_go_and_web() {
    let mut navigation: Vec<_> = read(SIDEBAR)["cases"]
        .as_array()
        .unwrap()
        .iter()
        .map(|c| c["input"].clone())
        .collect();
    navigation.extend(sidebar_matrix());
    navigation.extend(cap_matrix());
    let aliases = alias_inputs();
    for pages in &aliases {
        navigation.push(json!({"catalog":[{"k":"home"},{"k":"kb"},{"k":"routines"},{"k":"p:notes/index","group":{"id":"notes","title":"Notes"}}],
            "record":{"pages":pages,"sidebar_enabled":["schedules","knowledge","home","p:notes/index"],"sidebar_omitted":["knowledge"]}}));
    }
    let usage = vec![usage_input(), usage_matrix()];
    let mut agents: Vec<_> = keys(&read(MANIFEST)["agent_names"])
        .into_iter()
        .map(|kind| json!({"kind":kind}))
        .collect();
    agents.extend(agent_matrix());
    let mut child = Command::new("node")
        .args([
            "--no-experimental-webstorage",
            "../../tests/sidebar_usage_differential.mjs",
        ])
        .env("VITEST", "true")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    let sent = serde_json::to_writer(
        child.stdin.take().unwrap(),
        &json!({"navigation":navigation,"aliases":aliases,"usage":usage,"agents":agents}),
    );
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success(), "reference batch failed: {}", output.status);
    sent.unwrap();
    let reference: Value = serde_json::from_slice(&output.stdout).unwrap();
    for (field, requests, f) in [
        ("navigation", navigation, navigation::project_json as Project),
        (
            "aliases",
            aliases.into_iter().map(|pages| json!({"pages":pages})).collect(),
            navigation::project_json as Project,
        ),
        ("usage", usage, usage_windows::project_json as Project),
        ("agents", agents, agent_names::project_json as Project),
    ] {
        let results = reference[field].as_array().unwrap();
        assert_eq!(results.len(), requests.len());
        for (i, request) in requests.iter().enumerate() {
            let actual = project(f, request);
            assert_eq!(actual, results[i], "{field} {i}: {request}");
            if field == "usage" {
                for (index, account) in request["accounts"].as_array().unwrap().iter().enumerate() {
                    let one = json!({"now":request["now"],"account":account});
                    assert_eq!(project(f, &one), results[i]["rows"][index]["stale"]);
                }
            }
        }
        println!("{field}: {} complete results matched", results.len());
    }
}
