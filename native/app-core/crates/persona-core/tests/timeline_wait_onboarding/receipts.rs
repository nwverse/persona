//! A receipt is text inside the result item. Never parse and re-encode it in the adapter:
//! that would discard repeated keys before either reference reader could see them.

use super::{Value, json, timeline};

const ASK: &str = "mcp__persona__ask_user";

pub(super) struct Case {
    pub input: Value,
    hub: bool,
    harmony: bool,
}

fn case(tool: &str, text: &str, hub: bool, harmony: bool) -> Case {
    let input = json!({"items":[
        {"id":"u#0","role":"user","kind":"text","seq":1,"text":"Choose"},
        {"id":"q","role":"assistant","kind":"tool_use","seq":2,"tool_use_id":"call","tool_name":tool},
        {"id":"r","role":"user","kind":"tool_result","seq":3,"tool_use_id":"call","text":text,"is_error":false}
    ]});
    Case { input, hub, harmony }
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
    rows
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
    assert_eq!(rows.len(), 204);
    for row in rows {
        let mut input = row.input;
        assert_eq!(timeline(&input), expected(row.hub), "hub: {input}");
        input["receipt_reader"] = json!("harmony");
        assert_eq!(timeline(&input), expected(row.harmony), "harmony: {input}");
    }
}

pub(super) fn compare(results: &Value, offset: usize, rows: &[Case]) {
    let mut errors = Vec::new();
    for (reader, key) in [("hub", "timeline"), ("harmony", "harmony")] {
        let start = errors.len();
        for (i, row) in rows.iter().enumerate() {
            let reference = &results[key][offset + i];
            let want = if reader == "hub" { row.hub } else { row.harmony };
            assert_eq!(reference, &expected(want), "{reader} reference: {}", row.input);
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
