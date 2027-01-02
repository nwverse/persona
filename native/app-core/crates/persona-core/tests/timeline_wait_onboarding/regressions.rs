//! Review regressions. Requests alone go to the real Go classifiers; the same cases run in normal CI.

use super::{LATER, NOW, Value, WAITS, cases, json, parked, timeline, wait};

pub(super) struct Case {
    name: String,
    pub input: Value,
    want: Value,
    // When the hub restores missing metadata, pin the raw reader separately as well.
    before_annotation: Option<Value>,
}

const EXTENSION: &str =
    include_str!("../../../../../../server/internal/assistant/testdata/prompts/extension_event.minimal.golden");
const OWNER: &str = r#"<persona-context kind="message-source">{"author":"user"}</persona-context>"#;
const RELAY: &str = "segment-once:relay-example";
const RESUME: &str = "turn-resume:example";

fn opening(text: &str) -> Value {
    json!({"id":"u#0","seq":1,"kind":"text","role":"user","text":text})
}

fn position(origin: Option<&str>, mark: Option<&str>) -> Value {
    if origin.is_some() && mark.is_none() {
        return json!({"inputs":[]});
    }
    let mut row = json!({"id":"u#0","seq":1});
    if let Some(kind) = origin {
        row["origin"] = json!(kind);
    }
    if let Some(mark) = mark {
        row["marks"] = json!([mark]);
    }
    json!({"inputs":[row]})
}

fn add_turn(rows: &mut Vec<Case>, name: &str, item: Value, origin: Option<&str>) {
    add_delivery(rows, name, item, origin, origin);
}

fn add_delivery(rows: &mut Vec<Case>, name: &str, item: Value, raw: Option<&str>, annotated: Option<&str>) {
    for starred in [false, true] {
        let stars = if starred { vec!["u#0"] } else { vec![] };
        let mark = starred.then_some("starred");
        rows.push(Case {
            name: format!("{name}/star={starred}"),
            input: json!({"items":[item],"starred_item_ids":stars,"origin_format":"wire"}),
            want: position(annotated, mark),
            before_annotation: (raw != annotated).then(|| position(raw, mark)),
        });
    }
}

pub(super) fn history() -> Vec<Case> {
    let mut rows = Vec::new();
    for prefix in [
        "[Image #1] ",
        "[Image #007][Image #4]",
        "<attached_images>\npath: ~/pic.png\n</attached_images>\n",
        "<persona-file path=\"file.txt\" /> ",
        "<persona-file path=\"a.pdf\">\n</persona-file>",
        "![alt](path.png) ",
        "![alt][ref] ",
        "<IMG src=\"pic.png\"> ",
        "data:image/png;base64,YQ== ",
        "[Image #2]\n<attached_images>pic.png</attached_images><persona-file path=\"a.txt\"/> ",
    ] {
        let command = format!("{prefix}/loop daily");
        add_turn(
            &mut rows,
            &format!("attachment/{prefix}"),
            opening(&command),
            Some("scheduled_task"),
        );
        add_turn(
            &mut rows,
            "words before attachment",
            opening(&format!("Keep {command}")),
            None,
        );
        add_turn(&mut rows, "attachment only", opening(prefix), None);
    }
    for text in [
        "[Image #x] /loop daily",
        "[Image #1 /loop",
        "<persona-filed> /loop",
        "![unclosed /loop",
        "<attached_images>/loop daily",
        "<imgish> /loop",
        "<persona-file>caption</persona-file> /loop daily",
    ] {
        add_turn(&mut rows, "attachment lookalike", opening(text), None);
    }
    let mut queued = opening("[Image #1] /loop daily");
    queued["queued"] = json!(true);
    rows.push(Case {
        name: "attachment/queued".into(),
        input: json!({"items":[queued],"starred_item_ids":["u#0"]}),
        want: json!({"inputs":[]}),
        before_annotation: None,
    });

    // i18n-ignore: original historical protocol headers, not user-facing copy.
    for (name, text, origin) in [
        ("answer-again", "<persona-answer-again />\nAsk again", "system"),
        (
            "inbox",
            "<persona-inbox>{\"title\":\"a\\u0026b\"}</persona-inbox>\nNews",
            "system",
        ),
        (
            "old inbox",
            "📥 收件箱事件「fixture」有了下文\n这是 Persona 的收件箱通知",
            "system",
        ),
        (
            "approval",
            "<persona-approval-result>{\"id\":\"i\",\"status\":\"approved\",\"kind\":\"approval\",\"summary\":\"step\"}</persona-approval-result>\nDone",
            "system",
        ),
        (
            "old approval",
            "Approval i is denied and is no longer pending. Stop.",
            "system",
        ),
        (
            "old question",
            "Question i was cancelled by a restart or upgrade and is no longer pending.",
            "system",
        ),
        (
            "consumed",
            "Approval i is no longer pending. Its one-time continuation was already consumed or is no longer available.",
            "system",
        ),
        (
            "ask-later",
            "🔔 你 earlier 用 ask_user 问过用户（wait: false，当时没有等回答）：\n（这是 Persona 的通知，不是用户在这里发的消息。）",
            "system",
        ),
        ("extension", EXTENSION.trim(), "extension"),
    ] {
        add_turn(&mut rows, name, opening(text), Some(origin));
        add_turn(
            &mut rows,
            &format!("{name}/snapshot"),
            opening(&format!("<persona-context>history</persona-context>\n{text}")),
            Some(origin),
        );
        add_turn(
            &mut rows,
            &format!("{name}/owner"),
            opening(&format!("{OWNER}\n{text}")),
            None,
        );
        let mut app = opening(text);
        app["client_msg_id"] = json!("app-send");
        add_turn(&mut rows, &format!("{name}/app"), app, None);
        // Only the matching recovery or approval envelope is annotated on these deliveries.
        for (id, recognized) in [
            (RESUME, name == "answer-again"),
            (
                RELAY,
                matches!(name, "approval" | "old approval" | "old question" | "consumed"),
            ),
        ] {
            for protected in [false, true] {
                let mut item = if protected {
                    opening(&format!("{OWNER}\n{text}"))
                } else {
                    opening(text)
                };
                item["client_msg_id"] = json!(id);
                add_delivery(
                    &mut rows,
                    &format!("{name}/{id}/owner={protected}"),
                    item,
                    None,
                    (recognized && !protected).then_some("system"),
                );
            }
        }
    }
    for text in [
        "<persona-answer-again />",
        "<persona-answer-again /> quoted\nbody",
        "<persona-inbox>{}</persona-inbox>\nbody",
        "<persona-inbox>{\"title\":\"a&b\"}</persona-inbox>\nbody",
        "Approval i is approved and is no longer pending.com",
        "<persona-approval-result>{\"id\":\"i\",\"status\":\"approved\",\"kind\":\"question\",\"summary\":\"bad\"}</persona-approval-result>\nbody",
        EXTENSION.trim().rsplit_once('\n').unwrap().0,
        EXTENSION.lines().next().unwrap(),
    ] {
        add_turn(&mut rows, "quoted or malformed notice", opening(text), None);
    }
    let manager = "00000000-0000-5000-8000-000000000001";
    let app = "00000000-0000-4000-8000-000000000001";
    let inbox = "<persona-untrusted-inbox-event>\nUpdate";
    let event = format!("<persona_inbox_event>{manager}</persona_inbox_event>\nBody");
    let meta = r#"<persona-context kind="message-source">{"kind":"notice","title":"Inbox"}</persona-context>"#;
    for (id, expected) in [("", true), (manager, true), (app, false), ("app-send", false)] {
        for (name, text, recognized) in [
            ("forwarded", inbox, expected),
            ("explicit", meta, expected),
            ("bound", &event, id == manager),
            ("mentioned", "See <persona-untrusted-inbox-event>", false),
        ] {
            for protected in [false, true] {
                let mut item = if protected {
                    opening(&format!("{OWNER}\n{text}"))
                } else {
                    opening(text)
                };
                item["client_msg_id"] = json!(id);
                add_turn(
                    &mut rows,
                    &format!("inbox/{name}/{id}/owner={protected}"),
                    item,
                    (recognized && !protected).then_some("system"),
                );
            }
        }
    }
    // Wait wakes keep their delivery ID even when an old client leaves the source in the text.
    let wake = r#"<persona-context kind="message-source">{"kind":"notice","title":"Wait until"}</persona-context>"#;
    let malformed = r#"<persona-context kind="message-source">{</persona-context>"#;
    for (name, context, recognized) in [
        ("plain", "", true),
        ("notice", wake, true),
        ("other", meta, true),
        ("owner", OWNER, false),
        ("malformed", malformed, false),
    ] {
        for id in ["wait-until:job-1", "wait-until-other", "app-send"] {
            let mut item = opening(&format!("{context}\nWake check"));
            item["client_msg_id"] = json!(id);
            add_turn(
                &mut rows,
                &format!("wake/{name}/{id}"),
                item,
                (recognized && id == "wait-until:job-1").then_some("system"),
            );
        }
    }
    let source =
        r#"<persona-context kind="message-source">{"kind":"supervision","relay_id":"relay-example"}</persona-context>"#;
    for (first, second) in [("user", "info"), ("info", "user"), ("triage", "user")] {
        let text = format!(
            "📋 督办：你派出去的任务有 1 个要你处理\n这是 Persona 的督办消息\n<persona-supervision level=\"{first}\" />\n<persona-supervision level=\"{second}\" />"
        ); // i18n-ignore: supervision template
        if first == "user" {
            // A queued block belongs to the active turn even if its entry stem differs. A wake cuts the turn off.
            for (id, wake, promote) in [("u#1", false, true), ("v#0", false, true), ("u#1", true, false)] {
                let mut queued = opening(&text);
                queued["id"] = json!(id);
                queued["seq"] = json!(4);
                queued["queued"] = json!(true);
                queued["wake"] = json!(wake);
                rows.push(Case {
                    name: format!("supervision/queued/{id}/wake={wake}"),
                    input: json!({"origin_format":"wire","items":[
                        {"id":"u#0","seq":1,"role":"user","kind":"text","text":"Check","source":{"kind":"supervision"}},
                        {"id":"q","seq":2,"role":"assistant","kind":"tool_use","tool_name":"AskUserQuestion","tool_use_id":"q"},
                        {"id":"r","seq":3,"role":"user","kind":"tool_result","tool_use_id":"q","text":"The user answered: yes"}, queued]}),
                    want: position(Some("supervision"), promote.then_some("decision")),
                    before_annotation: promote.then(|| json!({"inputs":[]})),
                });
            }
        }
        for (name, context, id, structured, expected) in [
            ("plain", "", "", false, Some("supervision")),
            ("embedded", source, "", false, Some("supervision")),
            ("structured", "", "", true, Some("supervision")),
            ("relay", source, RELAY, false, Some("supervision")),
            ("known relay", "", RELAY, true, Some("supervision")),
            ("mismatch", source, "segment-once:relay-other", false, None),
            ("unbound", "", RELAY, false, None),
            ("app", source, "app-send", false, None),
            ("protected", OWNER, "", false, None),
        ] {
            let mut item = if context.is_empty() {
                opening(&text)
            } else {
                opening(&format!("{context}\n{text}"))
            };
            item["client_msg_id"] = json!(id);
            if structured {
                item["source"] = json!({"kind":"supervision"});
            }
            let promote = expected.is_some() && first == "user";
            rows.push(Case {
                name: format!("supervision/{first}/{name}"),
                input: json!({"origin_format":"wire","items":[item,
                {"id":"q","seq":2,"role":"assistant","kind":"tool_use","tool_name":"AskUserQuestion","tool_use_id":"q"},
                {"id":"r","seq":3,"role":"user","kind":"tool_result","tool_use_id":"q","text":"The user answered: yes"}]}),
                want: position(expected, (expected.is_none() || promote).then_some("decision")),
                before_annotation: promote.then(|| json!({"inputs":[]})),
            });
        }
    }
    task_notices(&mut rows);
    followups(&mut rows);
    turn_boundaries(&mut rows);
    continuation_sources(&mut rows);
    rows
}

fn task_notices(rows: &mut Vec<Case>) {
    // i18n-ignore: historical task notice protocol, including the required body marker.
    let header = "🔔 任务「Example」stopped in the agent";
    let body = "这是 Persona 的任务通知";
    let notice = format!("{header}\n{body}");
    add_turn(rows, "notice/stopped", opening(&notice), Some("system"));
    add_turn(rows, "notice/head-only", opening(header), None);
    let mut app = opening(&notice);
    app["client_msg_id"] = json!("app-id");
    add_turn(rows, "notice/client", app, None);
    for (name, text, system) in [
        ("known", format!("🔔 任务「Example」做完了\n{body}"), true),
        ("machine", format!("{header}（Example）\n{body}"), true),
        ("empty-machine", format!("{header}（）\n{body}"), false),
        ("empty-title", notice.replace("Example", ""), false),
        ("extra-word", format!("{header} later\n{body}"), false),
        ("quoted", format!("{OWNER}\n{notice}"), false),
    ] {
        add_turn(
            rows,
            &format!("notice/{name}"),
            opening(&text),
            system.then_some("system"),
        );
    }
}

const LIMIT: &str = "<persona-limit-continue />\nContinue";
const WAKE: &str = "<persona-wake>{\"title\":\"Event\"}</persona-wake>\nContinue";

fn followup(text: &str) -> Value {
    let mut item = opening(text);
    item["source"] = json!({"kind":"followup"});
    item
}

fn question(seq: u32) -> Value {
    json!({"role":"assistant","id":"q","seq":seq,"kind":"tool_use","tool_name":"AskUserQuestion","tool_use_id":"call"})
}

fn followups(rows: &mut Vec<Case>) {
    let mut app = followup(LIMIT);
    app["client_msg_id"] = json!("app-id");
    let mut annotated = followup(WAKE);
    annotated["injected"] = json!({"kind":"followup","state":"wake"});
    for (name, item, separate) in [
        ("wake", followup(WAKE), false),
        ("limit", followup(LIMIT), false),
        ("fallback", followup("<persona-limit-fallback />\nContinue"), false),
        ("plain", followup("Ordinary scheduled task"), true),
        ("with-client", app, true),
        ("no-body", followup("<persona-limit-continue />"), true),
        ("already-annotated", annotated, false),
    ] {
        for (mark, mut input) in [
            (
                "needs_you",
                json!({"items":[item,question(2)],"pending_tool_use_ids":["call"]}),
            ),
            ("starred", json!({"items":[item],"starred_item_ids":["u#0"]})),
        ] {
            input["origin_format"] = json!("wire");
            rows.push(Case {
                name: format!("followup/{name}/{mark}"),
                input,
                want: position(Some("scheduled_task"), separate.then_some(mark)),
                before_annotation: None,
            });
        }
    }
}

fn continuation_sources(rows: &mut Vec<Case>) {
    let embedded = r#"<persona-context kind="message-source">{"kind":"followup"}</persona-context>"#;
    let malformed = r#"<persona-context kind="message-source">{</persona-context>"#;
    let mut daily = followup(LIMIT);
    daily["injected"] = json!({"kind":"followup","state":"daily"});
    let mut peer = followup(LIMIT);
    peer["from"] = json!("Example");
    let mut image = followup(LIMIT);
    image["kind"] = json!("image");
    let mut scheduled = opening(LIMIT);
    scheduled["source"] = json!({"kind":"scheduled_task"});
    for (name, item, separate) in [
        ("embedded", opening(&format!("{embedded}\n{LIMIT}")), false),
        ("owner", followup(&format!("{OWNER}\n{LIMIT}")), true),
        ("malformed", followup(&format!("{malformed}\n{LIMIT}")), true),
        ("noncanonical-wake", followup(&WAKE.replace("title", "other")), true),
        ("injected", daily, true),
        ("from", peer, true),
        ("image", image, true),
        ("scheduler", scheduled, true),
    ] {
        rows.push(Case {
            name: format!("source/{name}"),
            input: json!({"items":[item],"origin_format":"wire","starred_item_ids":["u#0"]}),
            want: position(Some("scheduled_task"), separate.then_some("starred")),
            before_annotation: None,
        });
    }
    // The raw reader only reparses followups. Project restores missing injections on other
    // local text, too, but never infers one for an external scheduler's visible instructions.
    for (kind, origin) in [("patrol", "scheduled_task"), ("conversation", "conversation")] {
        let mut item = opening(LIMIT);
        item["source"] = json!({"kind":kind});
        rows.push(Case {
            name: format!("source/{kind}"),
            input: json!({"items":[item],"origin_format":"wire","starred_item_ids":["u#0"]}),
            want: json!({"inputs":[]}),
            before_annotation: Some(position(Some(origin), Some("starred"))),
        });
    }
    // A sibling can make this stem visible. The first block still supplies its origin:
    // notice and conversation win over the injection, whereas auto-continue only controls membership.
    for (kind, origin, raw) in [
        (None, "scheduled_task", None),
        (Some("followup"), "scheduled_task", None),
        (Some("notice"), "system", None),
        (Some("conversation"), "conversation", None),
        (Some("auto-continue"), "scheduled_task", Some("system")),
        (Some("system"), "scheduled_task", Some("system")),
    ] {
        let mut first = opening(LIMIT);
        if let Some(kind) = kind {
            first["source"] = json!({"kind":kind});
        }
        rows.push(Case {
            name: format!("mixed/{}", kind.unwrap_or("implicit")),
            input: json!({"items":[first,
                {"id":"u#1","seq":2,"role":"user","kind":"text","source":{"kind":"notice"},"text":"Update"}],
                "origin_format":"wire","starred_item_ids":["u#0"]}),
            want: position(Some(origin), Some("starred")),
            before_annotation: raw.map(|kind| position(Some(kind), Some("starred"))),
        });
    }
}

fn turn_boundaries(rows: &mut Vec<Case>) {
    let mut structured = followup(LIMIT);
    structured["injected"] = json!({"kind":"followup","state":"limit_continue"});
    let mut wake = structured.clone();
    wake["wake"] = json!(true);
    let mut queued = followup("Check");
    queued["queued"] = json!(true);
    let mut exchange = opening("System");
    exchange["source"] = json!({"kind":"system"});
    let mut supervision = opening("Check again");
    supervision["source"] = json!({"kind":"supervision"});
    for (name, mut next) in [
        ("whitespace", opening("  \t ")),
        ("continuation", opening(LIMIT)),
        ("legacy-followup", followup(LIMIT)),
        ("structured", structured),
        ("queued", queued),
        ("wake-flag", wake),
        ("system", exchange),
        ("supervision", supervision),
    ] {
        next["id"] = json!("v#0");
        next["seq"] = json!(2);
        for mark in ["needs_you", "decision", "starred"] {
            let mut input = json!({"origin_format":"wire","items":[opening("Check"),next,question(3)]});
            match mark {
                "needs_you" => input["pending_tool_use_ids"] = json!(["call"]),
                "decision" => input["items"].as_array_mut().unwrap().push(json!({
                    "role":"user","kind":"tool_result","seq":4,"id":"r",
                    "tool_use_id":"call","text":"The user answered: yes"})),
                _ => input["starred_item_ids"] = json!(["q"]),
            }
            // Go skips non-input groups before moving the end. An explicit wake still cuts off evidence.
            let want = match name {
                "wake-flag" => position(None, None),
                // A decision alone cannot reveal a supervision turn, but it cannot leak backwards either.
                "supervision" if mark == "decision" => position(None, None),
                "system" | "supervision" => {
                    json!({"inputs":[{"id":"u#0","seq":1},{"id":"v#0","seq":2,"marks":[mark],"origin":name}]})
                }
                _ => position(None, Some(mark)),
            };
            rows.push(Case {
                name: format!("boundary/{name}/{mark}"),
                input,
                want,
                before_annotation: None,
            });
        }
    }
}

pub(super) fn reply_steps() -> Vec<Case> {
    let mut rows = Vec::new();
    for parent in ["park", "runtime", "pr", "run", "ledger", "idle"] {
        for state in ["unread", "idle", "needs_you", "working"] {
            for sibling in [false, true] {
                let mut task = json!({"id":"p","title":"Parent"});
                let mut sessions = vec![
                    json!({"machine_id":"m","session_id":"child","state":state,"awaits_reply":true,"updated_at":NOW}),
                ];
                let mut steps = vec![
                    json!({"id":"a","title":"Question","part_of":"p","agents":[{"machine_id":"m","session_id":"child"}]}),
                ];
                if sibling {
                    steps.push(json!({"id":"b","title":"Other","part_of":"p","supervision":parked("date")}));
                }
                let own = match parent {
                    "park" => {
                        task["supervision"] = parked("someone_else");
                        json!({"kind":"person_reply","reason":"Waiting","since":NOW,"until":LATER})
                    }
                    "runtime" => {
                        task["phase"] = json!("waiting");
                        task["wait_state"] = json!({"waiting_on":"external","wait_target":{"ref":"Event"}});
                        json!({"kind":"external_event","waiting_on":"Event"})
                    }
                    "pr" => {
                        let url = "https://example.com/a/b/pull/7";
                        task["pr_url"] = json!(url);
                        task["pr_status"] = json!({"url":url,"state":"open","checked_at":NOW});
                        json!({"kind":"pr_merge","url":url,"waiting_on":"PR #7"})
                    }
                    "run" => {
                        task["agents"] = json!([{"machine_id":"m","session_id":"parent"}]);
                        sessions.push(json!({"machine_id":"m","session_id":"parent","state":"idle","updated_at":NOW,"work":{"phase":"blocked","on":"agent","wait":"Dependency"}}));
                        json!({"kind":"agent","reason":"Dependency","since":NOW})
                    }
                    "ledger" => {
                        task["waiting_kind"] = json!("external");
                        task["waiting_on"] = json!("Check");
                        Value::Null
                    }
                    _ => Value::Null,
                };
                let want = if matches!(state, "working" | "needs_you") {
                    Value::Null
                } else if sibling && own.is_null() {
                    json!({"kind":"date","reason":"Waiting","since":NOW,"until":LATER,"wake_at":LATER,"step":"Other"})
                } else {
                    own
                };
                rows.push(Case {
                    name: format!("reply/{parent}/{state}/sibling={sibling}"),
                    input: json!({"now":NOW,"todo":task,"steps":steps,"sessions":sessions}),
                    want,
                    before_annotation: None,
                });
            }
        }
    }
    rows
}

pub(super) fn overlays() -> Vec<Case> {
    let mut rows: Vec<_> = [
        ("scheduled_task", Some("starred")),
        ("", Some("future")),
        ("future", None),
        ("future", Some("future")),
        ("future", Some("starred")),
        ("system", Some("future")),
        ("system", None),
        ("relay", Some("starred")),
        ("scheduled", Some("starred")),
    ]
    .into_iter()
    .map(|(origin, mark)| {
        let marks = mark.as_slice();
        let mut position = json!({"seq":1,"id":"test#0"});
        if !origin.is_empty() {
            position["origin"] = json!(origin);
        }
        if mark.is_some() {
            position["marks"] = json!(marks);
        }
        let visible = origin.is_empty() || mark.is_some();
        Case {
            name: format!("overlay/{origin}/{mark:?}"),
            input: json!({"inputs":[{"seq":1,"id":"test#0","marks":marks,"origin":origin}],
                          "stars":[],"origin_format":"wire"}),
            want: json!({"inputs":visible.then_some(position).as_slice()}),
            before_annotation: None,
        }
    })
    .collect();
    // A star can rescue a silent non-user turn. Strip retired fields, not arbitrary
    // strings: even the spelling of the old count field is opaque inside the array.
    for origin in ["future", " ", " relay "] {
        rows.push(Case {
            name: format!("overlay/order/{origin:?}"),
            input: json!({"origin_format":"wire","inputs":[
                {"id":"a","seq":1,"origin":origin,"marks":["","error","interrupted","delivered"]},
                {"id":"b","seq":4,"origin":origin,"marks":["error"]},
                {"id":"c","seq":7,"origin":origin,"changed_files":3,
                 "marks":["z","decision","alpha","z","needs_you","conclusion","alpha"," ","changed_files"]}],
                "stars":[{"item_id":"reply","seq":6},{"item_id":"c"},{"item_id":"c"}]}),
            want: json!({"inputs":[
                {"id":"b","seq":4,"origin":origin,"marks":["starred"]},
                {"id":"c","seq":7,"origin":origin,
                 "marks":["needs_you","starred","decision","conclusion","z","alpha"," ","changed_files"]}]}),
            before_annotation: None,
        });
    }
    rows
}

pub(super) fn concerns() -> Vec<Case> {
    let seed = cases("todo_wait", WAITS, 14)
        .into_iter()
        .find(|row| row["name"] == "pr_open_with_review_and_checks")
        .unwrap();
    let mut rows = Vec::new();
    for concern in [false, true] {
        for evidence in ["none", "live", "accepted"] {
            let mut input = seed["input"].clone();
            let task = &mut input["todo"];
            if concern {
                task["kind"] = json!("concern");
            }
            let at = task["updated_at"].clone();
            match evidence {
                "live" => task["delivery"] = json!({"state":"live","at":at}),
                "accepted" => {
                    task["supervision"] = json!({"state":"accepted","updated_at":at,
                        "reviews":[{"verdict":"accepted","at":at}]});
                }
                _ => (),
            }
            rows.push(Case {
                name: format!("concern/{concern}/{evidence}"),
                input,
                want: if concern || evidence == "none" {
                    seed["expected"]["wait"].clone()
                } else {
                    Value::Null
                },
                before_annotation: None,
            });
        }
    }
    // The concern exception applies only to settlement. It must not open a closed row,
    // bypass PR freshness, or cancel the separate acceptance check on a runtime report.
    let mut edges = Vec::new();
    for case in rows.iter().filter(|c| c.input["todo"]["kind"] == "concern") {
        for edge in ["closed", "draft", "stale", "runtime"] {
            let mut input = case.input.clone();
            let task = &mut input["todo"];
            let mut want = Value::Null;
            match edge {
                "closed" => task["done_at"] = json!(NOW),
                "draft" => task["pr_status"]["draft"] = json!(true),
                "stale" => task["pr_status"]["checked_at"] = json!("2026-11-18T09:45:00Z"),
                _ => {
                    task["phase"] = json!("waiting");
                    task["wait_state"] = json!({"waiting_on":"external","wait_target":{"ref":"Event"}});
                    want = if task["supervision"]["state"] == "accepted" {
                        case.want.clone()
                    } else {
                        json!({"kind":"external_event","waiting_on":"Event"})
                    };
                }
            }
            edges.push(Case {
                name: format!("{}/{edge}", case.name),
                input,
                want,
                before_annotation: None,
            });
        }
    }
    rows.extend(edges);
    rows
}

#[test]
fn future_overlay_metadata_survives_until_filtering() {
    for case in overlays() {
        assert_eq!(timeline(&case.input), case.want, "{}", case.name);
        let mut display = case.input;
        display.as_object_mut().unwrap().remove("origin_format");
        let mut expected = case.want;
        if display["inputs"][0]["origin"] == "scheduled_task" {
            expected["inputs"][0]["origin"] = json!("scheduled");
        }
        assert_eq!(timeline(&display), expected, "{}", case.name);
    }
}

#[test]
fn an_open_concern_is_not_settled_by_delivery_or_acceptance() {
    for case in concerns() {
        assert_eq!(wait(&case.input), case.want, "{}", case.name);
    }
}

#[test]
fn historical_openings() {
    for case in history() {
        assert_eq!(timeline(&case.input), case.want, "{}", case.name);
    }
}

#[test]
fn child_reply_is_less_urgent_than_a_wait() {
    for case in reply_steps() {
        assert_eq!(wait(&case.input), case.want, "{}", case.name);
    }
}

fn compare(go: &Value, key: &str, cases: &[Case], project: fn(&Value) -> Value, errors: &mut Vec<String>) {
    let results = go[key].as_array().unwrap();
    assert_eq!(results.len(), cases.len());
    let before = errors.len();
    for (case, reference) in cases.iter().zip(results) {
        assert_eq!(reference, &case.want, "Go {key}: {}", case.name);
        let actual = project(&case.input);
        if actual != *reference {
            errors.push(format!("{}: Rust={actual}, Go={reference}", case.name));
        }
    }
    println!("Go {key}: {} cases; {} mismatches", cases.len(), errors.len() - before);
}

pub(super) fn check(go: &Value, history: &[Case], replies: &[Case], overlays: &[Case], concerns: &[Case]) {
    let mut errors = Vec::new();
    let mut differences = Vec::new();
    assert_eq!(go["historical"].as_array().unwrap().len(), history.len() * 2);
    for (i, case) in history.iter().enumerate() {
        let raw = &go["historical"][i * 2];
        let projected = &go["historical"][i * 2 + 1];
        if raw != projected {
            differences.push(case.name.as_str());
        }
        let actual = timeline(&case.input);
        let expected_raw = case.before_annotation.as_ref().unwrap_or(&case.want);
        if actual != *projected || *projected != case.want || raw != expected_raw {
            errors.push(format!(
                "{}: Rust={actual}, Go={projected}, raw={raw}, expected={}; expected_raw={expected_raw}",
                case.name, case.want
            ));
        }
    }
    compare(go, "replySteps", replies, wait, &mut errors);
    println!(
        "Review regressions: {} historical inputs (Go raw vs hub differences: {differences:?}), {} parent waits; {} mismatches",
        history.len(),
        replies.len(),
        errors.len()
    );
    compare(go, "overlays", overlays, timeline, &mut errors);
    compare(go, "concerns", concerns, wait, &mut errors);
    assert!(errors.is_empty(), "{}", errors.join("\n"));
    assert_eq!(
        differences.len(),
        21,
        "10 recovery/approval rows, 7 owner-level digests and 4 restored continuations"
    );
}
