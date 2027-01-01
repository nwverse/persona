//! Replay the hub's writer and native page contract without passing fixture names,
//! expected fields or profile aliases to the projection. The matrices also run offline.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::deep_links::{Input, project, project_json};
use serde_json::{Value, json};

const CASES: &str = include_str!("../../../../../spec/fixtures/deep-links/cases.json");
const MANIFEST: &str = include_str!("../../../tests/deep_links_manifest.json");
const SUITES: [(&str, usize); 3] = [("build", 28), ("links", 4), ("parse", 78)];
const HOME: &str = "https://hub.example.com";

fn run(request: &Value) -> Value {
    let raw = project_json(&request.to_string()).unwrap_or_else(|e| panic!("{e}: {request}"));
    serde_json::from_str(&raw).unwrap()
}

fn fixture_request(doc: &Value, op: &str, case: &Value) -> Value {
    match op {
        "build" => json!({"operation":op,"page":case["page"]}),
        "links" => json!({"operation":op,"page":case["page"],"base":case["base"]}),
        "parse" => {
            let hubs: Vec<_> = case["hubs"]
                .as_array()
                .unwrap()
                .iter()
                .map(|id| doc["hubs"].get(id.as_str().unwrap()).unwrap())
                .collect();
            json!({"operation":op,"url":case["url"],"hubs":hubs})
        }
        _ => unreachable!(),
    }
}

fn manifest_matches(doc: &Value, manifest: &Value) -> bool {
    doc["version"] == 1
        && manifest.as_object().unwrap().len() == SUITES.len()
        && SUITES.iter().all(|&(op, count)| {
            let names = manifest[op].as_array().unwrap();
            names.len() == count
                && names.iter().map(|n| n.as_str().unwrap()).collect::<BTreeSet<_>>().len() == count
                && doc[op].as_array().unwrap().iter().map(|c| &c["name"]).eq(names)
        })
}

#[test]
fn exact_manifest_and_complete_results() {
    let doc: Value = serde_json::from_str(CASES).unwrap();
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    assert!(manifest_matches(&doc, &manifest));
    let mut routes = 0;
    for (op, count) in SUITES {
        let mut changed = manifest.clone();
        changed[op].as_array_mut().unwrap().swap(0, 1);
        assert!(!manifest_matches(&doc, &changed));
        let mut matched = 0;
        for case in doc[op].as_array().unwrap() {
            let name = &case["name"];
            let mut input = fixture_request(&doc, op, case);
            let mut expected = match op {
                "build" => json!({"path":case["path"]}),
                "links" => json!({"web":case["web"],"app":case["app"]}),
                _ => json!({"page":case.get("page").unwrap()}),
            };
            if let Some(reason) = case.get("reason") {
                assert!(expected["page"].is_null());
                expected["reason"] = reason.clone();
            }
            let actual = run(&input);
            assert_eq!(actual, expected, "{op}/{name}");
            let mut wrong = expected.clone();
            let key = wrong.as_object().unwrap().keys().next().unwrap().clone();
            wrong.as_object_mut().unwrap().remove(&key);
            assert_ne!(actual, wrong, "{name}: missing field");
            // Like desktop/test/urls.test.ts, exercise the optional route separately.
            if case.get("route").is_some() || case.get("reason").is_some() {
                input["desktop"] = json!(true);
                if let Some(route) = case.get("route") {
                    expected["route"] = route.clone();
                    routes += 1;
                }
                assert_eq!(run(&input), expected, "Desktop {name}");
            }
            matched += 1;
        }
        assert_eq!(matched, count);
        println!("deep-links {op}: {matched}/{count}");
    }
    assert_eq!(routes, 14);
}

#[test]
fn malformed_requests_fail_without_returning_or_echoing_a_url() {
    for bad in [
        json!(null),
        json!({}),
        json!([]),
        json!(["parse", "x", []]),
        json!({"operation":"parse","url":"x"}),
        json!({"operation":"parse","url":1,"hubs":[]}),
        json!({"operation":"parse","url":"x","hubs":[["h",[]]]}),
        json!({"operation":"parse","url":"x","hubs":[{"id":"h","addresses":[5]}]}),
        json!({"operation":"parse","url":"x","hubs":[{"id":" ","addresses":[]}]}),
        json!({"operation":"parse","url":"x","hubs":[{"id":"h","addresses":[]},{"id":"h","addresses":[]}]}),
        json!({"operation":"parse","url":"x","hubs":[],"route":"/"}),
        json!({"operation":"parse","url":"x","hubs":[],"desktop":1}),
        json!({"operation":"parse","url":"x","hubs":[],"page":null}),
        json!({"operation":"action","url":"x","hubs":[]}),
        json!({"operation":"build","page":["todo","id"]}),
        json!({"operation":"build","page":{"page":"unknown"}}),
        json!({"operation":"build","page":{"page":"persona","token":"value"}}),
        json!({"operation":"build","page":{"page":"todo","id":" "}}),
        json!({"operation":"build","page":{"page":"session","machine":"m"}}),
        json!({"operation":"build","page":{"page":"session","machine":"m","session":"s","view":"term"}}),
        json!({"operation":"build","page":{"page":"extension","extension":"x","ui":".."}}),
        json!({"operation":"build","page":{"page":"settings","tab":false}}),
        json!({"operation":"build","page":{"page":"inbox"},"path":"/forged"}),
        json!({"operation":"links","page":{"page":"agents"}}),
        json!({"operation":"links","base":"https://user@hub.example.com","page":{"page":"agents"}}),
        json!({"operation":"links","base":"https://hub.example.com/?token=private","page":{"page":"agents"}}),
    ] {
        assert!(project_json(&bad.to_string()).is_err(), "accepted {bad}");
        if let Ok(input) = serde_json::from_value::<Input>(bad.clone()) {
            assert!(project(&input).is_err(), "accepted object {bad}");
        }
    }
    for raw in [
        "",
        "bad",
        r#"{"operation":"parse","url":"private","url":"x","hubs":[]}"#,
        r#"{"operation":"build","page":{"page":"todo","id":"private","id":"x"}}"#,
    ] {
        assert_eq!(project_json(raw).unwrap_err(), "deep_links: invalid input");
    }
}

// Independent byte expectations for PathEscape, QueryEscape and URLSearchParams.
const VALUES: [(&str, &str, &str, &str); 11] = [
    ("plain", "plain", "plain", "plain"),
    (" ", "%20", "+", "+"),
    ("+", "+", "%2B", "%2B"),
    ("/", "%2F", "%2F", "%2F"),
    ("%2F", "%252F", "%252F", "%252F"),
    ("%", "%25", "%25", "%25"),
    ("~*", "~%2A", "~%2A", "%7E*"),
    ("#?;,", "%23%3F%3B%2C", "%23%3F%3B%2C", "%23%3F%3B%2C"),
    ("$&=:@", "$&=:@", "%24%26%3D%3A%40", "%24%26%3D%3A%40"),
    ("!()'", "%21%28%29%27", "%21%28%29%27", "%21%28%29%27"),
    ("🧭", "%F0%9F%A7%AD", "%F0%9F%A7%AD", "%F0%9F%A7%AD"),
];

fn parse(url: &str) -> Value {
    json!({"operation":"parse","url":url,"desktop":true,"hubs":[{"id":"home","addresses":[HOME]}]})
}

fn writers() -> Vec<(Value, Value)> {
    let mut cases = Vec::new();
    for (s, segment, query, _) in VALUES {
        for bits in 0..8 {
            let mut page = json!({"page":"conversation","id":format!("x{s}y")});
            let mut fields = Vec::new();
            for (i, key) in ["machine", "manager", "at"].iter().enumerate() {
                page[key] = if bits & (1 << i) == 0 {
                    json!("")
                } else {
                    fields.push(format!("{key}=x{query}y"));
                    json!(format!("x{s}y"))
                };
            }
            let mut path = format!("/persona/x{segment}y");
            if !fields.is_empty() {
                path.push('?');
                path.push_str(&fields.join("&"));
            }
            cases.push((json!({"operation":"build","page":page}), json!({"path":path})));
            for base in ["", HOME, "http://proxy.example.org/path///"] {
                let web = if base.is_empty() {
                    String::new()
                } else {
                    format!("{}{path}", base.trim_end_matches('/'))
                };
                cases.push((
                    json!({"operation":"links","base":base,"page":page}),
                    json!({"web":web,"app":format!("persona://open{path}")}),
                ));
            }
        }
        for (tab, key) in [
            ("models", "purpose"),
            ("channels", "channel"),
            ("connectors", "connector"),
            ("extensions", "extension"),
            ("sources", ""),
            ("integrations", ""),
            ("hub", ""),
            ("unknown", ""),
        ] {
            let mut path = format!("/settings?tab={tab}");
            if !key.is_empty() {
                path.push_str(&format!("&{key}=a{query}"));
            }
            cases.push((
                json!({"operation":"build","page":{"page":"settings","tab":tab,"item":format!("a{s}")}}),
                json!({"path":path}),
            ));
        }
    }
    cases
}

fn carried(path: &str) -> String {
    // Encode the outer layer only. The embedded form and percent escapes must survive intact.
    let mut value = String::from("persona://open?route=");
    for b in path.bytes() {
        value.push_str(&format!("%{b:02X}"));
    }
    value
}

fn readers() -> Vec<(Value, Value)> {
    let mut cases = Vec::new();
    for (s, segment, query, form) in VALUES {
        for other in ["token", "hubs", "import", "add", "other", "text"] {
            for view in ["term", "chat", "invalid", ""] {
                let mut page =
                    json!({"page":"session", "machine":"m+1", "session":format!("x{s}y"), "at":format!("a{s}")});
                if matches!(view, "chat" | "term") {
                    page["view"] = json!(view);
                }
                let path = format!("/s/m+1/x{segment}y?{other}=drop&at=a{query}&view={view}&at=second&unknown=end");
                let v = if view.is_empty() {
                    String::new()
                } else {
                    format!("&view={view}")
                };
                let route = format!("/s/m+1/x{segment}y?at=a{form}{v}&at=second");
                for url in [format!("PERSONA://Open{path}"), carried(&path)] {
                    cases.push((parse(&url), json!({"page":page,"route":route})));
                }
                page["hub"] = json!("home");
                cases.push((
                    parse(&format!("{HOME}{path}&hub=elsewhere#ignored")),
                    json!({"page":page}),
                ));
            }
        }
        for (tab, key) in [
            ("models", "purpose"),
            ("channels", "channel"),
            ("connectors", "connector"),
            ("extensions", "extension"),
            ("sources", "state"),
            ("integrations", "integration"),
        ] {
            let url = format!("persona://open/settings?{key}=x{query}&hub=home&token=drop&tab={tab}&manager=team");
            let prefix = if key == "integration" {
                String::new()
            } else {
                format!("{key}=x{form}&")
            };
            cases.push((
                parse(&url),
                json!({"page":{"page":"settings","tab":tab,"item":format!("x{s}"),"manager":"team","hub":"home"},
                "route":format!("/settings?{prefix}tab={tab}&manager=team")}),
            ));
        }
    }
    cases
}

#[test]
fn bounded_encoding_order_and_filtering_matrix() {
    let (writes, reads) = (writers(), readers());
    assert_eq!((writes.len(), reads.len()), (440, 858));
    for (input, expected) in writes.into_iter().chain(reads) {
        assert_eq!(run(&input), expected, "{input}");
    }
}

fn hostile_segments() -> Vec<String> {
    let mut segments = Vec::new();
    for segment in ["..", "..%2Foutside", "%5C..%5Coutside", "%00", "%C0%AF", "%FF"] {
        let mut layer = segment.to_owned();
        for _ in 0..=8 {
            segments.push(layer.clone());
            layer = layer.replace('%', "%25").replace('.', "%2E");
        }
    }
    segments
}

#[test]
fn bounded_refusals_never_supply_a_page_or_route() {
    let mut cases = Vec::new();
    for layer in hostile_segments() {
        for raw in [format!("/{layer}/todos/x"), format!("/kb/docs/{layer}")] {
            cases.push(parse(&format!("persona://open{raw}")));
            cases.push(parse(&carried(&raw)));
            cases.push(parse(&format!("{HOME}{raw}")));
        }
    }
    assert_eq!(cases.len(), 324);
    for path in [
        "//other.example.net",
        "/%2Fother.example.net",
        "/%252Foutside",
        "/todos/.",
        "/s/m/%ZZ",
        "/s/m/%",
        "/s/m/%a",
        "/s/m/a\\b",
        "/s/m/\tfoo",
        "/s/m/x\u{7f}",
        "/s/m/x%0D",
        "/s/m/x?at=%00",
        "/todos/%C2%80",
    ] {
        for prefix in ["persona://open", HOME] {
            cases.push(parse(&format!("{prefix}{path}")));
        }
        cases.push(parse(&carried(path)));
        cases.push(parse(&format!("{}&hub=home", carried(path))));
    }
    for scheme in ["https", "http", "persona"] {
        for user in ["", "x", "x:p", "x%40y"] {
            for host in ["open", "hub.example.com", "other.example.org"] {
                cases.push(parse(&format!("{scheme}://{user}@{host}/inbox")));
            }
        }
    }
    for scheme in ["javascript", "data", "file", "VBSCRIPT"] {
        cases.push(parse(&format!("{scheme}://hub.example.com/agents")));
        cases.push(parse(&carried(&format!("{scheme}://hub.example.com/agents"))));
    }
    for port in ["", "0", "80", "443", "8080", "99999", "abc"] {
        cases.push(parse(&format!("persona://open:{port}/inbox")));
    }
    for url in [
        "persona:open/todos",
        "persona://open?route=",
        "persona://open?route=%2Fa&route=%2Fb",
        "persona://open?machine=..&session=s",
        "persona://open?machine=m&session=a%2Fb",
        "persona://open/todos?hub=&hub=home",
        "persona://open?route=%252Fs%252Fm%252Fs",
        "https://hub.example.com:+443/todos",
        "https://[not-ip]:443/todos",
    ] {
        cases.push(parse(url));
    }
    for input in &cases {
        assert_eq!(run(input), json!({"page":null,"reason":"unsafe"}), "{input}");
    }
    assert_eq!(cases.len(), 436);
}

#[test]
fn bounded_paired_order_ports_and_path_boundaries() {
    let mut checked = 0;
    for reverse in [false, true] {
        for root in [false, true] {
            for (scheme, port, same) in [
                ("http", "", false),
                ("http", ":443", true),
                ("HTTPS", "", true),
                ("https", ":443", true),
                ("https", ":8443", false),
                ("https", ":80", false),
            ] {
                for (path, owner) in [
                    ("/p/todos", "p"),
                    ("/p/deeper/todos", "d"),
                    ("/p", "p"),
                    ("/p2/todos", ""),
                    ("/P/todos", ""),
                    ("/todos", ""),
                    ("/p%2Ftodos", ""),
                ] {
                    let mut hubs = vec![
                        json!({"id":"p","addresses":["https://hub.example.com/p/"]}),
                        json!({"id":"d","addresses":["https://hub.example.com/p/deeper"]}),
                        json!({"id":"tie","addresses":["https://hub.example.com/p"]}),
                    ];
                    if root {
                        hubs.push(json!({"id":"root","addresses":[HOME]}));
                    }
                    if reverse {
                        hubs.reverse();
                    }
                    let url = format!("{scheme}://HUB.example.com{port}{path}?hub=not-paired");
                    let input = json!({"operation":"parse","url":url,"hubs":hubs,"desktop":true});
                    let expected = if !same || (!root && owner.is_empty()) {
                        json!({"page":null,"reason":"external"})
                    } else if owner.is_empty() && path != "/todos" {
                        json!({"page":null,"reason":"not-a-page"})
                    } else {
                        let id = match owner {
                            "p" if reverse => "tie",
                            "" => "root",
                            _ => owner,
                        };
                        json!({"page":{"page":if path == "/p" {"persona"} else {"todos"},"hub":id}})
                    };
                    assert_eq!(run(&input), expected, "{input}");
                    checked += 1;
                }
            }
        }
    }
    assert_eq!(checked, 168);
    for url in [
        "persona://task/t?hub=other",
        "persona://open/todos/x?hub=other",
        "https://hub.example.com.example.org/todos",
        "other://open/inbox",
    ] {
        assert_eq!(run(&parse(url)), json!({"page":null,"reason":"external"}));
    }
    let mut input = parse("https://[2001:DB8::1]:18661/todos");
    input["hubs"][0]["addresses"] = json!(["bad://skip", "https://x@y", "[2001:db8::1]:18661"]);
    assert_eq!(run(&input), json!({"page":{"page":"todos","hub":"home"}}));
}

#[test]
fn only_a_page_can_request_a_paired_hub() {
    for host in ["browser-login", "pair", "link", "ask", "file"] {
        for hub in ["", "home", "other"] {
            let url = format!("persona://{host}?hub={hub}&request=one");
            assert_eq!(run(&parse(&url)), json!({"page":null,"reason":"not-a-page"}), "{url}");
        }
    }
    assert_eq!(
        run(&parse("persona://open/admin?hub=other")),
        json!({"page":null,"reason":"not-a-page"})
    );
    assert_eq!(
        run(&parse("persona://open/todos?hub=home&hub=other")),
        json!({"page":null,"reason":"unsafe"})
    );
    for host in ["münchen.example.net", "my_service.example.net"] {
        for user in ["", "user@"] {
            let mut request = parse(&format!("https://{user}{host}/todos"));
            let expected = json!({"page":null,"reason":if user.is_empty() { "external" } else { "unsafe" }});
            assert_eq!(run(&request), expected);
            // Never convert a non-native hostname to a trusted paired identity.
            request["hubs"][0]["addresses"] = json!([format!("https://{host}")]);
            assert_eq!(run(&request), expected);
        }
    }
}

#[test]
fn bounded_desktop_prefill_is_not_page_state() {
    for (path, carries) in [
        ("/persona", true),
        ("/persona/new", true),
        ("/persona/a%20b", true),
        ("/persona/a%252Fb", false),
        ("/persona/", false),
        ("/settings", false),
        ("/inbox/item", false),
    ] {
        for size in [8191, 8192, 8193] {
            let text = "x".repeat(size);
            let raw = format!("{path}?text={text}&text=next&add=1");
            let route = if !carries {
                path.to_owned()
            } else if size <= 8192 {
                format!("{path}?text={text}")
            } else {
                format!("{path}?text=next")
            };
            for url in [format!("persona://open{raw}"), carried(&raw)] {
                let result = run(&parse(&url));
                assert_eq!(result["route"], route);
                assert!(result["page"].get("text").is_none());
            }
        }
    }
    let live = parse("persona://open?machine=studio%20mac&session=s%2B1&at=x&token=none");
    assert_eq!(
        run(&live),
        json!({"page":{"page":"session","machine":"studio mac","session":"s+1"},"route":"/s/studio%20mac/s%2B1?at=x"})
    );
    let nested = parse("persona://open?route=%2Ftodos%3Fid%3Dx%23drop&hub=home");
    assert_eq!(run(&nested), json!({"page":{"page":"todo","id":"x","hub":"home"}}));
}

#[test]
#[ignore = "requires Go, Node 24 and the Web client's locked dependencies; see native/app-core/README.md"]
fn differential_against_go_web_and_desktop() {
    let doc: Value = serde_json::from_str(CASES).unwrap();
    let suite = |op| {
        doc[op]
            .as_array()
            .unwrap()
            .iter()
            .map(|case| fixture_request(&doc, op, case))
            .collect::<Vec<_>>()
    };
    let mut writes = suite("build");
    writes.extend(suite("links"));
    writes.extend(writers().into_iter().map(|(input, _)| input));
    for ch in 0..=127u8 {
        let value = format!("a{}b", char::from(ch));
        writes.push(json!({"operation":"build","page":{"page":"conversation","id":value,"at":value}}));
    }
    let mut reads = suite("parse");
    reads.extend(readers().into_iter().map(|(input, _)| input));
    for url in [
        "persona://open/persona/a%2Fb?text=x",
        "persona://open/persona/a%252Fb?text=x",
        "persona://open/inbox/x?manager=one&manager=two&hubs=drop",
        "persona://open/persona?text=x%0Ay&text=z",
        "persona://open?machine=studio%20mac&session=s%2B1&at=x",
        "persona://open/todos?view=calendar&mode=week&date=2026-01-01",
        "persona://open/settings?tab=sent",
        "persona://open/settings?tab=plugins&plugin=x",
        "persona://open/todos/x#ignored",
        "persona://open/persona/🧭?text=~*",
        "persona://open/j/older",
        "persona://open/agents?%74oken=x&work=a%2Bb",
    ] {
        reads.push(parse(url));
    }
    for input in &mut reads {
        input["desktop"] = json!(true);
    }
    // Desktop checks confinement at the root; native also rejects dot components
    // *within* the root. Compare the direct and wrapped root attacks to Desktop.
    let mut refusals = Vec::new();
    for segment in hostile_segments() {
        let raw = format!("/{segment}/todos/x");
        refusals.push(parse(&format!("persona://open{raw}")));
        refusals.push(parse(&carried(&raw)));
    }
    for url in [
        "persona://open:8080/todos",
        "persona://user@open/agents",
        "persona://open//outside.example.org",
        "persona://open/%",
        "persona://open?route=javascript%3Afoo",
        "persona://open?route=%2F%2Foutside.example.org",
    ] {
        refusals.push(parse(url));
    }
    assert_eq!((writes.len(), reads.len(), refusals.len()), (600, 948, 114));
    let mut child = Command::new("node")
        .env("VITEST", "true")
        .args([
            "--no-experimental-webstorage",
            "../../tests/deep_links_differential.mjs",
        ])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    serde_json::to_writer(
        child.stdin.take().unwrap(),
        &json!({"writes":writes,"reads":reads,"refusals":refusals}),
    )
    .unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(
        output.status.success(),
        "link reference runners failed: {}",
        output.status
    );
    let reference: Value = serde_json::from_slice(&output.stdout).unwrap();
    let schemes = reference["schemes"].as_array().unwrap();
    assert_eq!(schemes.len(), 2);
    for case in schemes {
        let expected = &case["result"];
        assert_eq!(
            expected,
            &json!({"page":{"page":"conversation","id":"older"},"route":"/j/older"})
        );
        assert_eq!(run(&parse(case["url"].as_str().unwrap())), *expected);
    }
    println!(
        "Web and Desktop app schemes: {}/{} matched",
        schemes.len(),
        schemes.len()
    );
    for (source, inputs) in [("go", &writes), ("web", &reads), ("desktop", &refusals)] {
        let expected = reference[source].as_array().unwrap();
        assert_eq!(inputs.len(), expected.len());
        for (request, row) in inputs.iter().zip(expected) {
            let mut got = run(request);
            if source == "web" {
                // Neither JS reader returns the native reason code. It is pinned in the Rust suite.
                got.as_object_mut().unwrap().remove("reason");
            } else if source == "desktop" {
                assert_eq!(got, json!({"page":null,"reason":"unsafe"}));
                got = got["route"].clone();
            }
            assert_eq!(got, *row, "{source}: {request}");
        }
        println!("{source}: {}/{} matched", inputs.len(), inputs.len());
    }
}
