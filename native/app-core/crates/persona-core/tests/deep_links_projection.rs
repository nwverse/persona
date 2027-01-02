//! Replay the hub's writer and native page contract without passing fixture names,
//! expected fields or profile aliases to the projection. The matrices also run offline.

use std::collections::BTreeSet;
use std::process::{Command, Stdio};

use persona_core::deep_links::{Input, project, project_json};
use serde_json::{Value, json};

const CASES: &str = include_str!("../../../../../spec/fixtures/deep-links/cases.json");
const MANIFEST: &str = include_str!("../../../tests/deep_links_manifest.json");
const OWNERS: &str = include_str!("../../../../../spec/fixtures/deep-links/owner-paths.json");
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

#[test]
fn review_unknown_knowledge_kind_cannot_build_a_non_page() {
    for kind in ["not-a-kind", "Docs", "docs/entry", "docs@work", "empty "] {
        for page in [
            json!({"page":"knowledge","kind":kind}),
            json!({"page":"knowledge-entry","kind":kind,"id":"x"}),
        ] {
            for request in [
                json!({"operation":"build","page":page}),
                json!({"operation":"links","base":HOME,"page":page}),
            ] {
                // The typed decoder retains new wire values; both writers must reject a non-page.
                let input: Input = serde_json::from_value(request.clone()).unwrap();
                assert!(project(&input).is_err(), "built {request}");
                assert_eq!(
                    project_json(&request.to_string()).unwrap_err(),
                    "deep_links: invalid knowledge kind"
                );
            }
        }
    }
}

#[test]
fn review_settings_tabs_distinguish_integration_and_unknown_query_values() {
    for (tab, canonical) in [
        ("plugins", "extensions"),
        ("channels", "channels"),
        ("sent", "connectors"),
        ("general", "general"),
        ("future", ""),
    ] {
        let url = format!("persona://open/settings?tab={tab}&manager=&manager=a&manager=a&manager=b&manager=c");
        let mut page = json!({"page":"settings","manager":"a"});
        if !canonical.is_empty() {
            page["tab"] = json!(canonical);
        }
        if matches!(canonical, "extensions" | "channels" | "connectors") {
            page["otherManager"] = json!("b");
        }
        if tab == "sent" {
            page["item"] = json!("-sent");
        }
        assert_eq!(run(&parse(&url))["page"], page, "{tab}");
    }
}

fn owner_paths() -> Vec<(Value, Value)> {
    let doc: Value = serde_json::from_str(OWNERS).unwrap();
    assert_eq!(doc["version"], 1);
    let rows = doc["parse"].as_array().unwrap();
    assert_eq!(rows.len(), 12);
    rows.iter()
        .map(|case| {
            let input = json!({"operation":"parse","url":case["url"],"hubs":[]});
            let mut expected = json!({"page":case.get("page").unwrap()});
            if let Some(reason) = case.get("reason") {
                expected["reason"] = reason.clone();
            }
            (input, expected)
        })
        .collect()
}

#[test]
fn review_settings_path_owners_match_web() {
    for (input, expected) in owner_paths() {
        assert_eq!(run(&input), expected, "{input}");
    }
}

const KINDS: [&str; 8] = [
    "projects",
    "topics",
    "chats",
    "people",
    "docs",
    "meetings",
    "events",
    "recordings",
];
const TABS: [(&str, &str); 21] = [
    ("general", ""),
    ("appearance", ""),
    ("messaging", ""),
    ("persona", ""),
    ("prompts", ""),
    ("notifications", ""),
    ("models", "purpose"),
    ("agents", ""),
    ("integrations", "integration"),
    ("channels", "channel"),
    ("connectors", "connector"),
    ("sources", "state"),
    ("extensions", "extension"),
    ("shortcuts", ""),
    ("advanced", ""),
    ("devices", ""),
    ("hub", ""),
    ("managers", ""),
    ("knowledge", ""),
    ("avatar", ""),
    ("labs", ""),
];

type Checks = Vec<(Value, Value)>;

fn vocabulary() -> (Checks, Checks) {
    let mut writes = Vec::new();
    let mut reads = Vec::new();
    let mut check = |page: Value, path: String, expected: Value| {
        writes.push((json!({"operation":"build","page":page}), json!({"path":path})));
        writes.push((
            json!({"operation":"links","page":page,"base":HOME}),
            json!({"web":format!("{HOME}{path}"),"app":format!("persona://open{path}")}),
        ));
        for url in [format!("persona://open{path}"), carried(&path)] {
            reads.push((
                json!({"operation":"parse","url":url,"hubs":[]}),
                json!({"page":expected}),
            ));
        }
    };
    check(
        json!({"page":"knowledge","kind":""}),
        "/kb".to_owned(),
        json!({"page":"knowledge"}),
    );
    for kind in KINDS {
        let page = json!({"page":"knowledge","kind":kind});
        check(page.clone(), format!("/kb/{kind}"), page);
        for (raw, segment, _, _) in VALUES {
            let page = json!({"page":"knowledge-entry","kind":kind,"id":format!("x{raw}y")});
            check(page.clone(), format!("/kb/{kind}/x{segment}y"), page);
        }
    }
    for (tab, key) in TABS
        .into_iter()
        .chain([("", ""), ("future", ""), ("sent", ""), ("plugins", "")])
    {
        for item in ["", "a /+"] {
            let mut path = "/settings".to_owned();
            let mut expected = json!({"page":"settings"});
            if !tab.is_empty() {
                path.push_str(&format!("?tab={tab}"));
            }
            match tab {
                "" | "future" => (),
                "plugins" => expected["tab"] = json!("extensions"),
                "sent" => expected = json!({"page":"settings","tab":"connectors","item":"-sent"}),
                _ => expected["tab"] = json!(tab),
            }
            if !item.is_empty() && matches!(key, "purpose" | "channel" | "connector" | "extension") {
                path.push_str(&format!("&{key}=a+%2F%2B"));
                expected["item"] = json!(item);
            }
            check(json!({"page":"settings","tab":tab,"item":item}), path, expected);
        }
    }
    (writes, reads)
}

fn owned_settings() -> Checks {
    let mut cases = Vec::new();
    for tab in ["channels", "connectors", "extensions", "integrations", "sources"] {
        for (suffix, owner) in [("", ""), ("@", ""), ("@work", "work"), ("%40a%40b", "a@b")] {
            for (tail, decoded, slot) in [
                ("", "", None),
                ("/item", "item", Some(0)),
                ("/item@other", "item@other", None),
                ("/-market/m/item", "-market/m/item", Some(2)),
                ("/-channels/c", "-channels/c", Some(1)),
                ("/-sent", "-sent", Some(0)),
                ("/-internal", "-internal", None),
                ("/item%2Fui//x/", "item/ui//x", Some(0)),
                ("/-sources/a%2Fb", "-sources/a/b", Some(0)),
            ] {
                for (query, first, second) in [
                    ("", owner, ""),
                    ("?manager=q&manager=q", "q", owner),
                    ("?manager=&manager=q&manager=r", "q", "r"),
                ] {
                    let path = format!("/settings/{tab}{suffix}{tail}{query}");
                    let mut page = json!({"page":"settings","tab":tab});
                    // Older push URLs are canonicalized by the native reader, but
                    // the Web router first exposes the legacy tab, then redirects it.
                    if tab == "extensions" && suffix.is_empty() && tail == "/-market/m/item" {
                        page["tab"] = json!("integrations");
                    }
                    if !first.is_empty() {
                        page["manager"] = json!(first);
                    }
                    if !second.is_empty() {
                        page["otherManager"] = json!(second);
                    }
                    if !decoded.is_empty() {
                        let mut item = decoded.to_owned();
                        if tab == "sources" {
                            if tail.ends_with('/') {
                                item.push('/');
                            }
                        } else if let Some(index) = slot {
                            if tab == "integrations" && decoded == "-sources/a/b" {
                                item = "-sources/a%2Fb".to_owned();
                            }
                            if !owner.is_empty() {
                                let mut parts: Vec<_> = item.split('/').map(str::to_owned).collect();
                                parts[index].push_str(&format!("@{owner}"));
                                item = parts.join("/");
                            }
                        }
                        page["item"] = json!(item);
                    }
                    for url in [
                        format!("persona://open{path}"),
                        format!("persona:/{path}"),
                        carried(&path),
                    ] {
                        cases.push((json!({"operation":"parse","url":url,"hubs":[]}), json!({"page":page})));
                    }
                    page["hub"] = json!("home");
                    cases.push((parse(&format!("{HOME}{path}")), json!({"page":page})));
                }
            }
        }
    }
    cases
}

#[test]
fn bounded_vocabulary_roundtrips_and_path_owner_precedence() {
    let (writes, reads) = vocabulary();
    let owners = owned_settings();
    assert_eq!((writes.len(), reads.len(), owners.len()), (294, 294, 2160));
    for (input, expected) in writes.into_iter().chain(reads).chain(owners) {
        assert_eq!(run(&input), expected, "{input}");
    }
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
    let (more_writes, more_reads) = vocabulary();
    writes.extend(more_writes.into_iter().map(|(input, _)| input));
    for (mut input, _) in more_reads.into_iter().chain(owned_settings()).chain(owner_paths()) {
        input["desktop"] = json!(true);
        reads.push(input);
    }
    for path in [
        "settings?tab=plugins&manager=&manager=a&manager=a&manager=b&manager=c",
        "settings?tab=future&manager=a&manager=b",
        "settings/extensions/-market/catalog/tools",
        "settings/integrations@work/-sources:in@other/a%252Fb//",
        "settings/sources@work?state=a%2Fb",
        "settings/channels@work?channel=item",
        "settings/connectors@work/item@",
        "settings/plugins/item",
        "settings/@work/item",
        "settings//connectors@work",
        "settings/general@work",
        "settings/sent/extra",
        "settings/connectors%2540work",
        "settings/extensions?extension=&plugin=x",
        "settings/extensions?plugin=x",
        "settings/sources@work/%20",
        "settings/connectors@work/m%2Fn%20%20/ui/%20",
        "settings/integrations@work/-sources/🧭%2F%25",
        "settings/integrations@work/-sources%3Arules%40other/a%2Fb/",
        "settings/integrations@work/-channels/%40home",
        "settings/extensions@work/-market/catalog/item@home",
        "settings/sources@work/a//x///",
    ] {
        reads.push(parse(&format!("persona://open/{path}")));
    }
    // Go accepts any segment. Test the boundary explicitly: the Go-written path for an
    // unknown kind is not a Web page, so a typed native writer must not issue that link.
    let mut invalid = Vec::new();
    for kind in ["not-a-kind", "Docs", "docs/entry", "docs@work", "empty "] {
        for page in [
            json!({"page":"knowledge","kind":kind}),
            json!({"page":"knowledge-entry","kind":kind,"id":"x"}),
        ] {
            invalid.push(json!({"operation":"links","base":HOME,"page":page}));
        }
    }
    assert_eq!((writes.len(), reads.len(), invalid.len()), (894, 3436, 10));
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
        &json!({"writes":writes,"reads":reads,"refusals":refusals,"invalid":invalid}),
    )
    .unwrap();
    let output = child.wait_with_output().unwrap();
    assert!(
        output.status.success(),
        "link reference runners failed: {}",
        output.status
    );
    let reference: Value = serde_json::from_slice(&output.stdout).unwrap();
    assert_eq!(reference["kinds"], json!(KINDS));
    let tabs: Value = TABS
        .iter()
        .map(|&(tab, key)| (tab.to_owned(), json!((!key.is_empty()).then_some(key))))
        .collect();
    assert_eq!(reference["tabs"], tabs);
    assert_eq!(reference["marketAliases"], 13); // 3 owner queries x 4 routes plus an old push
    let unknown = reference["invalid"].as_array().unwrap();
    assert_eq!(unknown.len(), invalid.len());
    for (request, row) in invalid.iter().zip(unknown) {
        assert!(project_json(&request.to_string()).is_err());
        let url = row["app"].as_str().unwrap();
        assert!(url.starts_with("persona://open/kb/"));
        assert_eq!(row.get("page"), Some(&Value::Null));
        assert_eq!(run(&parse(url))["reason"], "not-a-page");
    }
    println!(
        "unknown kinds: {}/{} Go links refused by both readers",
        invalid.len(),
        unknown.len()
    );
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
