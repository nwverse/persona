//! The manifest pins names only. The input never contains an expected class or localization key.

use std::collections::BTreeSet;
#[cfg(feature = "link-routing")]
use std::process::{Command, Stdio};

#[cfg(feature = "link-routing")]
use persona_core::link_routing::{self, LinkUrlClass, LinkUrlClass::*};
use persona_core::permission_title::{self, PermissionTitleKey};
use serde_json::{Value, json};

#[cfg(feature = "link-routing")]
const LINKS: &str = include_str!("../../../../../spec/fixtures/link-routing/url-classification.json");
const TITLES: &str = include_str!("../../../../../spec/fixtures/permission-title/cases.json");
const MANIFEST: &str = include_str!("../../../tests/link_routing_permission_title_manifest.json");

fn fixtures(source: &str) -> Vec<Value> {
    let doc: Value = serde_json::from_str(source).unwrap();
    assert_eq!(doc["version"], 1);
    doc["cases"].as_array().unwrap().clone()
}

fn manifest_matches(rows: &[Value], names: &[Value], count: usize) -> bool {
    let mut seen = BTreeSet::new();
    rows.len() == count
        && names.len() == count
        && rows
            .iter()
            .zip(names)
            .all(|(row, name)| name.as_str().is_some_and(|s| !s.is_empty() && seen.insert(s)) && row["name"] == *name)
}

#[cfg(feature = "link-routing")]
fn link(raw: &str) -> Value {
    let result = link_routing::project_json(&json!({"url":raw}).to_string()).unwrap();
    let value: Value = serde_json::from_str(&result).unwrap();
    assert_eq!(value, json!(link_routing::classify_url(raw)));
    value
}

fn title(input: &Value) -> Value {
    let result = permission_title::project_json(&input.to_string()).unwrap();
    let value: Value = serde_json::from_str(&result).unwrap();
    let pick = permission_title::pick(
        input["tool_name"].as_str().unwrap_or_default(),
        input["command"].as_str().unwrap_or_default(),
    );
    assert_eq!(value, json!(pick));
    value
}

fn check_manifest(domain: &str, source: &str, count: usize, run: impl Fn(&Value) -> Value) {
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 2);
    let rows = fixtures(source);
    let mut names = manifest[domain].as_array().unwrap().clone();
    assert!(manifest_matches(&rows, &names, count));
    names.swap(0, 1);
    assert!(!manifest_matches(&rows, &names, count));
    for row in rows {
        let actual = run(&row);
        assert_eq!(actual, row["expected"], "{}", row["name"]);
        if let Some(values) = actual.get("values") {
            assert_ne!(values["what"], "");
            assert_ne!(actual, json!({"key":actual["key"]}));
        }
    }
    println!("{domain}: {count}/{count} complete results; swapped manifest rejected");
}

#[test]
fn exact_permission_manifest_and_complete_results() {
    check_manifest("permission-title", TITLES, 16, |row| title(row.get("input").unwrap()));
}

#[cfg(feature = "link-routing")]
#[test]
fn exact_link_manifest_and_complete_results() {
    check_manifest("link-routing", LINKS, 50, |row| link(row["url"].as_str().unwrap()));
}

#[test]
fn reject_wrong_shapes_duplicate_fields_and_injected_results() {
    for bad in [
        "",
        "not JSON",
        "null",
        "true",
        r#""""#,
        "[]",
        r#"["a","b"]"#,
        r#"{"expected":{}}"#,
    ] {
        #[cfg(feature = "link-routing")]
        assert!(link_routing::project_json(bad).is_err());
        assert!(permission_title::project_json(bad).is_err());
    }
    #[cfg(feature = "link-routing")]
    for bad in [
        "{}",
        r#"["https://example.com"]"#,
        r#"{"url":null}"#,
        r#"{"url":1}"#,
        r#"{"url":{}}"#,
        r#"{"url":"","url":"https://example.com"}"#,
        r#"{"url":"","expected":"public"}"#,
    ] {
        assert_eq!(link_routing::project_json(bad), Err("link_routing: invalid input"));
    }
    for bad in [
        r#"{"tool_name":null}"#,
        r#"{"command":42}"#,
        r#"{"tool_name":{"mail_send":null}}"#,
        r#"{"command":"a","command":"b"}"#,
        r#"{"tool_name":"Edit","key":"permission_mail_send"}"#,
    ] {
        assert_eq!(
            permission_title::project_json(bad),
            Err("permission_title: invalid input")
        );
    }
    #[cfg(feature = "link-routing")]
    assert_eq!(link(""), "invalid");
    assert_eq!(permission_title::pick("", ""), PermissionTitleKey::Empty);
    assert_eq!(title(&json!({})), json!({"key":""}));
}

#[cfg(feature = "link-routing")]
mod urls {
    use super::LinkUrlClass::{self, *};
    use std::net::{Ipv4Addr, Ipv6Addr};

    const SHARED_METADATA: [[u8; 4]; 4] = [
        [169, 254, 169, 254],
        [169, 254, 0, 23],
        [169, 254, 42, 42],
        [100, 100, 100, 200],
    ];
    const NODE_METADATA: [[u8; 4]; 4] = [
        [168, 63, 129, 16],
        [192, 0, 0, 192],
        [169, 254, 170, 2],
        [169, 254, 170, 23],
    ];

    fn v4_forms(octets: [u8; 4]) -> [String; 4] {
        let addr = Ipv4Addr::from(octets);
        let hi = u32::from(addr) >> 16;
        let lo = u32::from(addr) & 0xffff;
        [
            addr.to_string(),
            format!("[::ffff:{addr}]"),
            format!("[::FfFf:{hi:X}:{lo:X}]"),
            format!("[0000:0000:0000:0000:0000:ffff:{hi:04x}:{lo:04x}]"),
        ]
    }

    fn transitions(octets: [u8; 4]) -> [String; 5] {
        let inner = u32::from_be_bytes(octets);
        let (hi, lo) = ((inner >> 16) as u16, inner as u16);
        [
            format!("[64:ff9b::{hi:x}:{lo:x}]"),
            format!("[2002:{hi:x}:{lo:x}::1]"),
            format!("[2001::{:x}:{:x}]", !hi, !lo),
            format!("[::{hi:x}:{lo:x}]"),
            format!("[::ffff:0:{hi:x}:{lo:x}]"),
        ]
    }

    fn ip_matrix(rows: &mut Vec<(String, LinkUrlClass)>) {
        // Both ends of each range plus adjacent public addresses. All mapped encodings
        // must preserve the original IPv4 decision, including the whole zero block.
        for (class, addresses) in [
            (
                Private,
                &[
                    [0, 0, 0, 0],
                    [0, 1, 2, 3],
                    [0, 255, 255, 255],
                    [10, 0, 0, 1],
                    [10, 255, 255, 255],
                    [100, 64, 0, 0],
                    [100, 127, 255, 255],
                    [127, 0, 0, 1],
                    [127, 255, 255, 255],
                    [169, 254, 0, 0],
                    [169, 254, 255, 255],
                    [172, 16, 0, 0],
                    [172, 31, 255, 255],
                    [192, 168, 0, 0],
                    [192, 168, 255, 255],
                    [224, 0, 0, 0],
                    [239, 255, 255, 255],
                ][..],
            ),
            (
                Public,
                &[
                    [1, 0, 0, 0],
                    [9, 255, 255, 255],
                    [11, 0, 0, 0],
                    [100, 63, 255, 255],
                    [100, 128, 0, 0],
                    [126, 255, 255, 255],
                    [128, 0, 0, 0],
                    [169, 253, 255, 255],
                    [169, 255, 0, 0],
                    [172, 15, 255, 255],
                    [172, 32, 0, 0],
                    [192, 167, 255, 255],
                    [192, 169, 0, 0],
                    [223, 255, 255, 255],
                    [240, 0, 0, 0],
                ][..],
            ),
            (Metadata, &SHARED_METADATA[..]),
        ] {
            for &octets in addresses {
                for host in v4_forms(octets) {
                    for scheme in ["http", "HTTPS"] {
                        for port in ["", ":1", ":00080", ":65535"] {
                            rows.push((format!("{scheme}://{host}{port}/a%20b?x=@#frag"), class));
                        }
                    }
                }
                let addr = Ipv4Addr::from(octets);
                let [a, b, c, d] = octets;
                for malformed in [
                    format!("{addr}."),
                    format!("0{addr}"),
                    format!("0x{a:X}.{b}.{c}.{d}"),
                    format!("{a}.0X{b:X}.0x{c:x}.{d}"),
                    format!("{a}.{b}.{c}"),
                    format!("{a}.0x{d:x}"),
                    format!("0x{:x}", u32::from(addr)),
                    u32::from(addr).to_string(),
                    format!("[::ffff:0{addr}]"),
                ] {
                    rows.push((format!("http://{malformed}/"), Invalid));
                }
            }
        }
        for (class, addresses) in [
            (
                Private,
                &[
                    "::", "::1", "fc00::", "fdff::1", "fe80::", "febf::1", "ff00::", "ffff::1",
                ][..],
            ),
            (
                Public,
                &[
                    "fbff::1",
                    "fe00::1",
                    "fe7f::1",
                    "fec0::1",
                    "::fffe:a9fe:a9fe",
                    "64:ff9b:1::a9fe:a9fe",
                    "2001:1::5601:5601",
                ][..],
            ),
            (Metadata, &["fd00:ec2::254", "fd20:ce::254"][..]),
        ] {
            for addr in addresses {
                let full = addr
                    .parse::<Ipv6Addr>()
                    .unwrap()
                    .segments()
                    .map(|s| format!("{s:04X}"))
                    .join(":");
                for ip in [addr.to_string(), full] {
                    for port in ["", ":8080"] {
                        rows.push((format!("http://[{ip}]{port}/"), class));
                    }
                }
            }
        }
        for host in transitions([93, 184, 216, 34]) {
            rows.push((format!("http://{host}/"), Public));
        }
        for ip in [
            "",
            "::1::",
            "gg::1",
            "::12345",
            "::1%25zone",
            "::1%zone",
            "1:2:3:4:5:6:7",
            "1:2:3:4:5:6:7:8:9",
            "::ffff:127.1",
            "::ffff:127.0.0.256",
            "::ffff:0177.0.0.1",
            "127.0.0.1",
        ] {
            rows.push((format!("http://[{ip}]/"), Invalid));
        }
    }

    pub(super) fn link_matrix() -> Vec<(String, LinkUrlClass)> {
        let mut rows = Vec::new();
        ip_matrix(&mut rows);
        for (class, hosts) in [
            (
                Metadata,
                &[
                    "metadata.google.internal",
                    "a.b.metadata.google.internal",
                    "metadata.azure.com",
                    "metadata",
                    "metadata.tencentyun.com",
                    "instance-data",
                ][..],
            ),
            (Private, &["localhost"][..]),
            (
                Public,
                &[
                    "notmetadata.google.internal",
                    "metadata.example",
                    "0xdeadbeef.example",
                    "face.cafe",
                    "dead.beef",
                    "deadbeef.internal",
                    "bücher.example",
                    "i\u{307}nstance-data",
                    "\u{130}nstance-data.example",
                ][..],
            ),
        ] {
            for host in hosts {
                for sep in [".", "\u{3002}", "\u{ff0e}", "\u{ff61}"] {
                    for case in [host.to_string(), host.to_uppercase()] {
                        for dot in ["", sep] {
                            rows.push((format!("hTtPs://{}{dot}:443/", case.replace('.', sep)), class));
                        }
                    }
                }
            }
        }
        for (host, expected) in [
            ("metadata.google.internal", Metadata),
            ("169.254.169.254", Metadata),
            ("127.0.0.1", Private),
            ("127.1", Invalid),
        ] {
            let wide: String = host
                .bytes()
                .map(|b| char::from_u32(u32::from(b) + 0xfee0).unwrap())
                .collect();
            rows.push((format!("http://{wide}/"), expected));
        }
        for host in ["example.com", "127.0.0.1", "[::1]", "[fd00:ec2::254]", "metadata"] {
            for scheme in ["http", "https", "FTP", "file", "javascript", "http+unix", ""] {
                for user in ["", "@", "a@", "a:b@", "a@b@"] {
                    for port in ["0", "000", "65536", "-1", "+80", "xx", "80:81", "443"] {
                        if matches!(scheme, "http" | "https") && user.is_empty() && port == "443" {
                            continue;
                        }
                        rows.push((format!("{scheme}://{user}{host}:{port}/"), Invalid));
                    }
                }
            }
        }
        for byte in (0..=32u8).chain([127, b'\\']) {
            let c = char::from(byte);
            for raw in [
                format!("{c}https://example.com"),
                format!("http://example{c}.com/"),
                format!("http://example.com/a{c}b"),
            ] {
                rows.push((raw, Invalid));
            }
        }
        for bad in [
            "//example.com",
            "https:/example.com",
            "http:///example.com",
            "http://:80/",
            "http://[::1]extra",
            "https://[::1",
            "http://::1/",
            "http://256.0.0.1/",
        ] {
            rows.push((bad.into(), Invalid));
        }
        for (prefix, class) in [
            ("http://example.com/", Public),
            ("https://[::1]/", Private),
            ("http://metadata/", Metadata),
        ] {
            for ch in ['x', 'é', '界', '🌏'] {
                for bytes in 8191..=8193 {
                    let n = bytes - prefix.len();
                    let raw = format!(
                        "{prefix}{}{}",
                        ch.to_string().repeat(n / ch.len_utf8()),
                        "a".repeat(n % ch.len_utf8())
                    );
                    assert_eq!(raw.len(), bytes);
                    rows.push((raw, if bytes > 8192 { Invalid } else { class }));
                }
            }
        }
        rows
    }

    // These probes are intentionally separate from parity: pin *both* current reference
    // results and the specific decision expected from Rust. Never ignore a mismatch.
    pub(super) fn link_probes() -> Vec<(String, [LinkUrlClass; 3])> {
        let mut rows = Vec::new(); // Rust, Go (fixture resolver), Web
        for bytes in NODE_METADATA {
            let web = if bytes[0] == 169 { Private } else { Public };
            for host in v4_forms(bytes) {
                rows.push((format!("http://{host}/"), [Metadata, Metadata, web]));
            }
        }
        for ip in [
            "fd00:ec2::23",
            "fd00:c1::a9fe:a9fe",
            "fd00:42::42",
            "fd00:a9fe:a9fe::1",
            "fd00:100::100:200",
        ] {
            rows.push((format!("http://[{ip}]/"), [Metadata, Metadata, Private]));
        }
        for bytes in SHARED_METADATA
            .into_iter()
            .chain(NODE_METADATA)
            .chain([[10, 0, 0, 1], [127, 0, 0, 1]])
        {
            let expected = if bytes[0] == 10 || bytes[0] == 127 {
                Private
            } else {
                Metadata
            };
            for host in transitions(bytes) {
                rows.push((format!("http://{host}/"), [expected, expected, Public]));
            }
        }
        for (url, classes) in [
            ("http://a.localhost./", [Private, Public, Private]),
            ("http://meta\u{ad}data/", [Metadata, Metadata, Public]),
            ("http://\u{130}nstance-data/", [Metadata, Metadata, Public]),
            ("http://METADATA.GOOGLE.\u{130}nternal./", [Metadata, Metadata, Public]),
            (
                "http://x.metadata\u{3002}google\u{ff0e}\u{130}nternal\u{ff61}/",
                [Metadata, Metadata, Public],
            ),
            ("http://example.1/", [Invalid, Public, Invalid]),
            ("http://1.2.3.4.5/", [Invalid, Public, Invalid]),
            ("http://%31%32%37.0.0.1/", [Invalid, Invalid, Public]),
            ("http://example.com/a%", [Invalid, Invalid, Public]),
            ("http://example.com/#%", [Invalid, Invalid, Public]),
            ("http://example.com:/", [Invalid, Public, Public]),
            ("http://[2001:db8::1]:/", [Invalid, Public, Public]),
            ("http://127.0.0.1../", [Invalid, Public, Public]),
            ("http://a..b/", [Invalid, Public, Public]),
            ("http://example.com/x\u{a0}", [Invalid, Public, Public]),
            ("http://example.com/x\u{85}", [Invalid, Public, Public]),
            ("http://example.com/x\u{2003}", [Invalid, Public, Public]),
            ("http://example.com/x\u{feff}", [Invalid, Public, Public]),
        ] {
            rows.push((url.into(), classes));
        }
        rows
    }
}

#[cfg(feature = "link-routing")]
use urls::{link_matrix, link_probes};

fn fallback(what: &str) -> Value {
    json!({"key":"permission_run_fallback", "values":{"what":what}})
}

fn title_matrix() -> Vec<(Value, Value)> {
    let mut rows = Vec::new();
    let spaces = [" ", "    ", "\t", "\r\n", "\u{a0}", "\u{feff}"];
    for (tool, key) in [
        ("personal_todo_complete", "permission_todo_complete"),
        ("todo_complete", "permission_todo_complete"),
        ("personal_todo_create", "permission_todo_create"),
        ("todo_create", "permission_todo_create"),
        ("personal_todo_update", "permission_todo_update"),
        ("todo_update", "permission_todo_update"),
        ("mail_send", "permission_mail_send"),
        ("message_send", "permission_message_send"),
        ("conversation_send", "permission_message_send"),
        ("schedule_followup", "permission_reminder_set"),
        ("schedule_routine", "permission_routine_set"),
        ("kb_update", "permission_knowledge_write"),
    ] {
        for pad in spaces {
            for command in ["", "ol POST /calendar/events", "unknown\nsecond"] {
                rows.push((
                    json!({"tool_name":format!("{pad}{tool}{pad}"), "command":command}),
                    json!({"key":key}),
                ));
            }
        }
    }
    for (method, path, key) in [
        ("POST", "/calendar/events", "permission_calendar_event_add"),
        ("POST", "/todos", "permission_todo_create"),
        ("PATCH", "/todos/td_1", "permission_todo_update"),
        ("PATCH", "/todos/td_2?view=all", "permission_todo_update"),
        ("POST", "/conversations/chat-1/messages", "permission_message_send"),
    ] {
        for a in spaces {
            for b in spaces {
                for slash in ["", "/"] {
                    for args in ["", "  '{}'", "\nignored"] {
                        let cmd = format!("  ol{a}{method}{b}{path}{slash}{args}  ");
                        rows.push((json!({"tool_name":" Bash ", "command": cmd}), json!({"key":key})));
                    }
                }
            }
        }
    }
    for tool in ["", "Edit", "Bash", "MAIL_SEND"] {
        for pad in spaces {
            for (command, first) in [
                ("", tool),
                ("one \r\ntwo", "one"),
                ("plain\n  ol POST /todos", "plain"),
                ("ol\u{85}POST /todos", "ol\u{85}POST /todos"),
                ("run 🌏\nnext", "run 🌏"),
            ] {
                let expected = if first.is_empty() {
                    json!({"key":""})
                } else {
                    fallback(first)
                };
                rows.push((
                    json!({"tool_name":format!(" {tool} "),"command":format!("{pad}{command}{pad}")}),
                    expected,
                ));
            }
        }
    }
    for method in ["GET", "POST", "PATCH", "PUT", "DELETE", "post", "OPTIONS"] {
        for path in [
            "calendar/events",
            "/",
            "/unknown",
            "/calendar/events/extra",
            "/todos//missing",
            "/todos/a/b",
            "/conversations//messages",
            "/conversations/a/b/messages",
            "/conversations/a/messages?x",
            "//todos",
        ] {
            for gap in [" ", "  ", "\t"] {
                let first = format!("ol{gap}{method}{gap}{path} '{{}}'");
                rows.push((json!({"command":format!(" {first}  \nnext")}), fallback(&first)));
            }
        }
    }
    for wrong in [
        "ol GET /todos",
        "ol PUT /todos/id",
        "ol DELETE /calendar/events",
        "ol PATCH /todos/",
        "ol POST /todos/id",
        "ol POST /conversations/ /messages",
        "env ol POST /todos",
        "olPOST /todos",
        "OL POST /todos",
    ] {
        rows.push((json!({"tool_name":"other", "command":wrong}), fallback(wrong)));
    }
    rows
}

// HarmonyOS has extra routes and removes any number of trailing slashes. They are
// not part of the shared Web table; the production readers stay untouched.
fn title_probes() -> Vec<(Value, Value, Value)> {
    [
        ("POST /tasks", "permission_todo_create"),
        ("PATCH /tasks/id", "permission_todo_update"),
        ("DELETE /tasks/id", "permission_todo_update"),
        ("DELETE /todos/id", "permission_todo_update"),
        ("POST /modules/personal-todos/items", "permission_todo_create"),
        ("PATCH /modules/personal-todos/items/id", "permission_todo_update"),
        ("DELETE /modules/personal-todos/items/id", "permission_todo_update"),
        ("POST /todos///", "permission_todo_create"),
        ("PATCH /todos/id//", "permission_todo_update"),
        ("POST /calendar/events//", "permission_calendar_event_add"),
        ("POST /conversations/id/messages//", "permission_message_send"),
    ]
    .into_iter()
    .map(|(rest, key)| {
        let command = format!("ol {rest}");
        (
            json!({"tool_name":"Bash", "command":command}),
            fallback(&command),
            json!({"key":key}),
        )
    })
    .collect()
}

#[cfg(feature = "link-routing")]
#[test]
fn bounded_encodings_ranges_authorities_and_byte_lengths() {
    let shared = link_matrix();
    let probes = link_probes();
    assert_eq!((shared.len(), probes.len()), (3360, 89));
    for (url, expected) in &shared {
        assert_eq!(link(url), json!(expected), "{url:?}");
    }
    for (url, [expected, _, _]) in &probes {
        assert_eq!(link(url), json!(expected), "{url:?}");
        assert_ne!(*expected, Public);
    }
    println!(
        "link-routing: {} common states and {} fail-closed probes",
        shared.len(),
        probes.len()
    );
}

#[test]
fn bounded_tool_precedence_command_grammar_and_first_line() {
    let shared = title_matrix();
    let probes = title_probes();
    assert_eq!((shared.len(), probes.len()), (1635, 11));
    for (input, expected) in &shared {
        let actual = title(input);
        assert_eq!(actual, *expected, "{input}");
        if let Some(what) = actual["values"]["what"].as_str() {
            assert!(!what.is_empty() && !what.contains('\n'));
        }
    }
    for (input, expected, _) in &probes {
        assert_eq!(title(input), *expected, "{input}");
    }
    println!(
        "permission-title: {} common states and {} platform probes",
        shared.len(),
        probes.len()
    );
}

#[cfg(feature = "link-routing")]
#[test]
#[ignore = "requires Go, Node 24 and the Web client's locked dependencies; see native/app-core/README.md"]
fn differential_against_go_web_and_harmony() {
    let mut urls: Vec<_> = fixtures(LINKS).into_iter().map(|mut row| row["url"].take()).collect();
    urls.extend(link_matrix().into_iter().map(|(url, _)| json!(url)));
    let mut titles: Vec<_> = fixtures(TITLES)
        .into_iter()
        .map(|mut row| row["input"].take())
        .collect();
    titles.extend(title_matrix().into_iter().map(|(input, _)| input));
    let (common_urls, common_titles) = (urls.len(), titles.len());
    let edges = link_probes();
    let extra = title_probes();
    urls.extend(edges.iter().map(|(url, _)| json!(url)));
    titles.extend(extra.iter().map(|(input, _, _)| input.clone()));

    let script = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../tests/link_routing_permission_title_differential.mjs");
    let mut child = Command::new("node")
        .arg(script)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .expect("start Node 24 for the reference batch");
    let sent = serde_json::to_writer(child.stdin.take().unwrap(), &json!({"urls":urls,"titles":titles}));
    let output = child.wait_with_output().unwrap();
    assert!(output.status.success(), "reference batch failed: {}", output.status);
    sent.expect("send every row to the reference batch");
    let results: Value = serde_json::from_slice(&output.stdout).unwrap();
    for (field, count) in [
        ("go", urls.len()),
        ("web", urls.len()),
        ("webTitles", titles.len()),
        ("harmonyTitles", titles.len()),
    ] {
        assert_eq!(results[field].as_array().unwrap().len(), count, "{field}");
    }
    for (i, url) in urls.iter().enumerate() {
        let actual = link(url.as_str().unwrap());
        let go = &results["go"][i];
        let web = &results["web"][i];
        if i < common_urls {
            assert_eq!(&actual, go, "Go row {i}: {url}");
            assert_eq!(&actual, web, "Web row {i}: {url}");
        } else {
            assert_eq!(json!([actual, go, web]), json!(edges[i - common_urls].1), "probe {url}");
        }
    }
    for (i, input) in titles.iter().enumerate() {
        let actual = title(input);
        assert_eq!(actual, results["webTitles"][i], "Web row {i}: {input}");
        let harmony = &results["harmonyTitles"][i];
        if i < common_titles {
            assert_eq!(&actual, harmony, "HarmonyOS row {i}: {input}");
        } else {
            let (_, shared, local) = &extra[i - common_titles];
            assert_eq!((&actual, harmony), (shared, local), "probe {input}");
        }
    }
    let differences = edges.iter().filter(|(_, [_, g, w])| g != w).count();
    println!(
        "URLs: {common_urls} equal across Rust/Go/Web; {differences} Go/Web differences; {} stricter Rust refusals",
        edges.len() - differences
    );
    println!(
        "Titles: {common_titles} equal across Rust/Web/HarmonyOS; {} extra HarmonyOS matches, Rust = Web",
        extra.len()
    );
}
