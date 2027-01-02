//! The same requests for the typed projections and the two host codec measurements.
//! Build these before starting the meter. Never send expected answers to a projector.

#![forbid(unsafe_code)]

use std::path::Path;
use std::process::Command;

use serde_json::{Value, json};

fn fixture(file: &str) -> Value {
    let path = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../../../spec/fixtures")
        .join(file);
    serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap()
}

fn cases(file: &str, n: usize) -> Vec<Value> {
    let mut rows = fixture(file);
    let rows = rows["cases"].as_array_mut().unwrap();
    assert_eq!(rows.len(), n);
    std::mem::take(rows)
}

pub(super) fn replies() -> Vec<Value> {
    let rows = cases("reply-language/cases.json", 22);
    let mut requests: Vec<_> = rows.iter().map(|row| row["input"].clone()).collect();
    for (name, n) in [
        ("english", 72),
        ("english_with_code", 32),
        ("chinese_with_code_links_paths", 16),
        ("japanese_with_english_terms", 12),
    ] {
        let row = rows.iter().find(|row| row["name"] == name).unwrap();
        let paragraph = row["input"]["text"].as_str().unwrap();
        requests.push(json!({"text": format!("{paragraph}\n\n").repeat(n)}));
    }
    requests
}

pub(super) fn crops() -> Vec<(Vec<u8>, String)> {
    let root = Path::new(env!("CARGO_MANIFEST_DIR"));
    let mut crops = Vec::new();
    for row in cases("look-colors/cases.json", 5) {
        let file = root
            .join("../../../../spec/fixtures/look-colors")
            .join(row["file"].as_str().unwrap());
        let png = Command::new("python3")
            .arg("-I")
            .arg(root.join("../../tests/look_colors_rgba.py"))
            .arg(file)
            .output()
            .unwrap();
        assert!(png.status.success(), "{}", String::from_utf8_lossy(&png.stderr));
        assert_eq!(png.stdout.len(), 16 * 16 * 4);
        crops.push((png.stdout, row["expected_seed"].as_str().unwrap().to_owned()));
    }
    // Circular mask, two gradients and a low-saturation region. Deterministic texture
    // varies adjacent channels. Sorting the 4,838 selected pixels gives (236, 131, 96).
    let mut rgba = Vec::with_capacity(128 * 128 * 4);
    for i in 0..128 * 128u32 {
        let (x, y) = ((i % 128) as u8, (i / 128) as u8);
        let grain = (i.wrapping_mul(2_654_435_761) >> 27) as u8;
        let pixel = if (i32::from(x) - 64).pow(2) + (i32::from(y) - 64).pow(2) > 64 * 64 {
            [0; 4]
        } else if y < 48 {
            [35 + grain, 105 + x / 2, 190 + grain, 255]
        } else if x < 72 {
            [220 + grain, 90 + y / 2, 80 + grain, 255]
        } else {
            [135 + grain, 100 + y, 70 + x, 255]
        };
        rgba.extend(pixel);
    }
    crops.push((rgba, "#EC8360".into()));
    crops
}

pub(super) fn sidebars() -> Vec<Value> {
    let mut requests: Vec<_> = cases("navigation/sidebar-default-hidden.json", 5)
        .into_iter()
        .map(|mut row| row["input"].take())
        .collect();
    let mut keys: Vec<_> = [
        "home",
        "kb",
        "routines",
        "todos",
        "machines",
        "inbox",
        "settings",
        "review-center",
    ]
    .map(String::from)
    .into();
    keys.extend((0..120).map(|i| format!("p:group{}/page{i}", i % 12)));
    let mut catalog: Vec<_> = keys
        .iter()
        .enumerate()
        .map(|(i, k)| {
            if i < 8 {
                json!({"k":k,"top":i < 3})
            } else {
                let id = format!("group{}", (i - 8) % 12);
                json!({"k":k,"group":{"id":id,"title":id}})
            }
        })
        .collect();
    catalog.push(json!({"k":"knowledge"})); // Duplicate after migration: first entry wins.
    let order: Vec<_> = keys.iter().step_by(2).rev().collect();
    let shown: Vec<_> = keys.iter().skip(3).step_by(7).collect();
    let hidden: Vec<_> = keys.iter().skip(1).step_by(11).collect();
    let omitted: Vec<_> = keys.iter().step_by(8).collect();
    let mut assign = json!({"schedules":"u:work", "knowledge":"group1"});
    for key in keys.iter().skip(9).step_by(13) {
        assign[key] = json!("u:work");
    }
    requests.push(json!({"catalog":catalog,"record":{
        "sidebar_enabled":keys[..96],"sidebar_omitted":omitted,
        "pages":{"order":order,"shown":shown,"hidden":hidden,"assign":assign,
            "groups":[{"id":"u:work","title":" Work "},{"id":"group1","title":"Notes"}],"removed":["group2"]}}}));
    requests
}

pub(super) fn aliases() -> [Value; 2] {
    let fixture = fixture("navigation/sidebar-page-aliases.json");
    let web = &fixture["web"];
    let mut old = web.clone();
    old.as_object_mut()
        .unwrap()
        .extend(fixture["harmonyAliases"].as_object().unwrap().clone());
    [json!({"pages":web}), json!({"pages":old})]
}

pub(super) fn usage() -> [Value; 2] {
    let doc = fixture("usage-windows/visibility.json");
    let accounts = doc["accounts"].as_array().unwrap();
    assert_eq!(accounts.len(), 4);
    let scaled: Vec<_> = (0..64)
        .map(|i| {
            let mut row = accounts[i % 4].clone();
            row["id"] = json!(format!("account-{i}"));
            row["windows"].as_array_mut().unwrap().extend([
                json!({"label":"daily","resets_at":format!("2026-12-01T13:{:02}:00.123Z", i % 60)}),
                json!({"label":"expired","resets_at":doc["now"]}),
                json!({"label":"total"}),
            ]);
            row
        })
        .collect();
    [
        json!({"now":doc["now"],"accounts":accounts}),
        json!({"now":doc["now"],"accounts":scaled}),
    ]
}

pub(super) fn names() -> Vec<Value> {
    let doc = fixture("agent-names/names.json");
    let mut kinds: Vec<_> = doc["names"].as_object().unwrap().keys().cloned().collect();
    assert_eq!(kinds.len(), 10);
    let variants = [
        "Claude-Code",
        "",
        "Pi.Web",
        "future-β",
        " TRAE · local",
        "OpenCode",
        "Codex_CLI",
        "O.M.P",
    ];
    for i in 0..128 {
        let kind = if i % 4 == 0 {
            variants[i / 4 % variants.len()]
        } else {
            &kinds[i % 10]
        };
        kinds.push(kind.to_owned());
    }
    ["session", "apple_usage", "android_usage"]
        .into_iter()
        .map(|reader| json!({"reader":reader,"kinds":kinds}))
        .collect()
}

pub(super) fn messages() -> Vec<Value> {
    let mut rows = cases("injected/cases.json", 18);
    let replacement = cases("injected/split/lost_tasks.json", 1);
    let old = rows.remove(11);
    assert_eq!(old["name"], replacement[0]["name"]);
    assert_eq!(old["input"], replacement[0]["input"]);
    rows.extend(replacement);
    let mut requests: Vec<_> = rows.into_iter().map(|mut r| r["input"].take()).collect();
    let notice = requests[0]["text"].as_str().unwrap().to_owned();
    for i in 0..128 {
        let text = match i % 16 {
            0 => format!(
                "<persona-context kind=\"message-source\">{{\"kind\":\"task\",\"author\":\"user\"}}</persona-context>\n{notice}"
            ),
            1 => format!("<persona-context>snapshot {i}</persona-context>\n{notice}"),
            2 => format!("{notice}\nReport {i}"),
            3 => "A longer paragraph with sample output. ".repeat(256),
            _ => format!("Could you check update {i} and send the summary?"),
        };
        requests.push(json!({"text":text}));
    }
    requests
}

pub(super) fn prompts() -> Vec<Value> {
    let mut requests: Vec<_> = cases("star-prompt/cases.json", 13)
        .into_iter()
        .map(|row| json!({"now":row["now"],"event":row["event"],"state":row["state"]}))
        .collect();
    // Independent saved device snapshots. Include queries and launches on both sides of a cooldown.
    for i in 0..128 {
        let now = 1_798_761_600_000i64 + i * 3_600_000;
        let event = match i % 32 {
            0 => Some("onboarded"),
            20 => Some("later"),
            22 => Some("hidePill"),
            31 => Some("star"),
            n if n % 3 == 0 => None,
            _ => Some("launch"),
        };
        requests.push(
            json!({"now":now,"event":event,"state":{"launches":i,"threshold":if i<32 {20} else {40},
            "done":i>=96,"pillHidden":i%8==7,"welcomed":i!=0,
            "snoozedUntil":(i>=32).then_some(1_798_761_600_000i64 + 80*3_600_000)}}),
        );
    }
    requests
}
