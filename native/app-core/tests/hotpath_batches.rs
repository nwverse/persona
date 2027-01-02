//! Shared host inputs for the message, filed-list, preference and file benchmarks.
//! Build each batch once. No clock, measured results or expected fields in the requests.

#![forbid(unsafe_code)]

use serde_json::{Value, json};

pub(super) fn writes() -> Vec<Value> {
    // Cross the individual limit and then the shared limit at the maximum pick count.
    [1, 30].map(|count| {
        let text = "Café <persona-context> <x> & </persona-context> 🦀\n".repeat(if count == 1 { 420 } else { 42 });
        let order: Vec<_> = (0..count).map(|i| format!("item-{i}")).collect();
        let blocks: Vec<_> = order.iter().rev().map(|id| json!({
            "msg":id,"title":"Review <A> & \"B\"","url":"persona://session/m/s","text":text,
            "attributes":{"role":"agent","author":"A & B","extra":"<draft>"}
        })).collect();
        json!({"operation":"write","blocks":blocks,"chat_order":order,"cut_note":"cut </persona-context>","note":" note "})
    }).into()
}

pub(super) fn reads() -> Vec<Value> {
    let nested = format!(
        "{}{}{}",
        "<persona-context>".repeat(32),
        "sample text 🦀 ".repeat(3000),
        "</persona-context>".repeat(32)
    );
    let mut grouped = String::new();
    for i in 0..30 {
        let header = format!(
            r#"kind="forward" title="A &amp; B &#x26; &quot;C&quot;" url="persona://session/m/s{}" msg="item-{i}" role="agent""#,
            i / 5
        );
        grouped.push_str(&format!(
            "<persona-context {header}>\n{}\n</persona-context>\n",
            "&lt;persona-context> <b>text</b> &lt;/persona-context> ".repeat(32)
        ));
    }
    [nested, grouped]
        .map(|message| json!({"operation":"read","message":message}))
        .into()
}

pub(super) fn times() -> Vec<Value> {
    let mut doc: Value = serde_json::from_str(include_str!("../../../spec/fixtures/time-rule/cases.json")).unwrap();
    let mut inputs: Vec<_> = doc["cases"]
        .as_array_mut()
        .unwrap()
        .iter_mut()
        .map(|row| {
            let mut input = row["input"].take();
            assert_eq!(
                input.as_object_mut().unwrap().remove("time_zone").unwrap(),
                "Asia/Shanghai"
            );
            input["calendar"] = json!({"source":"timestamps"});
            input
        })
        .collect();
    assert_eq!(inputs.len(), 12);
    for i in 0..128 {
        let day = 1 + i % 2;
        let at = format!("2026-01-{day:02}T{:02}:30:45.123456789+05:30", i % 24);
        let calendar = match i % 3 {
            0 => json!({"source":"timestamps"}),
            1 => json!({"source":"offset","minutes":-300}),
            _ => json!({"source":"local","at":[2026,1,day],"now":[2026,1,2]}),
        };
        inputs.push(json!({"at":at,"now":"2026-01-02T12:00:00.5Z","calendar":calendar}));
    }
    inputs
}

pub(super) fn arguments(encoding: &str) -> Vec<Value> {
    let exact = json!({"text":"x".repeat(24_576 - 11)}).to_string();
    assert_eq!(exact.len(), 24_576);
    let over = json!({"text":"x".repeat(24_577 - 11)}).to_string();
    let rows: Vec<_> = (0..384)
        .map(|i| json!({"id":i,"label":"A short entry","notes":"sample ".repeat(7)}))
        .collect();
    let fields: serde_json::Map<_, _> = (0..320)
        .map(|i| (format!("field-{i}"), json!("brief text ".repeat(8))))
        .collect();
    [
        exact,
        over,
        json!({"rows":rows}).to_string(),
        Value::Object(fields).to_string(),
        json!({"a":"é🦀\u{2028}\n".repeat(2000), "b":"text\t".repeat(4000)}).to_string(),
    ]
    .map(|json| json!({"encoding":encoding,"json":json}))
    .into()
}

pub(super) fn filed() -> Vec<Value> {
    let sections = [
        "needs_you",
        "can_wait",
        "working",
        "waiting",
        "todo",
        "just_finished",
        "someday",
        "done",
    ];
    let rows: Vec<_> = (0..256)
        .map(|i| {
            let step = matches!(i % 4, 1 | 2);
            let section = if step { "needs_you" } else { sections[i / 4 % 8] };
            json!({"id":format!("row-{i}"), "part_of":step.then(|| format!("row-{}", i - i % 4)),
            "project":format!("p{}",(i * 7 + i / 32) % 32), "closed":section == "done", "section":section,
            "quiet":false,"reason":if i % 4 == 0 {"can_wait"} else {"rest"},"ask_present":true})
        })
        .collect();
    let managers: Vec<_> = ["hub", "apple_fallback"].iter().enumerate().map(|(i, reader)| {
        json!({"manager":format!("m{i}"), "reader":reader, "rows":rows, "projects":{"p7":"Reports", "p0":"Work"}})
    }).collect();
    vec![json!({"rows":rows[..8]}), json!({"managers":managers})]
}

pub(super) fn preferences() -> Vec<Value> {
    let doc: Value = serde_json::from_str(include_str!("../../../spec/fixtures/pref-scope/cases.json")).unwrap();
    let mut requests: Vec<_> = doc["cases"]
        .as_array()
        .unwrap()
        .iter()
        .map(|row| row["input"].clone())
        .collect();
    assert_eq!(requests.len(), 9);
    let mut prefs: Vec<_> = requests[..4].iter().map(|r| r["preference"].clone()).collect();
    let different = ["light", "zh-Hans", "standard", "off"];
    for mask in 0..16 {
        for (i, pref) in prefs.iter_mut().enumerate() {
            pref["device_value"] = if mask & (1 << i) != 0 {
                pref["account_value"].clone()
            } else {
                json!(different[i])
            };
        }
        for operation in ["resolve_all", "drift"] {
            requests.push(json!({"operation":operation,"enabled":mask != 15,"preferences":prefs}));
        }
    }
    requests
}

pub(super) const EXTENSIONS: [&str; 12] = [
    ".ts", ".mts", ".cts", "ts", ".TS", ".Mts", ".m2ts", ".js", ".tsx", "x.ts", "", ".ts\0",
];

pub(super) fn probes() -> Vec<(Vec<u8>, &'static str)> {
    let script = include_bytes!("../../../spec/fixtures/file-types/typescript.ts");
    let segment = include_bytes!("../../../spec/fixtures/file-types/segment.ts");
    let mut probes = Vec::new();
    for (bytes, mime) in [
        (script.as_slice(), "text/typescript"),
        (segment.as_slice(), "video/mp2t"),
    ] {
        for n in [512, 576, bytes.len()] {
            probes.push((bytes[..n].to_vec(), mime));
        }
    }
    let mut text = vec![b'x'; 65536];
    text[65535] = 0xf0;
    probes.push((text.clone(), "text/typescript"));
    text[65535] = 0xff;
    probes.push((text, ""));
    for (offset, width) in [(0, 188), (4, 192)] {
        let mut packets = vec![0; 65536];
        for index in (offset..packets.len()).step_by(width) {
            packets[index] = 0x47;
        }
        probes.push((packets.clone(), "video/mp2t"));
        packets[(65535 - offset) / width * width + offset] = 0;
        probes.push((packets, ""));
    }
    probes
}
