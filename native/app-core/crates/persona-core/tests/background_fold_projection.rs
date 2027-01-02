//! Replay the unchanged Go/Web examples, then cross tool outcomes with earlier and later failures.
//! The trace contains requests only; reference readers never receive native answers or case names.

use std::collections::BTreeSet;

use persona_core::background_fold::{Input, project, project_json};
use serde_json::{Value, json};

const CASES: &str = include_str!("../../../../../spec/fixtures/background-fold/cases.json");
const MANIFEST: &str = include_str!("../../../tests/background_fold_manifest.json");

fn check(input: &Value, expected: Value) {
    if std::env::var_os("PERSONA_BACKGROUND_FOLD_TRACE").is_some() {
        println!("background-fold-input: {input}");
    }
    let round: Input = serde_json::from_value(input.clone()).unwrap();
    let actual = serde_json::to_value(project(&round).unwrap()).unwrap();
    assert_eq!(actual, expected, "{input}");
    let bridged: Value = serde_json::from_str(&project_json(&input.to_string()).unwrap()).unwrap();
    assert_eq!(bridged, actual);
    assert_eq!(actual["folds"], actual.get("lock").is_none());
    if let Some(marked) = actual.get("marked") {
        assert_eq!(actual["folds"], false);
        assert!(input["items"].as_array().unwrap().iter().any(|it| it["id"] == *marked));
    }
}

#[test]
fn all_shared_folds_locks_and_marks_in_order() {
    let doc: Value = serde_json::from_str(CASES).unwrap();
    let manifest: Value = serde_json::from_str(MANIFEST).unwrap();
    let names = manifest["names"].as_array().unwrap();
    let mut extra = manifest["additional_settled_locks"].as_object().unwrap().clone();
    let cases = doc["cases"].as_array().unwrap();
    assert_eq!(doc["version"], 1);
    assert_eq!(cases.len(), 20);
    assert_eq!(names.len(), 20);
    assert_eq!(
        names.iter().map(|v| v.as_str().unwrap()).collect::<BTreeSet<_>>().len(),
        20
    );
    assert_eq!(extra.len(), 2);
    for (case, name) in cases.iter().zip(names) {
        assert_eq!(&case["name"], name);
        let mut expected = json!({"folds": case["folds"].as_bool().unwrap()});
        // Go asserts only supplied locks. The other two non-folding reasons come from settled TimelineEntries.
        if let Some(lock) = case.get("lock") {
            expected["lock"] = lock.clone();
        } else if case["folds"] == false {
            expected["lock"] = extra.remove(name.as_str().unwrap()).unwrap();
        }
        if let Some(marked) = case.get("marked") {
            expected["marked"] = marked.clone();
        }
        check(&json!({"items":case["items"]}), expected);
        assert!(project_json(&case.to_string()).is_err(), "accepted answers for {name}");
    }
    assert!(extra.is_empty());
}

fn round(source: &str, body: Vec<Value>) -> Value {
    let mut opener =
        json!({"role":"user", "kind":"text", "source":{"kind":source,"title":"Daily check"}, "text":"Check status."});
    if source == "supervision" {
        opener["injected"] = json!({"kind":"system", "state":"supervise", "line":"Supervision"});
    } else if source == "patrol" {
        opener["injected"] = json!({"kind":"followup", "state":"daily", "line":"Daily check"});
    }
    let mut items = vec![opener];
    items.extend(body);
    for (i, item) in items.iter_mut().enumerate() {
        item["id"] = json!(format!("item-{}#0", i + 1));
        item["seq"] = json!(i + 1);
        item["ts"] = json!("2026-02-28T08:00:00Z");
    }
    json!({"items":items})
}

fn call(id: &str, name: &str, args: Value) -> Value {
    json!({"role":"assistant", "kind":"tool_use", "tool_use_id":id,"tool_name":name,"tool_input":args})
}

fn result(id: &str, text: &str, failed: bool) -> Value {
    json!({"role":"user", "kind":"tool_result", "tool_use_id":id, "text":text, "is_error":failed})
}

fn answer(text: &str, failed: bool) -> Value {
    json!({"role":"assistant", "kind":"text", "text":text, "is_error":failed})
}

fn notice(text: &str) -> Value {
    json!({"role":"system", "kind":"notice", "text":text})
}

fn verdict(lock: Option<&str>, marked: Option<usize>) -> Value {
    let mut expected = json!({"folds":lock.is_none()});
    if let Some(reason) = lock {
        expected["lock"] = json!(reason);
    }
    if let Some(index) = marked {
        expected["marked"] = json!(format!("item-{index}#0"));
    }
    expected
}

const FAILURE: &str = "failure_or_alert";
const OWNER: &str = "owner_content";
const PENDING: &str = "pending";
const UNKNOWN: &str = "unknown";
const NOISE: &str = "API Error: response encountered a generation error";

#[test]
fn bounded_earlier_failure_work_and_closing_item_priority() {
    let work = call("a", "Read", json!({}));
    let ok = result("a", "{}", false);
    let failed = result("a", "API Error: tool failed", true);
    let review = |args| call("a", "mcp__persona__task_review", args);
    let actions = [
        (vec![work.clone(), ok.clone()], None),
        (vec![work.clone(), failed.clone()], None),
        (
            vec![
                work.clone(),
                failed,
                call("b", "Read", json!({})),
                result("b", "ok", false),
            ],
            None,
        ),
        (vec![work], Some(UNKNOWN)),
        (
            vec![call(
                "a",
                "mcp__persona__ask_user",
                json!({"questions":[{"question":"Proceed?"}]}),
            )],
            Some(UNKNOWN),
        ),
        (vec![review(json!({"verdict":"accepted"})), ok.clone()], None),
        (vec![review(json!({"verdict":"needs_user"})), ok.clone()], Some(PENDING)),
        (
            vec![review(json!({"verdict":"accepted", "user_check":true})), ok.clone()],
            Some(PENDING),
        ),
        (vec![review(json!({"verdict":"future"})), ok.clone()], Some(UNKNOWN)),
        (
            vec![
                review(json!({"verdict":"parked"})),
                result("a", r#"{"owner_action":true}"#, false),
            ],
            Some(PENDING),
        ),
        (
            vec![
                review(json!({"verdict":"rework"})),
                result("a", r#"{"background":true}"#, false),
            ],
            None,
        ),
        (
            vec![
                call("a", "mcp__persona__supervision_finish", json!({"visibility":"user"})),
                ok.clone(),
            ],
            Some(OWNER),
        ),
        (vec![call("a", "urgent_call", json!({})), ok.clone()], Some(FAILURE)),
        (
            vec![call("a", "mcp__persona__notify_user", json!({"push_level":"P1"})), ok],
            None,
        ),
    ];
    let mut narration = answer("API Error: quoted in progress", false);
    narration["narration"] = json!(true);
    let mut refusal = notice("Request refused.");
    refusal["model_refusal"] = json!({"subtype":"model_refusal_no_fallback"});
    let tails = [
        (None, None),
        (Some(narration), None),
        (Some(notice("API 错误：529（正在重试）")), None), // i18n-ignore: transcript marker
        (Some(notice("API 错误：529（重试 10 次后放弃）")), Some(FAILURE)), // i18n-ignore: transcript marker
        (Some(notice("已中断")), Some(FAILURE)),           // i18n-ignore: transcript marker
        (Some(refusal), Some(FAILURE)),
        (Some(answer("Failed.", true)), Some(FAILURE)),
        (Some(answer("API Error: disconnected", false)), Some(FAILURE)),
        (
            Some(answer("You've hit your weekly limit · resets 6pm", false)),
            Some(FAILURE),
        ),
        (Some(answer("Prompt is too long.", false)), Some(FAILURE)),
        (
            Some(answer("Prompt is too long means the request did not fit.", false)),
            Some(OWNER),
        ),
        (Some(answer("The log mentions API Error: 500.", false)), Some(OWNER)),
        (Some(answer("Done.", false)), Some(OWNER)),
    ];
    let mut count = 0;
    for source in ["patrol", "scheduled_task", "conversation", "supervision"] {
        for early in [false, true] {
            for (work, boundary) in &actions {
                for (tail, outcome) in &tails {
                    let mut body = vec![answer("Checking.", early)];
                    body.extend_from_slice(work);
                    body.extend(tail.iter().cloned());
                    // A closing call, unlike later work, does not displace earlier prose.
                    // FormalReplies prefers that prose even if an error follows it.
                    let retained = !early && work[0]["tool_name"] == "mcp__persona__supervision_finish";
                    let marked = if retained && *outcome != Some(OWNER) {
                        Some(2)
                    } else {
                        outcome.map(|_| body.len() + 1).or(early.then_some(2))
                    };
                    let reason = match (*boundary, *outcome) {
                        (Some(OWNER), _) | (_, Some(OWNER)) => Some(OWNER),
                        (Some(PENDING), _) => Some(PENDING),
                        (Some(FAILURE), _) | (_, Some(FAILURE)) => Some(FAILURE),
                        _ if early => Some(FAILURE),
                        _ => *boundary,
                    };
                    check(&round(source, body), verdict(reason, marked));
                    count += 1;
                }
            }
        }
    }
    assert_eq!(count, 4 * 2 * 14 * 13);
}

#[test]
fn bounded_silent_disposition_never_suppresses_later_real_failures() {
    let mut count = 0;
    for tool in ["mcp__persona__supervision_finish", "mcp__persona__interaction_answer"] {
        for (receipt, failed, recorded) in [
            (r#"{"visibility":"silent"}"#, false, true),
            (r#"{"visibility":"silent"}"#, true, false),
            (r#"{"visibility":"silent","noop":true}"#, false, false),
            (r#"{"visibility":"silent","downgraded":true}"#, false, false),
            ("not a receipt", false, false),
        ] {
            for error in [false, true] {
                for resumed in [false, true] {
                    let clean = recorded && !error && !resumed;
                    let mut refusal = answer(NOISE, true);
                    refusal["model_refusal"] = json!({});
                    for (tail, noise) in [
                        (answer(NOISE, true), true),
                        (answer("No response returned.", true), true),
                        (answer("API Error: 503", true), false),
                        (notice("已中断"), false), // i18n-ignore: transcript marker
                        (refusal, false),
                    ] {
                        let mut body = vec![
                            call("a", "Read", json!({})),
                            result("a", "result", error),
                            call("b", tool, json!({"visibility":"silent"})),
                            result("b", receipt, failed),
                        ];
                        if resumed {
                            body.extend([call("c", "Read", json!({})), result("c", "ok", false)]);
                        }
                        body.push(tail);
                        let expected = if clean && noise {
                            verdict(None, None)
                        } else {
                            verdict(Some(FAILURE), Some(body.len() + 1))
                        };
                        check(&round("supervision", body), expected);
                        count += 1;
                    }
                }
            }
        }
    }
    assert_eq!(count, 2 * 5 * 2 * 2 * 5);
}

#[test]
fn missing_owner_receipts_veto_silent_completion_on_either_side_of_the_finish() {
    for (name, args) in [
        ("task_review", json!({"verdict":"accepted"})),
        ("task_review", json!({"verdict":"parked"})),
        ("task_review", json!({"verdict":"rework"})),
        ("task_plan", json!({})),
        ("ask_escalate", json!({})),
        ("Read", json!({})),
    ] {
        for action in [
            call("a", name, args.clone()),
            call(
                "a",
                "mcp__persona__persona_tool_call",
                json!({"name":name,"arguments":args}),
            ),
        ] {
            for position in 0..=2 {
                let mut body = vec![
                    call("b", "supervision_finish", json!({"visibility":"silent"})),
                    result("b", r#"{"visibility":"silent"}"#, false),
                ];
                body.insert(position, action.clone());
                check(&round("supervision", body.clone()), verdict(Some(UNKNOWN), None));
                body.push(answer(NOISE, true));
                // Ordinary unfinished work locks the round too, but only resumed work invalidates its finish.
                let expected = if name == "Read" && position < 2 {
                    verdict(Some(UNKNOWN), None)
                } else {
                    verdict(Some(FAILURE), Some(5))
                };
                check(&round("supervision", body), expected);
            }
        }
    }
}

#[test]
fn receipts_can_close_prose_but_unrelated_tools_cannot_silence_a_failure() {
    let close = call(
        "a",
        "persona_tool_call",
        json!({"name":"schedule_run_quiet", "arguments":{}}),
    );
    for (text, quiet) in [
        (r#"{"quiet":true,"status":"OK"}"#, true),
        ("\u{2003}{\"quiet\":true}\u{2003}", true),
        (r#"{"quiet":true,"ok":false}"#, false),
        (r#"{"quiet":true,"error":"unavailable"}"#, false),
        (r#"{"quiet":true,"quiet":true}"#, false),
        (r#"{"quiet":true,"extra":1,"extra":2}"#, false),
        (r#"Output: {"quiet":true}"#, false),
    ] {
        let input = round(
            "scheduled_task",
            vec![answer("Finished.", false), close.clone(), result("a", text, false)],
        );
        check(
            &input,
            if quiet {
                verdict(None, None)
            } else {
                verdict(Some(OWNER), Some(2))
            },
        );
    }
    for (tool, silent) in [
        ("persona.supervision_finish", true),
        ("mcp__other__supervision_finish", false),
    ] {
        let receipt = "Created At: 2026-02-28T08:00:00Z\nCompleted At: 2026-02-28T08:00:01Z\nOutput:\n{\"visibility\":\"silent\"}";
        let input = round(
            "supervision",
            vec![
                call("a", tool, json!({})),
                result("a", receipt, false),
                answer(NOISE, true),
            ],
        );
        check(
            &input,
            if silent {
                verdict(None, None)
            } else {
                verdict(Some(FAILURE), Some(4))
            },
        );
    }
}

#[test]
fn structured_origins_survive_a_pasted_owner_or_malformed_source() {
    for meta in [r#"{"author":"user"}"#, "{bad}"] {
        for source in ["conversation", "supervision", "injected_only"] {
            for failure in [false, true] {
                let body = if failure { vec![answer(NOISE, true)] } else { vec![] };
                let mut input = round(
                    if source == "conversation" {
                        source
                    } else {
                        "supervision"
                    },
                    body,
                );
                let first = &mut input["items"][0];
                if source == "injected_only" {
                    first.as_object_mut().unwrap().remove("source");
                }
                // The pasted block disallows inferring a level from text but cannot clear a structured source.
                // i18n-ignore: historical supervision template.
                first["text"] = json!(format!(
                    "<persona-context kind=\"message-source\">{meta}</persona-context>\n📋 督办：你派出去的任务有 1 个要你处理\n这是 Persona 的督办消息\n<persona-supervision level=\"user\" />"
                ));
                check(&input, verdict(failure.then_some(FAILURE), failure.then_some(2)));
            }
        }
    }
}

#[test]
fn only_an_adjacent_identified_quote_protects_a_canonical_relay() {
    // i18n-ignore: exact historical relay envelope from prompts.ParseRelaySource.
    let relay = concat!(
        "<persona-context kind=\"context\" title=\"来自对话「Example」\">",
        "这条消息不是用户本人发的，是 Persona 的另一段对话（s）用 conversation_send 发来的，第 1 跳（最多 4 跳）。\n",
        "按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 s；只是确认收到就不要回，免得两段对话来回发。</persona-context>\n"
    );
    let note = r#"<persona-context kind="note">Use kind="owner-request".</persona-context>"#;
    let quote = r#"<persona-context kind="owner-request" message_id="m">Please check.</persona-context>"#;
    for (prefix, is_relay, protected) in [
        (note.to_owned(), false, false),
        (quote.to_owned(), false, false),
        (relay.to_owned(), true, false),
        (format!("{relay}{quote}"), true, true),
        (format!("{relay}{note}{quote}"), true, false),
        (format!("{relay}{quote}").replace("id=\"m\"", "id=\"\""), true, false),
        (format!("{relay}{quote}").replace("发回 s", "发回 other"), false, false),
    ] {
        for explicit in [false, true] {
            for failure in [false, true] {
                let body = if failure { vec![answer(NOISE, true)] } else { vec![] };
                let mut input = round("conversation", body);
                if !explicit {
                    input["items"][0].as_object_mut().unwrap().remove("source");
                }
                input["items"][0]["text"] = json!(format!("{prefix}Check."));
                let automated = explicit || is_relay;
                let lock = if protected || !automated {
                    Some(OWNER)
                } else {
                    failure.then_some(FAILURE)
                };
                check(&input, verdict(lock, (automated && failure).then_some(2)));
            }
        }
    }
}

#[test]
fn a_refused_finish_without_visibility_vetoes_later_noise_suppression() {
    for tool in ["supervision_finish", "interaction_answer"] {
        for (receipt, denied) in [
            (r#"{"ok":true,"noop":true,"message":"End normally."}"#, true),
            (r#"{"downgraded":true}"#, true),
            (r#"{"visibility":null,"noop":true}"#, true),
            (r#"{"visibility":"silent","NOOP":true}"#, true),
            (r#"{"ok":true}"#, false),
        ] {
            let input = round(
                "supervision",
                vec![
                    call("a", tool, json!({})),
                    result("a", receipt, false),
                    call("b", "supervision_finish", json!({})),
                    result("b", r#"{"visibility":"silent"}"#, false),
                    answer(NOISE, true),
                ],
            );
            check(&input, verdict(denied.then_some(FAILURE), denied.then_some(6)));
        }
    }
}

#[test]
fn unpaired_quiet_calls_cannot_retire_a_closing_answer() {
    let paired = [
        call("a", "schedule_run_quiet", json!({})),
        result("a", r#"{"quiet":true}"#, false),
    ];
    for name in ["schedule_run_quiet", "persona_tool_call"] {
        let open = call("b", name, json!({"name":"schedule_run_quiet", "arguments":{}}));
        for at in 1..=3 {
            let mut body = vec![answer("Finished.", false), paired[0].clone(), paired[1].clone()];
            body.insert(at, open.clone());
            check(&round("scheduled_task", body), verdict(Some(OWNER), Some(2)));
        }
    }
    // An unrelated open command locks the round, but does not invalidate the quiet receipt.
    let mut body = vec![call("b", "read_file", json!({})), answer("Finished.", false)];
    body.extend(paired);
    check(&round("scheduled_task", body), verdict(Some(UNKNOWN), None));
}

#[test]
fn legacy_supervision_uses_the_first_level_of_a_complete_template() {
    // i18n-ignore: exact historical supervision heading and provenance marker.
    let header = "📋 督办：你派出去的任务有 1 个要你处理\n这是 Persona 的督办消息\n";
    let user = r#"<persona-supervision level="user" />"#;
    let info = r#"<persona-supervision level="info" />"#;
    for (text, owner) in [
        (format!("{header}{user}\t\r\n{info}"), true),
        (
            format!("<persona-context kind=\"note\">Note</persona-context>\n{header}{user}"),
            true,
        ),
        (format!("{header}{info}\n{user}"), false),
        (format!("{header}Quoted: {user}"), false),
        (format!("Ordinary text\n{user}"), false),
    ] {
        for failure in [false, true] {
            let body = if failure { vec![answer(NOISE, true)] } else { vec![] };
            let mut input = round("supervision", body);
            input["items"][0]["text"] = json!(text);
            let routine = verdict(failure.then_some(FAILURE), failure.then_some(2));
            check(&input, routine.clone()); // Explicit injection metadata wins over the text.
            input["items"][0].as_object_mut().unwrap().remove("injected");
            check(&input, if owner { verdict(Some(OWNER), None) } else { routine });
        }
    }
}

#[test]
fn incomplete_dispatch_prevents_both_quiet_paths_even_for_an_ordinary_tool() {
    for dispatcher in ["persona_tool_call", "mcp__persona__persona_call", "read_file"] {
        for clip in ["full_size", "stored", "marker", "result", "complete", "unpaired"] {
            let args = if clip == "marker" {
                json!({"zz_persona_clipped":true})
            } else {
                json!({})
            };
            let wrapped = dispatcher != "read_file";
            let mut use_item = call(
                "a",
                dispatcher,
                if wrapped {
                    json!({"name":"read_file","arguments":args})
                } else {
                    args
                },
            );
            let mut output = result("a", "{}", false);
            match clip {
                "full_size" => use_item["full_size"] = json!(4096),
                "stored" | "unpaired" => use_item["stored"] = json!({"complete":false}),
                "result" => output["stored"] = json!({"complete":false}),
                _ => (),
            }
            let mut body = vec![use_item];
            if clip != "unpaired" {
                body.push(output);
            }
            let incomplete = (clip == "unpaired").then_some(UNKNOWN);
            let veto = wrapped && !matches!(clip, "result" | "complete");
            // The envelope vetoes suppression, not the ordinary action's fold eligibility.
            check(&round("scheduled_task", body.clone()), verdict(incomplete, None));
            let mut silent = body.clone();
            silent.extend([
                call("b", "supervision_finish", json!({})),
                result("b", r#"{"visibility":"silent"}"#, false),
                answer(NOISE, true),
            ]);
            let mark = silent.len() + 1;
            check(
                &round("supervision", silent),
                if veto {
                    verdict(Some(FAILURE), Some(mark))
                } else {
                    verdict(incomplete, None)
                },
            );
            let answer_id = body.len() + 2;
            body.extend([
                answer("Finished.", false),
                call("b", "schedule_run_quiet", json!({})),
                result("b", r#"{"quiet":true}"#, false),
            ]);
            check(
                &round("scheduled_task", body),
                if veto {
                    verdict(Some(OWNER), Some(answer_id))
                } else {
                    verdict(incomplete, None)
                },
            );
        }
    }
}

#[test]
fn persisted_legacy_sources_must_match_the_managers_delivery() {
    for (id, kind, relay, bound) in [
        ("persona-a2a-probe", "conversation", "persona-a2a-probe", true),
        ("persona-a2a-probe", "conversation", "persona-a2a-stale", false),
        ("persona-a2a-probe", "conversation", "", false),
        ("persona-a2a-probe", "supervision", "persona-a2a-probe", false),
        ("segment-once:relay-s", "supervision", "relay-s", true),
        ("segment-once:relay-s", "supervision", "", true),
        ("segment-once:relay-s", "supervision", "relay-old", false),
        ("segment-once:relay-s", "conversation", "relay-s", false),
        ("normal-id", "supervision", "normal-id", false),
        ("segment-once:fake", "supervision", "fake", false),
    ] {
        for control in ["plain", "from", "quoted", "sentinel"] {
            for failure in [false, true] {
                let mut input = round("conversation", if failure { vec![answer(NOISE, true)] } else { vec![] });
                let first = &mut input["items"][0];
                first.as_object_mut().unwrap().remove("source");
                first["client_msg_id"] = json!(id);
                let mut source = json!({"kind":kind,"relay_id":relay});
                match control {
                    "from" => first["from"] = json!("peer"),
                    "quoted" => source["owner_quoted"] = json!(true),
                    "sentinel" => source["author"] = json!("user"),
                    _ => (),
                }
                first["text"] = json!(format!(
                    r#"<persona-context kind="message-source">{source}</persona-context>Check."#
                ));
                let expected = if bound && control == "plain" {
                    verdict(failure.then_some(FAILURE), failure.then_some(2))
                } else {
                    verdict(Some(OWNER), None)
                };
                check(&input, expected);
            }
        }
    }
}

#[test]
fn clipped_closing_calls_cannot_prove_clean_supervision_without_a_receipt() {
    for tool in ["supervision_finish", "schedule_run_quiet", "Read", "interaction_answer"] {
        for clipping in ["none", "stored", "size", "marker"] {
            let mut first = call("earlier", tool, json!({}));
            match clipping {
                "stored" => first["stored"] = json!({"complete":false}),
                "size" => first["full_size"] = json!(123),
                "marker" => first["tool_input"] = json!({"zz_persona_clipped":true}),
                _ => (),
            }
            let input = round(
                "supervision",
                vec![
                    first,
                    call("close", "supervision_finish", json!({"visibility":"silent"})),
                    result("close", r#"{"visibility":"silent"}"#, false),
                    answer(NOISE, true),
                ],
            );
            let attempt = matches!(
                (tool, clipping),
                ("supervision_finish", "stored" | "size" | "marker") | ("schedule_run_quiet", "stored" | "size")
            );
            check(
                &input,
                if attempt {
                    verdict(Some(FAILURE), Some(5))
                } else {
                    verdict(Some(UNKNOWN), None)
                },
            );
        }
    }
}

#[test]
fn bound_subscribed_notices_protect_even_an_injected_followup() {
    for relay in ["relay-a", "relay-old", ""] {
        for subscribed in [true, false] {
            for failure in [false, true] {
                let mut input = round("conversation", if failure { vec![answer(NOISE, true)] } else { vec![] });
                let first = &mut input["items"][0];
                first.as_object_mut().unwrap().remove("source");
                first["client_msg_id"] = json!("segment-once:relay-a");
                let source = json!({"kind":"notice","relay_id":relay,"owner_subscribed":subscribed});
                first["text"] = json!(format!(
                    "<persona-context kind=\"message-source\">{source}</persona-context>\n⏰ Run（定时任务）\nCheck." // i18n-ignore: legacy wire template
                ));
                let expected = if subscribed && relay == "relay-a" {
                    verdict(Some(OWNER), None)
                } else {
                    verdict(failure.then_some(FAILURE), failure.then_some(2))
                };
                check(&input, expected);
            }
        }
    }
}

#[test]
fn legacy_reactions_bind_both_ids_and_never_grant_a_fold() {
    for (id, relay, reaction, bound) in [
        ("segment-once:relay-a", "relay-a", "relay-a", true),
        ("segment-once:relay-a", "relay-a", "relay-b", false),
        ("segment-once:relay-a", "relay-a", "", false),
        ("segment-once:relay-a", "relay-b", "relay-b", false),
        ("segment-once:relay-a", "", "relay-a", false),
        ("segment-once:sched-a", "sched-a", "sched-a", false),
        ("app", "app", "app", false),
        ("", "relay-a", "relay-a", true),
        ("", "relay-a", "relay-b", false),
    ] {
        let source = json!({"kind":"reaction","relay_id":relay,"reaction_id":reaction});
        // TimelineEntries has no class for a reaction without a silent reaction receipt.
        check_segment(id, source, bound, UNKNOWN);
    }
}

#[test]
fn legacy_schedules_supply_display_provenance_but_not_fold_authority() {
    for kind in ["patrol", "followup", "scheduled_task"] {
        for (id, relay, bound) in [
            ("segment-once:sched-a", "sched-a", true),
            ("segment-once:sched-a", "", true),
            ("segment-once:sched-a", "sched-b", false),
            ("segment-once:relay-a", "relay-a", false),
            ("app", "app", false),
        ] {
            // StructuredItemSource recognizes the delivery for display; raw ItemSource does not.
            check_segment(id, json!({"kind":kind,"relay_id":relay,"title":"Run"}), bound, OWNER);
        }
        // A real follow-up template already supplies its own authorization (prompts.ParseInjected).
        for failure in [false, true] {
            let mut input = round("conversation", if failure { vec![answer(NOISE, true)] } else { vec![] });
            let first = &mut input["items"][0];
            first.as_object_mut().unwrap().remove("source");
            first["client_msg_id"] = json!("segment-once:sched-a");
            let source = json!({"kind":kind,"relay_id":"sched-a"});
            first["text"] = json!(format!(
                "<persona-context kind=\"message-source\">{source}</persona-context>\n⏰ Run（定时任务）\nCheck." // i18n-ignore: legacy wire template
            ));
            check(&input, verdict(failure.then_some(FAILURE), failure.then_some(2)));
        }
    }
}

#[test]
fn structured_display_changes_only_a_missing_scheduler_failure_mark() {
    for body in [
        vec![answer("Done", false)],
        vec![answer(NOISE, true), answer("Recovered", false)],
    ] {
        let mut input = round("conversation", body);
        let first = &mut input["items"][0];
        first.as_object_mut().unwrap().remove("source");
        first["client_msg_id"] = json!("segment-once:sched-a");
        first["text"] = json!(
            r#"<persona-context kind="message-source">{"kind":"patrol","relay_id":"sched-a"}</persona-context>Run."#
        );
        for display in ["raw", "structured"] {
            input["display"] = json!(display);
            check(&input, verdict(Some(OWNER), None));
        }
        for bad in [json!("future"), json!({"structured":null}), json!(true)] {
            input["display"] = bad;
            assert!(project_json(&input.to_string()).is_err());
        }
    }
}

fn check_segment(id: &str, source: Value, bound: bool, lock: &str) {
    for control in [
        "plain",
        "peer",
        "owner_quoted",
        "owner_subscribed",
        "sentinel",
        "explicit",
    ] {
        for failure in [false, true] {
            let mut input = round("conversation", if failure { vec![answer(NOISE, true)] } else { vec![] });
            let first = &mut input["items"][0];
            first.as_object_mut().unwrap().remove("source");
            first["client_msg_id"] = json!(id);
            let mut meta = source.clone();
            match control {
                "peer" => first["from"] = json!("other"),
                "owner_quoted" | "owner_subscribed" => meta[control] = json!(true),
                "sentinel" => meta["author"] = json!("user"),
                "explicit" => first["source"] = json!({"kind":"conversation","owner_quoted":true}),
                _ => (),
            }
            first["text"] = json!(format!(
                r#"<persona-context kind="message-source">{meta}</persona-context>Run."#
            ));
            let display = bound && control == "plain";
            let expected = verdict(
                Some(if display { lock } else { OWNER }),
                (display && failure).then_some(2),
            );
            if matches!(source["kind"].as_str(), Some("patrol" | "followup" | "scheduled_task")) {
                // Raw FormalReplies never consults StructuredItemSource. The optional display
                // replay may recover a failure on that same input, not relax its lock.
                check(&input, verdict(Some(OWNER), None));
                input["display"] = json!("structured");
            }
            check(&input, expected);
        }
    }
}

#[test]
fn ordinary_app_and_peer_messages_never_inherit_a_leading_source() {
    for (attr, identity, automated) in [
        ("kind", None, true),
        ("otherkind", None, false),
        ("kind", Some("from"), false),
        ("kind", Some("client_msg_id"), false),
    ] {
        let mut input = round("followup", vec![answer(NOISE, true)]);
        let first = &mut input["items"][0];
        first.as_object_mut().unwrap().remove("source");
        first["text"] = json!(format!(
            r#"<persona-context {attr}="message-source">{{"kind":"supervision"}}</persona-context>Check."#
        ));
        if let Some(key) = identity {
            first[key] = json!("ordinary");
        }
        check(
            &input,
            if automated {
                verdict(Some(FAILURE), Some(2))
            } else {
                verdict(Some(OWNER), None)
            },
        );
    }
}

#[test]
fn a_legacy_prompt_cannot_override_a_persisted_owner_boundary() {
    // i18n-ignore: this scheduled run is a valid legacy prompt only without owner protection.
    let run = "⏰ Check（定时任务）\nContinue.";
    for source in [
        json!({"kind":"conversation", "owner_quoted":true}),
        json!({"kind":"supervision", "owner_subscribed":true}),
        json!({"kind":"supervision", "owner_quoted":"bad"}),
        json!({"author":"user"}),
    ] {
        for failure in [false, true] {
            let body = if failure { vec![answer(NOISE, true)] } else { vec![] };
            let mut input = round("followup", body);
            input["items"][0].as_object_mut().unwrap().remove("source");
            input["items"][0]["text"] = json!(format!(
                "<persona-context kind=\"message-source\">{source}</persona-context>\n{run}"
            ));
            check(&input, verdict(Some(OWNER), None));
        }
    }
}

#[test]
fn legacy_continuations_protect_the_round_but_keep_automated_failure_marks() {
    // i18n-ignore: exact wire templates from prompts.ParseInjected, including older wake-ups.
    for head in [
        "<persona-limit-continue />",
        "<persona-limit-fallback />",
        r#"<persona-wake>{"title":"Ready"}</persona-wake>"#,
        r#"<persona-wake>{"title":""}</persona-wake>"#,
        "⏰（Persona 叫你接着做）订阅的用量额度已经重置了",
        "⏰（Persona 叫醒你，第 1 次）你上一轮停下时说在等「Ready」",
    ] {
        for failure in [false, true] {
            let body = if failure { vec![answer(NOISE, true)] } else { vec![] };
            let mut input = round("followup", body);
            input["items"][0]["text"] = json!(format!("{head}\nContinue."));
            let expected = verdict(Some(OWNER), failure.then_some(2));
            check(&input, expected.clone());
            input["items"][0].as_object_mut().unwrap().remove("source");
            check(&input, expected);
        }
    }
    for text in [
        "<persona-limit-continue />",
        "<persona-limit-fallback />\n  ",
        "<persona-wake>{\"title\": \"Ready\"}</persona-wake>\nBody",
        "<persona-wake>{\"title\":\"A\",\"title\":\"B\"}</persona-wake>\nBody",
        "<persona-wake>{\"title\":\"a&b\"}</persona-wake>\nBody",
    ] {
        let mut input = round("followup", vec![]);
        input["items"][0]["text"] = json!(text);
        check(&input, verdict(None, None));
    }
}

#[test]
fn owner_provenance_and_incomplete_actions_stay_visible() {
    let work = vec![
        call("a", "mcp__persona__task_review", json!({"verdict":"accepted"})),
        result("a", "{}", false),
    ];
    for key in ["owner_quoted", "owner_subscribed"] {
        let mut input = round("conversation", work.clone());
        input["items"][0]["source"][key] = json!(true);
        check(&input, verdict(Some(OWNER), None));
    }
    let mut plain = round("patrol", work.clone());
    plain["items"][0].as_object_mut().unwrap().remove("source");
    plain["items"][0].as_object_mut().unwrap().remove("injected");
    check(&plain, verdict(Some(OWNER), None));
    for index in [1, 2] {
        let mut clipped = round("scheduled_task", work.clone());
        clipped["items"][index]["stored"] = json!({"complete":false});
        check(&clipped, verdict(Some(UNKNOWN), None));
    }
    let mut marked = round("patrol", work);
    marked["items"][1]["supervision_user"] = json!(true);
    check(&marked, verdict(Some(OWNER), Some(2)));
}

#[test]
fn cutoffs_are_anchored_and_prose_is_not_an_error() {
    for (text, lock) in [
        ("You’ve hit your session limit · resets 6pm", FAILURE),
        ("You've hit your target. The limit is unchanged.", OWNER),
        ("You've hit your unlimited allowance.", OWNER),
        ("Prompt is too long · automatic compaction failed: full", FAILURE),
        (
            "Prompt is too long · automatic compaction failed in the example.",
            OWNER,
        ),
        ("Individual quota reached", FAILURE),
        ("Request inline media budget exceeded: 26000000 > 25165824", OWNER),
        (
            "Request inline media budget exceeded: request media exceeds limit 25165824",
            FAILURE,
        ),
        ("mediaresolve: inline media budget exceeded", FAILURE),
        (
            "resolving message[1] media: mediaresolve: request media exceeds limit 25165824",
            FAILURE,
        ),
        (
            "pre-invocation hook: context summarization: mediaresolve: request inline media budget exceeded",
            FAILURE,
        ),
        ("I saw mediaresolve: request inline media budget exceeded", OWNER),
        ("API Error: 500", FAILURE),
        ("Please run /login · API Error: 403", FAILURE),
        ("The 'sample' model is not supported when using this account", FAILURE),
        (
            "This conversation was compacted natively by a client. Compaction is sealed to that account.",
            FAILURE,
        ),
    ] {
        check(
            &round("conversation", vec![answer(text, false)]),
            verdict(Some(lock), Some(2)),
        );
    }
}

#[test]
fn legacy_plan_start_evidence_vetoes_only_the_silent_noise_exception() {
    for (text, alert) in [
        (r#"{"needs_start":true}"#, true),
        (r#"{"state":"open"}"#, true),
        ("Plan sample needs the user's Start to continue.", true),
        (
            "Created At: 2026-02-28T08:00:00Z\nCompleted At: 2026-02-28T08:00:01Z\nOutput:\n{\"state\":\"open\"}",
            true,
        ),
        (r#"{"state":"started"}"#, false),
        (r#"{"needs_start":false}"#, false),
        ("The log says Plan sample needs the user's Start.", false),
    ] {
        let mut work = vec![
            call("a", "mcp__persona__task_plan", json!({})),
            result("a", text, false),
        ];
        check(&round("supervision", work.clone()), verdict(None, None));
        work.extend([
            call("b", "supervision_finish", json!({"visibility":"silent"})),
            result("b", r#"{"visibility":"silent"}"#, false),
            answer(NOISE, true),
        ]);
        check(
            &round("supervision", work.clone()),
            if alert {
                verdict(Some(FAILURE), Some(6))
            } else {
                verdict(None, None)
            },
        );
        work[0]["tool_name"] = json!("Read");
        check(&round("supervision", work), verdict(None, None));
    }
}

#[test]
fn legacy_untitled_followup_marks_the_answer_even_when_it_cannot_fold() {
    for (failed, reason) in [(true, FAILURE), (false, OWNER)] {
        let mut input = round("followup", vec![answer("Report.", failed)]);
        input["items"][0]["source"] = json!({"kind":"followup"});
        check(&input, verdict(Some(reason), Some(2)));
        input["items"][0]["source"]["owner_quoted"] = json!(true);
        check(&input, verdict(Some(OWNER), None));
    }
}

#[test]
fn legacy_dispatcher_rejects_duplicate_keys_before_value_projection() {
    let input = round(
        "supervision",
        vec![
            call("a", "persona_tool_call", json!("envelope")),
            result("a", "{}", false),
            call("b", "supervision_finish", json!({"visibility":"silent"})),
            result("b", r#"{"visibility":"silent"}"#, false),
            answer(NOISE, true),
        ],
    );
    for envelope in [
        r#"{"name":"ask_user","name":"read_file"}"#,
        r#"{"name":"ask_user","n\u0061me":"read_file"}"#,
        r#"{"name":"supervision_finish","arguments":{"visibility":"user"},"arguments":{}}"#,
    ] {
        let raw = input.to_string().replace("\"envelope\"", envelope);
        assert!(project_json(&raw).is_err(), "accepted ambiguous dispatch: {raw}");
    }
}

#[test]
fn malformed_or_ambiguous_rounds_never_authorize_folding() {
    for raw in [
        "",
        "not JSON",
        "[]",
        "{}",
        r#"{"items":null}"#,
        r#"{"items":[]}"#,
        r#"{"items":[[]]}"#,
    ] {
        assert!(project_json(raw).is_err(), "{raw}");
    }
    let good = round("patrol", vec![call("a", "Read", json!({})), result("a", "ok", false)]);
    for (row, key, value) in [
        (0, "id", json!(" ")),
        (0, "source", json!(["patrol"])),
        (0, "ts", json!("yesterday")),
        (1, "role", json!(false)),
        (1, "id", json!("item-1#0")),
        (1, "tool_use_id", json!(null)),
        (2, "seq", json!(0)),
        (2, "seq", json!(1)),
        (2, "tool_use_id", json!("other")),
        (2, "is_error", json!(1)),
        (2, "wake", json!(true)),
        (2, "model_refusal", json!([])),
    ] {
        let mut bad = good.clone();
        bad["items"][row][key] = value;
        assert!(project_json(&bad.to_string()).is_err(), "{bad}");
    }
    for duplicate in 0..3 {
        let mut bad = good.clone();
        let mut last = good["items"][duplicate].clone();
        last["id"] = json!("next");
        last["seq"] = json!(4);
        bad["items"].as_array_mut().unwrap().push(last);
        assert!(project_json(&bad.to_string()).is_err(), "{bad}");
    }
}

#[test]
fn incomplete_actions_block_even_if_the_result_is_an_error() {
    let mut checked = 0;
    for tool in [
        "task_review",
        "ask_user",
        "task_plan",
        "ask_escalate",
        "approval",
        "approve",
        "decision",
        "ask_decision",
        "ui_confirm",
        "request_plan",
        "plan_start",
        "custom_decision",
        "tool_approval",
    ] {
        for wrapped in [false, true] {
            for clip in ["input", "stored", "output", "size"] {
                let mut args = json!({"verdict":"accepted"});
                if clip == "input" {
                    args["extra"] = json!([{"zz_persona_clipped":true}]);
                }
                let mut action = if wrapped {
                    call(
                        "a",
                        "mcp__persona__persona_tool_call",
                        json!({"name":tool,"arguments":args}),
                    )
                } else {
                    call("a", tool, args)
                };
                let mut receipt = result("a", "{}", true);
                match clip {
                    "stored" => action["stored"] = json!({"complete":false}),
                    "output" => receipt["text"] = json!(r#"{"zz_persona_clipped":true}"#),
                    "size" => receipt["full_size"] = json!(4096),
                    _ => (),
                }
                check(&round("patrol", vec![action, receipt]), verdict(Some(UNKNOWN), None));
                checked += 1;
            }
        }
    }
    assert_eq!(checked, 13 * 2 * 4);
    for args in [
        Value::Null,
        json!([]),
        json!(false),
        json!("no verdict"),
        json!({"verdict":"accepted", "details":{"zz_persona_clipped":true}}),
    ] {
        check(
            &round(
                "patrol",
                vec![call("a", "mcp__persona__task_review", args), result("a", "{}", false)],
            ),
            verdict(Some(UNKNOWN), None),
        );
    }
}

#[test]
fn a_silent_finish_needs_an_unambiguous_internal_review_receipt_to_retire_noise() {
    for (text, clean) in [
        (r#"{"background":false,"background":true}"#, false),
        (r#"{"background":true,"x":1,"x":2}"#, false),
        (r#"{"background":true,"error":"   "}"#, true),
        (r#"{"background":true,"error":null}"#, false),
        (r#"{"background":true}"#, true),
    ] {
        let input = round(
            "supervision",
            vec![
                call("a", "mcp__persona__task_review", json!({"verdict":"accepted"})),
                result("a", text, false),
                call("b", "mcp__persona__supervision_finish", json!({"visibility":"silent"})),
                result("b", r#"{"visibility":"silent"}"#, false),
                answer(NOISE, true),
            ],
        );
        check(
            &input,
            if clean {
                verdict(None, None)
            } else {
                verdict(Some(FAILURE), Some(6))
            },
        );
    }
}

#[test]
fn review_escalation_survives_ambiguous_background_evidence() {
    // A duplicate key cannot prove a quiet finish. It must not erase an explicit owner request either.
    for (tool, verdict, receipt) in [
        (
            "mcp__persona__task_review",
            "rework",
            r#"{"x":1,"x":2,"needs_user":true}"#,
        ),
        (
            "mcp__persona__task_review",
            "parked",
            r#"{"x":1,"x":2,"owner_action":true}"#,
        ),
        ("mcp_persona_01234567_task_review", "needs_user", "{}"),
        ("mcp_persona_task_review", "needs_user", "{}"),
        ("default_api:mcp(persona/task_review)", "needs_user", "{}"),
    ] {
        let input = round(
            "supervision",
            vec![call("a", tool, json!({"verdict":verdict})), result("a", receipt, false)],
        );
        let decision: Value = serde_json::from_str(&project_json(&input.to_string()).unwrap()).unwrap();
        assert_eq!(decision, json!({"folds":false,"lock":"pending"}), "{input}");
    }
    for other in [
        "mcp_persona_a2a_task_review",
        "mcp__other__task_review",
        "mcp(other/task_review)",
    ] {
        let input = round(
            "patrol",
            vec![
                call("a", other, json!({"verdict":"needs_user"})),
                result("a", "{}", false),
            ],
        );
        check(&input, verdict(None, None));
    }
}

#[test]
fn only_exact_legacy_escalations_or_strict_internal_receipts_fold() {
    // The settled Go reader and Web's strictInternalEscalate accept both historical sentences.
    // Web's ordinary raw chat reader uses only the looser JSON background flag instead.
    for (text, internal) in [
        ("The card went one level up its custody chain, to conv-1.", true),
        ("The card went one level up its custody chain, to conv-1. More.", false),
        (
            "1 card(s) of task t1 went one level up, to conv-1, with your reason; the owner is not asked. Tell the main conversation how it ends with conversation_send when that matters.",
            true,
        ),
        (r#"{"background":true,"message":null}"#, false),
        (r#"{"background":true,"message":"accepted"}"#, true),
        ("\u{2003}{\"background\":true}\u{2003}", true),
        (" The card went one level up its custody chain, to conv-1.", false),
    ] {
        let input = round(
            "patrol",
            vec![
                call("a", "mcp__persona__ask_escalate", json!({})),
                result("a", text, false),
            ],
        );
        let actual: Value = serde_json::from_str(&project_json(&input.to_string()).unwrap()).unwrap();
        assert_eq!(actual, verdict((!internal).then_some(PENDING), None), "{text}");
    }
}
