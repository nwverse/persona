//! The manifest pins case names, never answers. Only the projection inputs cross the boundary.
use std::collections::BTreeSet;

use persona_core::{REPLAY_LIMIT, question_review, runtime_policy_rotation, task_repositories};
use serde_json::{Value, json};

type Reader = fn(&str) -> Result<String, &'static str>;
const REPOS: Reader = task_repositories::project_json;
const REVIEW: Reader = question_review::project_json;
const ROTATE: Reader = runtime_policy_rotation::project_json;
const CONTRACT: &str = include_str!("../../../../../spec/fixtures/task-repositories/contract.json");
const LINKS: &str = include_str!("../../../../../spec/fixtures/task-repositories/link-validation.json");
const QUESTIONS: &str = include_str!("../../../../../spec/fixtures/question-review/review.json");
const POLICIES: &str = include_str!("../../../../../spec/fixtures/runtime-policy-rotation/cases.json");

fn read(raw: &str) -> Value {
    serde_json::from_str(raw).unwrap()
}
fn project(reader: Reader, input: &Value) -> Value {
    read(&reader(&input.to_string()).unwrap())
}
fn repo(operation: &str, input: Value) -> Value {
    project(REPOS, &json!({"operation":operation,"input":input}))
}
fn selection(contract: &Value) -> Value {
    json!({"manager":"assistant","todo_id":"todo_example","snapshot_revision":contract["snapshot_revision"],
        "catalog":contract["catalog"],"input":contract["input"],"selected":contract["selected"]})
}
fn policy(running: &Value, sending: &Value) -> Value {
    json!({"running":running,"sending":sending,"caps":{"supervision_policy_rotates":true},"assistant":true,"carries_policy":true})
}

#[test]
fn every_named_case_matches_the_entire_expected_object() {
    let manifest = read(include_str!("../../../tests/task_review_manifest.json"));
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    let questions = read(QUESTIONS);
    assert_eq!(questions["schema_version"], 1);
    for (kind, reader, cases, count) in [
        ("task_repositories", REPOS, &read(LINKS), 15),
        ("question_review", REVIEW, &questions["cases"], 8),
        ("runtime_policy_rotation", ROTATE, &read(POLICIES)["cases"], 9),
    ] {
        let rows = cases.as_array().unwrap();
        let names: Vec<_> = rows.iter().map(|r| r["name"].as_str().unwrap()).collect();
        assert_eq!(names.len(), count);
        assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), count);
        assert_eq!(manifest[kind], json!(names));
        for row in rows {
            let (input, expected) = match kind {
                "task_repositories" => {
                    let links =
                        json!({"provider":row["provider"],"repository_url":row["repository_url"],"links":row["links"]});
                    let want = if row["valid"].as_bool().unwrap() {
                        json!({"valid":true,"links":row["expected"]})
                    } else {
                        json!({"valid":false,"error":row["error"]})
                    };
                    assert_eq!(repo("draft", links.clone()), want);
                    (json!({"operation":"links","input":links}), want)
                }
                "question_review" => (row["input"].clone(), row["expected"].clone()),
                _ => (
                    policy(&row["running"], &row["sending"]),
                    json!({"running_text":row["running_text"],
                    "sending_text":row["sending_text"],"rotates":row["rotates"]}),
                ),
            };
            assert_eq!(project(reader, &input), expected, "{kind}/{}", row["name"]);
            assert!(reader(&row.to_string()).is_err());
        }
    }
}

#[test]
fn shared_repository_identities_aliases_paths_and_refs() {
    let remotes = read(include_str!("../../../../../spec/fixtures/repository-remotes.json"));
    for group in ["valid", "invalid"] {
        for sample in remotes[group].as_array().unwrap() {
            let url = format!(
                "{}{}",
                sample["prefix"].as_str().unwrap_or(""),
                sample["url"].as_str().unwrap()
            );
            let input = json!({"provider":sample["provider"],"repository_url":url});
            assert_eq!(repo("identity", input), sample["identity"], "{url}");
        }
    }
    let c = read(CONTRACT);
    assert_eq!(c["schema_version"], 1);
    for (group, valid, count) in [("valid", true, 4), ("invalid", false, 9)] {
        let aliases = c["aliases"][group].as_array().unwrap();
        assert_eq!(aliases.len(), count);
        for alias in aliases {
            assert_eq!(repo("alias", json!({"alias":alias})), valid);
            for n in -1..=3 {
                for layout in ["root", "container", "future"] {
                    let want = match layout {
                        "root" if n == 1 => json!("."),
                        "container" if n > 0 && valid && alias != "" => alias.clone(),
                        _ => Value::Null,
                    };
                    let query = json!({"alias":alias,"layout":layout,"count":n});
                    assert_eq!(repo("layout", query.clone()), want);
                    let draft = if layout == "container" && valid && alias != "" {
                        alias.clone()
                    } else {
                        want
                    };
                    assert_eq!(repo("draft_layout", query), draft);
                }
            }
        }
    }
    assert_eq!(c["refs"].as_array().unwrap().len(), 5);
    for reference in c["refs"].as_array().unwrap() {
        assert_eq!(&repo("ref", reference.clone()), reference);
    }
    for kind in ["branch", "tag", "ref"] {
        for bad in [
            "two words",
            ".bad",
            "bad.lock",
            "bad/",
            "@{x",
            "a..b",
            "a\u{85}b",
            "a:b",
            "a?b",
            "x~y",
            "x^y",
        ] {
            assert_eq!(
                repo("ref", json!({"kind":kind,"value":format!("refs/{bad}")})),
                Value::Null
            );
        }
    }
    for n in [39, 40, 41, 63, 64, 65] {
        let normalized = repo("ref", json!({"kind":"commit","value":"A".repeat(n)}));
        assert_eq!(!normalized.is_null(), n == 40 || n == 64);
        if !normalized.is_null() {
            assert_eq!(normalized["value"], "a".repeat(n));
        }
    }
}

#[test]
fn snapshot_freezes_only_selected_physical_inputs_in_go_order() {
    let c = read(CONTRACT);
    let original = selection(&c);
    let expected = json!({"snapshot_revision":c["snapshot_revision"], "canonical_snapshot_payload":c["canonical_snapshot_payload"],
        "snapshot_digest":c["snapshot_digest"]});
    assert_eq!(repo("snapshot", original.clone()), expected);
    for bits in 0..32 {
        let mut request = original.clone();
        request["snapshot_revision"] = json!(bits);
        if bits & 1 != 0 {
            request["input"][0]["links"] = json!([]);
        }
        if bits & 2 != 0 {
            request["input"].as_array_mut().unwrap().reverse();
        }
        if bits & 4 != 0 {
            request["catalog"]["repositories"].as_array_mut().unwrap().reverse();
        }
        if bits & 8 != 0 {
            request["selected"].as_array_mut().unwrap().reverse();
        }
        if bits & 16 != 0 {
            request["catalog"]["revision"] = json!(8);
        }
        let got = repo("snapshot", request);
        assert_eq!(got["snapshot_revision"], bits);
        for key in ["canonical_snapshot_payload", "snapshot_digest"] {
            assert_eq!(got[key] == expected[key], bits & 16 == 0);
        }
    }
    for (path, value, error) in [
        ("/input/0/repo_id", json!("repo_api"), "duplicate_repo"),
        ("/input/0/links/0/number", json!("8"), "duplicate_link"),
        ("/input/0/requested_ref/kind", json!("branch"), "invalid"),
        (
            "/catalog/repositories/0/clone_url",
            json!("https://github.com/example/other"),
            "invalid",
        ),
        ("/selected", json!(["repo_web", "repo_web"]), "duplicate_repo"),
        ("/selected", json!(["unknown"]), "not_found"),
    ] {
        let mut request = original.clone();
        *request.pointer_mut(path).unwrap() = value;
        assert_eq!(repo("snapshot", request), json!({"error":error}));
    }
    let mut request = original;
    request["input"][0]["directory_alias"] = json!("API");
    assert_eq!(repo("snapshot", request), json!({"error":"duplicate_alias"}));
}

#[test]
fn scoped_links_are_atomic_and_keep_large_numbers_as_strings() {
    let root = "https://code.example.com/team/sub/project";
    let big = "99999999999999999999";
    for (provider, segment) in [
        ("gitlab", "-/merge_requests"),
        ("git", "pulls"),
        ("git", "pull-requests"),
        ("node:code", "reviews"),
        ("ext:code/links", "reviews"),
    ] {
        let url = format!("{root}/{segment}/{big}");
        let saved = json!({"kind":"pull_request","number":big,"canonical_url":url,"title":"Original"});
        let edit = json!({"kind":"pull_request","number":big,"title":" Original "});
        let mut input = json!({"provider":provider,"repository_url":root,"links":[edit],"saved":[saved]});
        assert_eq!(repo("links", input.clone()), json!({"valid":true,"links":[saved]}));
        input["links"][0] = json!({"url":url,"role":"reference","title":" Edited "});
        let got = repo("links", input.clone());
        assert_eq!(
            got["links"][0],
            json!({"kind":"pull_request","number":big,"canonical_url":url,"title":"Edited","role":"reference"})
        );
        input["links"].as_array_mut().unwrap().push(edit);
        assert_eq!(
            repo("links", input.clone()),
            json!({"valid":false,"error":"duplicate_link"})
        );
        input["links"][1] = json!({"url":url.replace("/project/", "/other/")});
        assert_eq!(
            repo("draft", input.clone()),
            json!({"valid":false,"error":"link_repository_mismatch"})
        );
        // Without a matching stored provider answer, the manager rejects the edit before URL resolution.
        let error = if segment == "reviews" {
            "invalid"
        } else {
            "link_repository_mismatch"
        };
        assert_eq!(repo("links", input.clone()), json!({"valid":false,"error":error}));
        input["links"] = json!([{"url":url}]);
        input["saved"] = json!([]);
        if segment == "reviews" {
            assert_eq!(
                repo("draft", input.clone()),
                json!({"valid":true,"links":[{"pending":true,"url":url}]})
            );
            assert_eq!(repo("links", input), json!({"valid":false,"error":"invalid"}));
        }
    }
}

#[test]
fn web_previews_never_relax_manager_path_checks() {
    for (last, error) in [
        ("２", "link_repository_mismatch"),
        ("%37", "link_repository_mismatch"),
        ("%20", "invalid"),
        ("07", "invalid"),
    ] {
        let url = format!("https://github.com/example/web/pull/{last}");
        let input =
            json!({"provider":"github","repository_url":"https://github.com/example/web","links":[{"url":url}]});
        assert_eq!(repo("links", input), json!({"valid":false,"error":error}));
    }
    for prefix in ["./", "x/../", "%2e/", "x/%2e%2e/"] {
        let url = format!("https://code.example.com/{prefix}team/web/pulls/7");
        let input =
            json!({"provider":"git","repository_url":"https://code.example.com/team/web","links":[{"url":url}]});
        assert_eq!(
            repo("draft", input.clone())["links"][0]["canonical_url"],
            "https://code.example.com/team/web/pulls/7"
        );
        assert_eq!(
            repo("links", input),
            json!({"valid":false,"error":"link_repository_mismatch"})
        );
    }
}

#[test]
fn saved_metadata_is_validated_on_use_and_cannot_become_a_write_field() {
    let key = json!({"kind":"issue","number":"7"});
    let stored = json!({"kind":"issue","number":"7","canonical_url":"https://code.example.com/team/app/issues/7","title":"Kept"});
    for provider in ["git", "node:code", "ext:code/links"] {
        let mut input = json!({"provider":provider,"repository_url":"https://code.example.com/team/app","links":[key],"saved":[stored]});
        assert_eq!(repo("draft", input.clone())["links"][0], stored);
        for title in ["", "  "] {
            input["links"][0]["title"] = json!(title);
            assert!(repo("draft", input.clone())["links"][0].get("title").is_none());
            assert_eq!(repo("links", input.clone())["links"][0], stored);
        }
        input["saved"][0]["title"] = json!("broken\ntitle");
        assert_eq!(repo("draft", input.clone())["valid"], false);
        let result = repo("links", input.clone());
        if provider == "git" {
            assert_eq!(result["error"], "invalid");
            let mut unrelated = input.clone();
            unrelated["saved"][0]["canonical_url"] = json!("https://code.example.com/other/app/issues/7");
            assert_eq!(repo("links", unrelated.clone())["error"], "invalid");
            unrelated["links"][0]["title"] = json!("replacement");
            assert_eq!(repo("links", unrelated)["error"], "link_repository_mismatch");
        } else {
            assert_eq!(result["valid"], true);
            assert!(result["links"][0].get("title").is_none());
        }
        input["links"][0]["title"] = json!(" replacement ");
        assert_eq!(repo("links", input.clone())["links"][0]["title"], "replacement");
        input["links"][0] = stored.clone();
        input["links"][0]["role"] = json!("future");
        assert_eq!(repo("draft", input.clone())["links"][0], stored);
        input["links"][0] = stored.clone();
        assert_eq!(repo("links", input), json!({"valid":false,"error":"invalid"}));
    }
    let mut input = json!({"provider":"github","repository_url":"https://code.example.com/team/app","links":[key]});
    input["links"][0]["url"] = json!("  ");
    assert_eq!(repo("draft", input.clone())["valid"], false);
    input["links"][0]["url"] = stored["canonical_url"].clone();
    assert_eq!(repo("draft", input.clone())["valid"], true);
    assert_eq!(repo("links", input.clone())["valid"], false);
    input["links"][0] = stored.clone();
    assert_eq!(repo("links", input)["error"], "invalid");
    let mut request = selection(&read(CONTRACT));
    request["input"][0]["links"][0]["canonical_url"] = json!("https://github.com/example/web/pull/7");
    assert_eq!(repo("snapshot", request), json!({"error":"invalid"}));
}

#[test]
fn identity_parsers_preserve_distinct_host_contracts() {
    for op in ["identity", "draft_identity"] {
        for (query, valid) in [
            ("%FF=1", true),
            ("%FF=1&%74oken=x", false),
            ("%ZZ=x", false),
            ("to%E2%84%AAen=x", false),
        ] {
            let url = format!("https://github.com/example/web?{query}");
            assert_eq!(
                repo(op, json!({"provider":"github","repository_url":url})).is_object(),
                valid
            );
        }
    }
    for tail in ["%FF", "a\u{a0}b"] {
        let raw = format!("https://github.com/team/app/blob/main/{tail}");
        let input = json!({"provider":"github","repository_url":raw});
        assert_eq!(repo("identity", input.clone())["path"], "team/app");
        assert_eq!(repo("draft_identity", input), Value::Null);
    }
    let url = r"https://code.example.com\team\app\pulls\7";
    let input = json!({"provider":"git","repository_url":"https://code.example.com/team/app","links":[{"url":url}]});
    assert_eq!(repo("draft", input.clone())["links"][0]["number"], "7");
    assert_eq!(repo("links", input)["valid"], false);
}

#[test]
fn reachable_form_states_send_only_after_every_required_gate() {
    for n in 1..=4 {
        let prompts: Vec<_> = (0..n).map(|i| json!({"question":i.to_string()})).collect();
        for mask in 0..1 << n {
            let answers: BTreeSet<_> = (0..n).filter(|i| mask & (1 << i) != 0).collect();
            let complete = answers.len() == n;
            let typed: Value = answers.iter().map(|i| (i.to_string(), json!(" ok \n"))).collect();
            for page in 0..n {
                for action in ["advance", "submit", "confirm_review", "review_back"] {
                    for bits in 0..8 {
                        let steps = bits & 1 != 0;
                        let review = bits & 2 != 0;
                        let sending = bits & 4 != 0;
                        let stepped = n > 1 && steps;
                        if review && !(complete && stepped) {
                            continue;
                        }
                        let input = json!({"profile":"ios_current","steps_enabled":steps,
                            "interaction":{"id":"q","kind":"question","questions":prompts},
                            "operation":{"action":action,"page":page,"sending":sending,"reviewing":review,"other":typed}});
                        let got = project(REVIEW, &input);
                        let review_button = matches!(action, "confirm_review" | "review_back");
                        let allowed = !sending && review_button == review && answers.contains(&page);
                        let opens = allowed && complete && stepped && !review;
                        let back = allowed && action == "review_back";
                        let sends = allowed && complete && (!stepped || action == "confirm_review");
                        assert_eq!(got["allowed"], allowed);
                        assert_eq!(got["reviewing"], opens || review && !back);
                        assert_eq!(got["resolution"].is_object(), sends);
                        if sends {
                            assert_eq!(got["resolution"]["answers"].as_object().unwrap().len(), n);
                        }
                        if opens || back {
                            assert_eq!(got["next_page"], page);
                        }
                        if allowed && !complete {
                            let gap = (0..n).find(|i| !answers.contains(i)).unwrap();
                            let target = if action == "advance" && page + 1 < n {
                                page + 1
                            } else {
                                gap
                            };
                            assert_eq!(got["next_page"], target);
                        }
                    }
                }
            }
        }
    }
}

#[test]
fn review_rejects_incomplete_confirmations_and_bad_profiles() {
    let mut input = read(QUESTIONS)["cases"][3]["input"].take();
    input["operation"]["picks"] = json!({});
    assert_eq!(
        project(REVIEW, &input),
        json!({"allowed":false,"resolution":null,"reviewing":true})
    );
    input["operation"]["picks"] = json!({"Which layout?":["stale"]});
    assert!(REVIEW(&input.to_string()).is_err());
    for action in ["advance", "submit"] {
        input["operation"] = json!({"action":action,"page":0,"picks":{"Which layout?":["stale"]}});
        assert!(REVIEW(&input.to_string()).is_err());
    }
    for (path, value) in [
        ("/profile", json!("unified")),
        ("/profile", json!({"ios_current":null})),
        ("/operation/page", json!(2)),
        ("/operation/action", json!({"submit":null})),
        ("/interaction/kind", json!("plan")),
        ("/interaction/questions/0", json!(["Which?"])),
    ] {
        let mut input = read(QUESTIONS)["cases"][0]["input"].take();
        *input.pointer_mut(path).unwrap() = value;
        assert!(REVIEW(&input.to_string()).is_err());
    }
}

#[test]
fn only_a_carried_change_on_a_rotating_assistant_resets_context() {
    for newlines in 0..=5 {
        let running = json!({"policy":format!("A{}", "\n".repeat(newlines)),"style":" B"});
        let expected = format!("A{} B", "\n".repeat(newlines.max(2)));
        for text in ["", "A", "A\r\n\n B", "A\n\n B", "A\n\n\n B"] {
            for bits in 0..8 {
                let mut input = policy(&running, &json!({"policy":text,"style":""}));
                input["assistant"] = json!(bits & 1 != 0);
                input["caps"]["supervision_policy_rotates"] = json!(bits & 2 != 0);
                input["carries_policy"] = json!(bits & 4 != 0);
                assert_eq!(
                    project(ROTATE, &input),
                    json!({"running_text":expected,"sending_text":text,"rotates":bits == 7 && text != expected})
                );
            }
        }
    }
}

#[test]
fn invalid_documents_are_not_negative_decisions() {
    for (reader, request) in [
        (REPOS, json!({"operation":"alias","input":{"alias":"CON"}})),
        (REVIEW, read(QUESTIONS)["cases"][0]["input"].take()),
        (
            ROTATE,
            policy(&json!({"policy":"🪴","style":""}), &json!({"policy":"","style":""})),
        ),
    ] {
        let raw = request.to_string();
        let at_limit = format!("{}{}", raw, " ".repeat(REPLAY_LIMIT - raw.len()));
        assert_eq!(reader(&at_limit).unwrap(), reader(&raw).unwrap());
        for bad in [
            "null",
            "",
            "{",
            "[]",
            "{}",
            &format!("{raw}[]"),
            &format!("{at_limit} "),
            &raw.replacen('{', "{\"expected\":null,", 1),
        ] {
            assert!(reader(bad).is_err());
        }
    }
    for bad in [
        r#"{"operation":"ref","input":["branch","x"]}"#,
        r#"{"operation":"alias","input":{"alias":"a","alias":"b"}}"#,
        r#"{"operation":{"alias":null},"input":{"alias":"ok"}}"#,
        r#"{"operation":"links","input":{"provider":"github","repository_url":"https://github.com/a/b","links":[{"kind":"issue","number":1}]}}"#,
    ] {
        assert!(REPOS(bad).is_err());
    }
}
