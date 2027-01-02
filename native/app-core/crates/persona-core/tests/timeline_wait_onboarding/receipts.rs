//! A receipt is text inside the result item. Never parse and re-encode it in the adapter:
//! that would discard repeated keys before either reference reader could see them.

use super::{Value, json, timeline};

const ASK: &str = "mcp__persona__ask_user";

pub(super) struct Case {
    pub input: Value,
    hub: Value,
    harmony: Value,
}

fn case(tool: &str, text: &str, hub: bool, harmony: bool) -> Case {
    let input = json!({"items":[
        {"id":"u#0","role":"user","kind":"text","seq":1,"text":"Choose"},
        {"id":"q","role":"assistant","kind":"tool_use","seq":2,"tool_use_id":"call","tool_name":tool},
        {"id":"r","role":"user","kind":"tool_result","seq":3,"tool_use_id":"call","text":text,"is_error":false}
    ]});
    Case {
        input,
        hub: expected(hub),
        harmony: expected(harmony),
    }
}

pub(super) fn matrix() -> Vec<Case> {
    let mut rows = Vec::new();
    let fields = [
        ("dismiss", "true", "false"),
        ("cancel", "true", "false"),
        ("cancelled", "true", "false"),
        ("pending", "true", "false"),
        ("remembered", "true", "false"),
        ("auto_started", "true", "false"),
        ("defaulted", "true", "false"),
        ("by", r#"" assistant ""#, r#""  ""#),
        ("answered_by", r#"" assistant ""#, r#""  ""#),
        ("reason", r#"" EXPIRED ""#, r#""complete""#),
        ("status", r#"" Open ""#, r#""done""#),
        ("action", r#"" CaNCEL ""#, r#""send""#),
    ];
    for (i, &(key, on, off)) in fields.iter().enumerate() {
        let (other, other_on, other_off) = fields[(i + 1) % fields.len()];
        let upper = key.to_ascii_uppercase();
        let set = format!(r#""{key}":{on}"#);
        let clear = format!(r#""{key}":{off}"#);
        let null = format!(r#""{key}":null"#);
        let bad = format!(r#""{key}":42"#);
        // Go folds names, ignores null for scalars and rejects any type error. The
        // TypeScript reader inspects the last value of the exact key after JSON.parse.
        for (body, hub, harmony) in [
            (format!("{set},{clear}"), true, true),
            (format!("{clear},{set}"), false, false),
            (format!("{set},{null}"), false, true),
            (format!("{clear},{null}"), true, true),
            (format!("{null},{set}"), false, false),
            (format!("{null},{null}"), true, true),
            (format!("{set},{null},{clear}"), true, true),
            (format!(r#"{set},"{upper}":{off}"#), true, false),
            (format!(r#""{upper}":{on},{clear}"#), true, true),
            (format!(r#"{clear},"{upper}":{on}"#), false, true),
            (format!(r#"{set},"{upper}":null"#), false, false),
            (format!(r#"{set},"{other}":{other_off}"#), false, false),
            (format!(r#"{set},"{other}":{other_on},{clear}"#), false, false),
            (format!("{bad},{clear}"), false, true),
            (format!("{clear},{bad}"), false, true),
        ] {
            rows.push(case(ASK, &format!("{{{body}}}"), hub, harmony));
        }
    }
    for (text, hub, harmony) in [
        (r#"{"pending":true,"p\u0065nding":false}"#, true, true),
        (r#"{"pending":true,"not_pending":false}"#, false, false),
        (r#"{"status":"open","ſtatus":"ok"}"#, true, false),
        (r#"{"answered_by":"bot","AnsweredBy":""}"#, false, false),
        (r#"{"pending":"not-a-bool","PENDING":false}"#, false, true),
        (r#"{"pending":true,"pending":false} extra"#, false, false),
        (r#"{"pending":true,"data":{"pending":false}}"#, false, false),
        (r#"{"action":"CANCEL","ACTION":" continue "}"#, true, false),
        (r#"{"cancelled":true,"canceled":false}"#, false, false),
    ] {
        rows.push(case(ASK, text, hub, harmony));
    }
    let header = "Created At: 2026-01-01T00:00:00Z\r\nCompleted At: 2026-01-01T00:00:01Z\r\nOutput:\r\n";
    let cleared = r#"{"pending":true,"pending":false}"#;
    rows.push(case(ASK, &format!("{header}{cleared}"), true, true));
    for tool in ["AskUserQuestion", "ExitPlanMode"] {
        rows.push(case(tool, r#"{"by":"bot","by":""}"#, true, true));
        rows.push(case(tool, r#"{"by":"","by":"bot"}"#, false, false));
        // Non-JSON fallbacks differ from ask_user: the receipt text itself may be an answer.
        rows.push(case(tool, r#"{"pending":"bad","pending":false}"#, true, true));
        rows.push(case(tool, r#"{"reason":"withdrawn","reason":7}"#, false, true));
    }
    let mut error = case(ASK, cleared, false, false);
    error.input["items"][2]["is_error"] = json!(true);
    rows.push(error);
    for text in [
        r#"{"visibility":"silent","VISIBILITY":"user","visibility":null}"#,
        r#"{"visibility":"silent","noop":true,"noop":false}"#,
        r#"{"visibility":"silent","downgraded":false,"DOWNGRADED":true}"#,
        r#"{"background":true,"BACKGROUND":false,"background":null}"#,
        r#"{"background":true,"BACKGROUND":null}"#,
    ] {
        rows.push(case(ASK, text, true, true));
    }
    for key in ["reason", "status"] {
        for (word, hub, harmony) in [
            ("unreadable", false, true),
            ("UnReAdAbLe", false, true),
            ("open", false, false),
            ("done", true, true),
        ] {
            rows.push(case(
                ASK,
                &format!(r#"{{"{key}":"ok","{key}":"{word}"}}"#),
                hub,
                harmony,
            ));
        }
    }
    for (text, hub, harmony) in [
        (r#"{"by":"bot","answered_by":"helper","answered_by":""}"#, false, false),
        (r#"{"status":"open","reason":"expired","reason":"ok"}"#, false, false),
        (r#"{"reason":"withdrawn","status":"ok","status":""}"#, false, false),
        (r#"{"action":"cancel","pending":false,"action":null}"#, false, true),
        (r#"{"cancelled":true,"cancel":false,"cancelled":false}"#, true, true),
        (r#"{"status":"open","status":"ok","pending":true}"#, false, false),
        (r#"{"status":"done","Status":"dismissed","status":null}"#, false, true),
        (r#"{"action":"cancel","Action":"confirm"}"#, true, false),
    ] {
        rows.push(case(ASK, text, hub, harmony));
    }
    supervised(&mut rows);
    rows
}

// A separate decision makes promotion observable; a star also distinguishes silence
// from a finish with no visibility. Each pair is [without a star, with a star].
fn supervised(rows: &mut Vec<Case>) {
    let hidden = [false, false];
    let promoted = [true, true];
    let ordinary = [false, true];
    for (tool, body, hub, harmony) in [
        (
            "supervision_finish",
            r#"{"visibility":"user","visibility":"silent"}"#,
            hidden,
            hidden,
        ),
        (
            "supervision_finish",
            r#"{"visibility":"silent","visibility":"user"}"#,
            promoted,
            promoted,
        ),
        (
            "supervision_finish",
            r#"{"visibility":"silent","visibility":null}"#,
            hidden,
            ordinary,
        ),
        (
            "supervision_finish",
            r#"{"visibility":"silent","VISIBILITY":"user"}"#,
            promoted,
            hidden,
        ),
        (
            "supervision_finish",
            r#"{"visibility":"silent","noop":true,"noop":false}"#,
            hidden,
            hidden,
        ),
        (
            "supervision_finish",
            r#"{"visibility":"silent","noop":false,"noop":true}"#,
            ordinary,
            hidden,
        ),
        (
            "supervision_finish",
            r#"{"visibility":"silent","downgraded":false,"downgraded":true}"#,
            ordinary,
            hidden,
        ),
        (
            "supervision_finish",
            r#"{"visibility":"silent","pending":1,"pending":false}"#,
            ordinary,
            hidden,
        ),
        (
            "task_review",
            r#"{"background":true,"background":false}"#,
            promoted,
            promoted,
        ),
        (
            "task_review",
            r#"{"background":false,"background":true}"#,
            ordinary,
            ordinary,
        ),
        (
            "task_review",
            r#"{"background":true,"BACKGROUND":false}"#,
            promoted,
            ordinary,
        ),
        (
            "task_review",
            r#"{"background":true,"background":null}"#,
            ordinary,
            promoted,
        ),
    ] {
        let args = if tool == "task_review" {
            json!({"verdict":"accepted"})
        } else {
            json!({})
        };
        for (i, stars) in [vec![], vec!["r"]].iter().enumerate() {
            let input = json!({"items":[
                {"seq":1,"id":"u#0","role":"user","kind":"text","source":{"kind":"supervision"},"text":"Choose"},
                {"seq":2,"id":"q","role":"assistant","tool_use_id":"q","kind":"tool_use","tool_name":"AskUserQuestion"},
                {"seq":3,"id":"r","role":"user","kind":"tool_result","tool_use_id":"q","text":"The user answered: yes"},
                {"seq":4,"id":"s","role":"assistant","tool_use_id":"s","kind":"tool_use","tool_name":format!("mcp__persona__{tool}"),"tool_input":args},
                {"seq":5,"id":"f","role":"user","kind":"tool_result","tool_use_id":"s","text":body}],
                "starred_item_ids":stars});
            let marks = if stars.is_empty() {
                vec!["decision"]
            } else {
                vec!["starred", "decision"]
            };
            let position = json!({"seq":1,"id":"u#0","origin":"supervision","marks":marks});
            let result = |visible: bool| json!({"inputs":visible.then_some(&position).as_slice()});
            rows.push(Case {
                input,
                hub: result(hub[i]),
                harmony: result(harmony[i]),
            });
        }
    }
}

fn expected(owner: bool) -> Value {
    if owner {
        json!({"inputs":[{"id":"u#0","seq":1,"marks":["decision"]}]})
    } else {
        json!({"inputs":[{"id":"u#0","seq":1}]})
    }
}

#[test]
fn per_field_replacement_and_independent_dismissals() {
    let rows = matrix();
    assert_eq!(rows.len(), 244);
    for row in rows {
        let mut input = row.input;
        assert_eq!(timeline(&input), row.hub, "hub: {input}");
        input["receipt_reader"] = json!("harmony");
        assert_eq!(timeline(&input), row.harmony, "harmony: {input}");
    }
}

pub(super) fn compare(results: &Value, offset: usize, rows: &[Case]) {
    let mut errors = Vec::new();
    for (reader, key) in [("hub", "timeline"), ("harmony", "harmony")] {
        let start = errors.len();
        for (i, row) in rows.iter().enumerate() {
            let reference = &results[key][offset + i];
            let want = if reader == "hub" { &row.hub } else { &row.harmony };
            assert_eq!(reference, want, "{reader} reference: {}", row.input);
            let mut input = row.input.clone();
            input["receipt_reader"] = json!(reader);
            let actual = timeline(&input);
            if &actual != reference {
                errors.push(format!(
                    "{reader}[{i}]: Rust={actual}, reference={reference}, input={input}"
                ));
            }
        }
        println!(
            "Duplicate receipts ({reader}): {} cases; {} mismatches",
            rows.len(),
            errors.len() - start
        );
    }
    assert!(errors.is_empty(), "{}", errors.join("\n"));
}
