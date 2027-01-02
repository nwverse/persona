//! Ordered official snapshots and bounded invariants for the three host-only readers.

use std::collections::HashSet;

use persona_core::{REPLAY_LIMIT, persona_cards, plan_continuation, preview_handoff};
use serde_json::{Value, json};

type Reader = fn(&str) -> Result<String, &'static str>;
const PREVIEW: Reader = preview_handoff::project_json;
const PLANS: Reader = plan_continuation::project_json;
const CARDS: Reader = persona_cards::project_json;

fn project(read: Reader, input: &Value) -> Value {
    serde_json::from_str(&read(&input.to_string()).unwrap()).unwrap()
}

#[test]
fn malformed_records_are_not_empty_successes_or_permission_to_navigate() {
    for (kind, read, valid) in [
        (
            "preview_handoff",
            PREVIEW,
            json!({"kind":"page","url":"https://example.org/🌿","allow_private":false}),
        ),
        (
            "plan_continuation",
            PLANS,
            json!({"conversation":"c","plans":[],"todos":[]}),
        ),
        ("persona_cards", CARDS, json!({"sessions":[],"interactions":[]})),
    ] {
        let raw = valid.to_string();
        let padded = format!("{raw}{}", " ".repeat(REPLAY_LIMIT - raw.len()));
        assert_eq!(read(&padded).unwrap(), read(&raw).unwrap());
        for bad in [
            "",
            "[",
            "[]",
            "null",
            "{}",
            "{}{}",
            &format!("{raw}x"),
            &format!("{padded} "),
        ] {
            assert!(read(bad).unwrap_err().starts_with(kind));
        }
        for key in valid.as_object().unwrap().keys() {
            let mut missing = valid.clone();
            missing.as_object_mut().unwrap().remove(key);
            assert!(read(&missing.to_string()).is_err(), "{kind} missing {key}");
            let duplicate = format!(r#"{{"{key}":{},{}"#, valid[key], &raw[1..]);
            assert!(read(&duplicate).is_err(), "{kind} duplicate {key}");
        }
        let mut injected = valid;
        injected["expected"] = json!({});
        assert!(read(&injected.to_string()).is_err());
    }
    for bad in [
        json!({"kind":"future","url":"https://okta.com","allow_private":true}),
        json!({"kind":"blocked","url":"x:","allow_private":false}),
        json!({"kind":"page","url":"https://okta.com","allow_private":"true"}),
        json!({"kind":"page","url":"https://okta.com","origin":"x:","allow_private":true}),
    ] {
        assert!(PREVIEW(&bad.to_string()).is_err());
    }
    for bad in [
        json!({"sessions":[["m","s"]],"interactions":[]}),
        json!({"sessions":[{"machine_id":"m","session_id":"s","quiet":1}],"interactions":[]}),
        json!({"sessions":[],"interactions":[{"id":"i","session_id":"s","kind":"question"}]}),
        json!({"sessions":[],"interactions":[{"id":"i","kind":"plan","answer_delivery":{"queued":null}}]}),
        json!({"sessions":[],"interactions":[],"muted":[0]}),
    ] {
        assert!(CARDS(&bad.to_string()).is_err());
    }
    let plan = json!({"id":"p","conversation":"c","state":"started","tasks":[{}]});
    for bad in [
        json!({"conversation":"c","todos":[],"plans":[plan,plan]}),
        json!({"conversation":"c","todos":[{"id":"t"},{"id":"t"}],"plans":[plan]}),
        json!({"conversation":"c","todos":[{"id":"t","agents":[[]]}],"plans":[plan]}),
        json!({"conversation":"c","todos":[],"plans":[{"id":"p","conversation":"c","state":"started","tasks":[[]]}]}),
    ] {
        assert!(PLANS(&bad.to_string()).is_err());
    }
}

#[test]
fn origin_only_never_the_payload_and_metadata_overrides_consent() {
    let table = include_str!("../../../../../server/internal/node/preview/local/handoff_custom_schemes.txt");
    let schemes: Vec<_> = table.split_whitespace().collect();
    assert_eq!(schemes.len(), 11);
    for scheme in schemes {
        let blocked = format!("{}://example.org/private", scheme.to_ascii_uppercase());
        for private in [false, true] {
            let check = |origin: &str, ok: bool| {
                let got = project(
                    PREVIEW,
                    &json!({"kind":"blocked","url":blocked,"origin":origin,"allow_private":private}),
                );
                assert_eq!(
                    got,
                    json!({"include_eligible":true,"handoff_eligible":ok,"handoff_reason":"custom_scheme",
                    "handoff_url":if ok { origin } else { "" }})
                );
            };
            for denied in [
                &blocked[..],
                "http://metadata/",
                "http://meta\u{ad}data/",
                "http://[fd00:ec2::254]/",
                "https://example.org:65536/",
                "https://@example.org/",
                "https://example.org/%",
                "https://example.org/x\\y",
            ] {
                check(denied, false);
            }
            check("http://[::1]/", private);
            check("http://localhost/", true);
            check("https://example.org:443/p?q=%#ok", true);
            let url = format!("https://okta.com/{}🗺", "x".repeat(8192 - "https://okta.com/🗺".len()));
            check(&url, true);
            check(&(url + "x"), false);
        }
    }
    for scheme in [
        "javascript",
        "CHROME",
        "file",
        "data",
        "chrome-extension",
        "vbscript",
        "about",
        "blob",
        "other",
        "",
        "http",
        "HTTPS",
    ] {
        let got = project(
            PREVIEW,
            &json!({"kind":"blocked","url":format!("{scheme}:x"),"origin":"https://example.org/","allow_private":true}),
        );
        assert_eq!(
            got,
            json!({"include_eligible": !matches!(scheme,"http" | "HTTPS"),"handoff_eligible":false,"handoff_reason":"","handoff_url":""})
        );
    }
}

#[test]
fn only_complete_page_labels_match_and_an_extra_byte_refuses_the_offer() {
    for (host, reason) in [
        ("applink.larksuite.com", "app_link"),
        ("login.microsoft.com", "sso_device_binding"),
        ("login.live.com", "sso_device_binding"),
        ("oktapreview.com", "sso_device_binding"),
    ] {
        for prefix in ["", "x.", "x.y.", "x-", "x", "x@"] {
            for suffix in ["", ".", "..", ".example.org"] {
                let name = format!("{prefix}{}{suffix}", host.to_ascii_uppercase());
                let url = format!("HTTPS://{name}:443/q");
                let got = project(PREVIEW, &json!({"kind":"page","url":url,"allow_private":false}));
                let ok = matches!(prefix, "" | "x." | "x.y.") && matches!(suffix, "" | ".");
                assert_eq!(got["handoff_eligible"], ok);
                assert_eq!(
                    got["handoff_host"],
                    if ok { format!("{prefix}{host}") } else { String::new() }
                );
                assert_eq!(got["handoff_reason"], if ok { reason } else { "" });
                assert_eq!(got["handoff_url"], if ok { url.as_str() } else { "" });
            }
        }
        let mut url = format!("http://{host}/");
        url.push_str(&"z".repeat(8192 - url.len()));
        for ok in [true, false] {
            assert_eq!(
                project(PREVIEW, &json!({"kind":"page","url":url,"allow_private":true}))["handoff_eligible"],
                ok
            );
            url.push('z');
        }
    }
}

#[test]
fn asking_session_and_owner_control_membership_independently_of_folding_and_ringing() {
    for flags in 0..256 {
        let bit = |i: u32| (flags & (1 << i)) != 0;
        let muted = if bit(3) { "m/s/1" } else { "m/parent" };
        let asker = json!({"machine_id":"m","session_id":"s/1","assistant":bit(0),"quiet":bit(1),
            "hidden_by_directory":bit(2),"session_hidden":bit(4),"hidden_in_agents":bit(5),
            "folded_under":"parent","folded_as":if bit(6) {"child"} else {"side"}});
        let parent = json!({"machine_id":"m","session_id":"parent","assistant":!bit(0)});
        let mut want = Vec::new();
        if (bit(0) || bit(1) || bit(5)) && !bit(2) && !bit(3) && !bit(4) {
            want.extend(["original", "form"]);
        }
        want.push("global");
        let mut rows = vec![
            json!({"id":"original","kind":"permission","mirror_main":bit(7)}),
            json!({"id":"copy","kind":"permission","mirror_of":"original"}),
            json!({"id":"form","kind":"elicitation"}),
            json!({"id":"unavailable","kind":"question","question_source_unavailable":true}),
            json!({"id":"held","kind":"question","delegating":true}),
        ];
        for card in &mut rows {
            card["machine_id"] = json!("m");
            card["session_id"] = json!("s/1");
        }
        for status in ["queued", "unconfirmed", "future"] {
            rows.push(json!({"id":status,"kind":"plan","answer_delivery":status}));
        }
        rows.push(json!({"id":"wrong","kind":"permission","machine_id":"other","session_id":"s/1"}));
        rows.push(json!({"id":"global","kind":"question","session_id":""}));
        rows.push(json!({"id":"delegated","kind":"permission","delegating":true}));
        for sessions in [json!([asker, parent]), json!([parent, asker])] {
            let result = project(CARDS, &json!({"sessions":sessions,"interactions":rows,"muted":[muted]}));
            assert_eq!(result, json!({"card_ids":want}), "flags {flags}");
        }
    }
}

#[test]
fn next_plan_owns_the_exact_boundary_and_first_wave_keeps_source_order() {
    for (linked_at, near, taken) in [
        ("2026-01-01T00:01:59.999Z", true, false),
        ("2026-01-01T02:02:00+02:00", true, false),
        ("2026-01-01T00:02:00.000999Z", true, false),
        ("2026-01-01T00:02:00.001Z", false, false),
        ("2026-01-01T00:02:59.999Z", false, false),
        ("2026-01-01T00:03:00Z", false, true),
    ] {
        for field in ["continues", "reuse_todo"] {
            let a = json!({"id":"a","conversation":"c","created_at":"2026-01-01T00:00:00Z","state":"started",
                "tasks":[{"reserved_todo_id":"t"}]});
            let b = json!({"id":"b","conversation":"c","created_at":"2026-01-01T00:03:00Z","state":"started",
                "tasks":[{(field):"t"}]});
            let todo = json!({"id":"t","plan_id":"a","agents":[
                {"session_id":"worker","source":"spawned","linked_at":linked_at},
                {"session_id":"candidate","linked_at":linked_at},
                {"session_id":"first","linked_at":"2026-01-01T00:00:00Z"},
                {"session_id":"failed","start_error":"offline","linked_at":"2026-01-01T00:02:59Z"}
            ]});
            let mut earlier = vec![json!({"todo":"t","agent":"first","superseded":true})];
            if near {
                earlier.insert(0, json!({"todo":"t","agent":"candidate","superseded":true}));
            }
            let later = if taken {
                json!({"todo":"t","agent":"candidate","superseded":false})
            } else {
                json!({"todo":"t","agent":null,"state":"starting"})
            };
            for plans in [json!([a, b]), json!([b, a])] {
                assert_eq!(
                    project(PLANS, &json!({"conversation":"c","plans":plans,"todos":[todo]})),
                    json!({"a":earlier,"b":[later]}),
                    "{field} {linked_at}"
                );
            }
        }
    }
}

#[test]
fn identities_and_first_release_tie_are_not_guessed() {
    let step = json!({"reserved_todo_id":"t","todo_write_seq":1});
    let mut page = json!({"conversation":"c","plans":[{"id":"p","conversation":"c","state":"started",
        "created_at":"2026-01-01T00:00:00Z","tasks":[step]}],"todos":[{"id":"t","agents":[
        {"session_id":"first","released_at":"2026-01-02T00:00:00Z"},
        {"session_id":"second","released_at":"2026-01-02T00:00:00Z"}]}]});
    assert_eq!(
        project(PLANS, &page),
        json!({"p":[{"todo":"t","agent":"first","superseded":false}]})
    );
    page["plans"][0]["tasks"] = json!([{}]);
    page["todos"] = json!([{"id":"u","plan_id":"p"},{"id":"t","plan_id":"p"}]);
    assert_eq!(
        project(PLANS, &page),
        json!({"p":[{"todo":null,"agent":null,"state":"starting"}]})
    );
    page["plans"][0]["tasks"] = json!([{}, {"todo_id":"u"}]);
    assert_eq!(
        project(PLANS, &page),
        json!({"p":[{"todo":"t","agent":null,"state":"starting"},
        {"todo":"u","agent":null,"state":"starting"}]})
    );
    page["plans"][0]["tasks"] = json!(vec![step; 3000]);
    assert!(PLANS(&page.to_string()).is_err());
    page["plans"][0]["tasks"] = json!(vec![json!({"todo_id":"t"}); 32]);
    page["todos"] = json!([{"id":"t","agents":[{"session_id":"a".repeat(20000)}]}]);
    assert!(PLANS(&page.to_string()).is_err());
}

#[test]
fn node_offer_and_browser_acceptance_are_different_checks() {
    // Go 1.27 net/url rejects a misplaced '[' but permits a stray ']'.
    // The Web event reader's independent URL check is exercised in the differential.
    for (bracket, offered) in [(']', true), ('[', false)] {
        let url = format!("http://a{bracket}b.applink.feishu.cn/");
        let origin = format!("http://example.org{bracket}/");
        let page = project(PREVIEW, &json!({"kind":"page","url":url,"allow_private":false}));
        assert_eq!(page["handoff_eligible"], offered);
        assert_eq!(page["handoff_url"], if offered { url.as_str() } else { "" });
        let blocked = project(
            PREVIEW,
            &json!({"kind":"blocked","url":"figma:open","origin":origin,"allow_private":false}),
        );
        assert_eq!(blocked["handoff_eligible"], offered);
        assert_eq!(blocked["handoff_url"], if offered { origin.as_str() } else { "" });
    }
}

#[test]
fn a_diagnostic_with_a_close_time_is_not_itself_a_replacement() {
    // Exercise both joins: work title across plans and closed siblings on plan alone.
    for sibling in [false, true] {
        let mut failed = json!({"id":"t","plan_id":"p","title":"Example work","agents":[],"start_error":"offline"});
        if sibling {
            failed["done_at"] = json!("2026-11-10T08:01:00Z");
        }
        for (flags, state) in [
            (
                json!({"done_at":"2026-11-10T08:05:00Z","start_error":"late diagnostic","phase":"working"}),
                "failed",
            ),
            (
                json!({"done_at":"2026-11-10T08:05:00Z","start_error":"late diagnostic","phase":"done"}),
                "starting",
            ),
            (json!({"done_at":"2026-11-10T08:05:00Z","phase":"working"}), "starting"),
            (
                json!({"done_at":"2026-11-10T08:05:00Z","done_by":"cancelled"}),
                "failed",
            ),
            (
                json!({"start_error":"late diagnostic","phase":"working"}),
                if sibling { "failed" } else { "starting" },
            ),
        ] {
            let mut other = flags;
            other["id"] = json!("u");
            other["plan_id"] = json!(if sibling { "p" } else { "q" });
            other["title"] = json!(if sibling { "Different task" } else { "Example work" });
            let input = json!({"conversation":"main","plans":[{"id":"p","conversation":"main","state":"started",
                "created_at":"2026-11-10T08:00:00Z","tasks":[{"title":"Example work","todo_id":"t"}]}],"todos":[failed,other]});
            assert_eq!(
                project(PLANS, &input),
                json!({"p":[{"agent":null,"todo":"t","state":state}]}),
                "{input}"
            );
        }
    }
}

#[test]
fn placement_requires_an_omitted_roster_and_retries_use_feed_whitespace() {
    let mut page = json!({"conversation":"main","plans":[{"id":"p","conversation":"main","state":"started","tasks":[
        {"title":"abc\u{feff}def","error":"refused"},
        {"title":"abc\u{85}def","error":"refused"},
        {"title":"a-bc DEF","todo_id":"t","machine":"m","placement":{"session_id":" placed "}}
    ]}],"todos":[{"id":"t"}]});
    let starting = json!({"agent":null,"todo":null,"state":"starting"});
    let failed = json!({"agent":null,"todo":null,"state":"failed"});
    assert_eq!(
        project(PLANS, &page)["p"],
        json!([starting,failed,{"agent":"placed","todo":"t","superseded":false}])
    );
    for roster in [Value::Null, json!([])] {
        page["todos"][0]["agents"] = roster;
        assert_eq!(
            project(PLANS, &page)["p"],
            json!([starting,failed,{"agent":null,"todo":"t","state":"starting"}])
        );
    }
}

#[test]
fn canonical_and_escaped_page_inputs_preserve_both_url_and_host() {
    for prefix in ["", "sub.", "a.b."] {
        for suffix in ["", "."] {
            let url = format!("https://{prefix}LOGIN.LIVE.COM{suffix}/a%20b?q=%zz");
            let raw = json!({"kind":"page","url":url,"allow_private":false}).to_string();
            let wire = PREVIEW(&raw).unwrap();
            assert_eq!(PREVIEW(&raw.replace('L', "\\u004c")).unwrap(), wire);
            let offer: Value = serde_json::from_str(&wire).unwrap();
            assert_eq!(offer["handoff_url"], url);
            assert_eq!(offer["handoff_host"], format!("{prefix}login.live.com"));
            for bad in ["[", "%20", "@", "\\", "|"] {
                let invalid = raw.replace("LOGIN", &format!("{bad}LOGIN"));
                if bad != "\\" {
                    assert_eq!(
                        serde_json::from_str::<Value>(&PREVIEW(&invalid).unwrap()).unwrap()["handoff_eligible"],
                        false
                    );
                } else {
                    assert!(PREVIEW(&invalid).is_err());
                }
            }
        }
    }
}

#[test]
fn indexed_claims_distinguish_same_plan_ties_and_later_local_takeovers() {
    let earlier = "2026-01-01T00:00:00.001Z";
    let start = "2026-01-01T00:00:00.002Z";
    let later = "2026-01-01T00:00:00.003Z";
    for other_time in [None, Some(earlier), Some(start), Some(later)] {
        for direct in [true, false] {
            for local in [true, false] {
                let other = if direct {
                    json!({"todo_id":"t"})
                } else {
                    json!({"reuse_todo":"t"})
                };
                let old = json!({"id":"old","state":"started","conversation":"c","created_at":start,
                    "tasks":[{"continues":"t"},{"continues":"t"}]});
                let new = json!({"id":"next","state":"started","conversation":if local {"c"} else {"other"},
                    "created_at":other_time,"tasks":[other]});
                let displaced = local && (direct || other_time == Some(later));
                let orders = [json!([old, new]), json!([new, old])];
                for plans in orders {
                    let got = project(PLANS, &json!({"conversation":"c","plans":plans,"todos":[]}));
                    assert_eq!(got["old"].as_array().unwrap().len(), if displaced { 0 } else { 2 });
                }
            }
        }
    }
}

#[test]
fn retries_must_match_title_time_and_continuation_and_not_be_cancelled() {
    for same in [true, false] {
        for cancelled in [true, false] {
            for reversed in [true, false] {
                let failed = json!({"title":"Retry item", "continues":"t", "error":"failed"});
                let retry = json!({"title":"retry-item", "continues":if same {"t"} else {"u"}, "todo_id":"r"});
                let tasks = if reversed {
                    json!([retry, failed])
                } else {
                    json!([failed, retry])
                };
                let got = project(
                    PLANS,
                    &json!({"conversation":"c","plans":[{"id":"p","state":"started",
                    "conversation":"c","tasks":tasks}],"todos":[{"id":"r","cancelled_at":if cancelled {"yes"} else {""}}]}),
                );
                let expected = if !reversed && same && !cancelled {
                    "starting"
                } else {
                    "failed"
                };
                assert_eq!(got["p"][usize::from(reversed)]["state"], expected);
            }
        }
    }
}

#[test]
fn borrowed_card_keys_keep_opaque_slashes_order_and_delivery_validation() {
    let mut input = json!({"sessions":[],"interactions":[],"muted":[]});
    for i in 0..64 {
        let id = format!("s/{i}/é");
        input["sessions"]
            .as_array_mut()
            .unwrap()
            .push(json!({"machine_id":"m","session_id":id,"quiet":true}));
        input["interactions"]
            .as_array_mut()
            .unwrap()
            .push(json!({"machine_id":"m","session_id":id,"kind":"question","id":id}));
        if i % 2 == 0 {
            input["muted"].as_array_mut().unwrap().push(json!(format!("m/{id}")));
        }
    }
    let want = (1..64).step_by(2).map(|i| format!("s/{i}/é")).collect::<Vec<_>>();
    let raw = input.to_string();
    let wire = CARDS(&raw).unwrap();
    assert_eq!(wire, json!({"card_ids":want}).to_string());
    assert_eq!(CARDS(&raw.replacen('é', "\\u00e9", 70)).unwrap(), wire);
    input["interactions"][0]["answer_delivery"] = json!(false);
    assert!(CARDS(&input.to_string()).is_err());
}

#[test]
fn all_77_official_cases_by_name_with_only_inputs_crossing_the_boundary() {
    let manifest: Value = serde_json::from_str(include_str!("../../../tests/handoff_manifest.json")).unwrap();
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    for (kind, read, count, raw) in [
        (
            "preview_handoff",
            PREVIEW,
            36,
            include_str!("../../../../../spec/fixtures/preview-handoff/cases.json"),
        ),
        (
            "plan_continuation",
            PLANS,
            37,
            include_str!("../../../../../spec/fixtures/plan-continuation/cases.json"),
        ),
        (
            "persona_cards",
            CARDS,
            4,
            include_str!("../../../../../spec/fixtures/persona-cards/cases.json"),
        ),
    ] {
        let doc: Value = serde_json::from_str(raw).unwrap();
        let rows = doc["cases"].as_array().unwrap();
        assert_eq!(rows.len(), count);
        let names: Vec<_> = rows.iter().map(|row| row["name"].as_str().unwrap()).collect();
        assert_eq!(names.iter().collect::<HashSet<_>>().len(), count);
        assert_eq!(manifest[kind], json!(names));
        for row in rows {
            let input = if kind == "plan_continuation" {
                json!({"conversation":doc["conversation"],"plans":row["plans"],"todos":row["todos"]})
            } else {
                assert_eq!(doc["version"], 1);
                row["input"].clone()
            };
            assert_eq!(project(read, &input), row["expected"], "{}", row["name"]);
            assert!(read(&row.to_string()).is_err());
        }
    }
}
