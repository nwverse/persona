//! Original display tables plus bounded requests for the Go/Web differential. The trace contains
//! only requests; neither reader gets fixture answers or Rust results.

use std::collections::BTreeSet;

use persona_core::{file_kinds, model_names};
use serde::Deserialize;
use serde_json::{Value, json};

fn check(domain: &str, source: &str, input: Value, expected: Value) {
    if std::env::var_os("PERSONA_DISPLAY_TRACE").is_some() {
        println!("display-input: {domain} {source} {input}");
    }
    let project = match domain {
        "model_names" => model_names::project_json,
        "file_kinds" => file_kinds::project_json,
        _ => unreachable!(),
    };
    let raw = project(&input.to_string()).unwrap_or_else(|e| panic!("{e}: {input}"));
    assert_eq!(serde_json::from_str::<Value>(&raw).unwrap(), expected, "{input}");
}

#[derive(Deserialize)]
struct Models {
    version: u8,
    display: Vec<(String, String, String)>,
    same: Vec<(String, String, bool)>,
    compact: Vec<(String, String)>,
}

#[test]
fn all_model_names() {
    let doc: Models =
        serde_json::from_str(include_str!("../../../../../spec/fixtures/model-names/names.json")).unwrap();
    assert_eq!(
        (doc.version, doc.display.len(), doc.same.len(), doc.compact.len()),
        (1, 56, 31, 77)
    );
    let mut seen = BTreeSet::new();
    let mut fixture = |input: Value, expected| {
        assert!(seen.insert(input.to_string()), "duplicate: {input}");
        check("model_names", "fixture", input, expected);
    };
    for (id, name, context) in doc.display {
        fixture(
            json!({"operation":"display", "id":id}),
            json!({"name":name,"context":context}),
        );
    }
    for (picked, answered, expected) in doc.same {
        fixture(
            json!({"operation":"same", "picked":picked, "answered":answered}),
            json!(expected),
        );
        assert_eq!(model_names::same(&answered, &picked), expected);
    }
    for (input, expected) in doc.compact {
        fixture(json!({"operation":"compact", "input":input}), json!(expected));
    }
}

fn model(input: Value, expected: Value) {
    check("model_names", "matrix", input, expected);
}

#[test]
fn routing_build_and_context_are_orthogonal_to_name_and_attribution() {
    for (id, name, short) in [
        ("claude-3-5-sonnet", "Sonnet 3.5", "Sonnet 3.5"),
        ("claude-haiku-4-5", "Haiku 4.5", "Haiku 4.5"),
        ("gemini-4-neon", "Gemini 4 Neon", "Neon"),
        ("gemini-4-preview", "Gemini 4 Preview", "4 Preview"),
        ("gpt-4o-mini", "GPT-4o Mini", "4o Mini"),
        ("deepseek-r1", "DeepSeek R1", "DS R1"),
        ("doubao-seed-2.1-thinking", "Doubao Seed 2.1 Thinking", "Seed 2.1"),
        ("minimax-m2-highspeed", "MiniMax M2 Highspeed", "M2"),
        ("qwen3:32b", "Qwen3 32B", "Qwen3 32B"),
        ("o4-mini", "o4 Mini", "o4 Mini"),
    ] {
        for (prefix, deployment) in [
            ("", ""),
            ("route/sub/~", "@20261203"),
            ("us.anthropic.", "-v12:3"),
            ("~GLOBAL.ANTHROPIC.", "-v1:0"),
        ] {
            for date in ["", "-260231-9", "-261231-01", "-20269999-1"] {
                for (marker, size) in [("", ""), ("[1m]", "1M"), ("[0.5k]", "0.5K"), (" (2M CONTEXT)", "2M")] {
                    let raw = format!("\x1b[1;32m`{prefix}{id}{date}{deployment}{marker}`\x1b[0m and saved as default");
                    let label = if size.is_empty() {
                        short.into()
                    } else {
                        format!("{short} {size}")
                    };
                    model(
                        json!({"operation":"display","id":raw}),
                        json!({"name":name,"context":size}),
                    );
                    model(json!({"operation":"compact","input":raw}), json!(label));
                    model(json!({"operation":"same","picked":id,"answered":raw}), json!(true));
                }
            }
        }
    }
}

#[test]
fn six_digit_month_day_and_build_boundaries() {
    for month in [0, 1, 2, 12, 13, 99] {
        for day in [0, 1, 28, 31, 32, 99] {
            for build in ["", "-0", "-99", "-100"] {
                let tail = format!("26{month:02}{day:02}{build}");
                let id = format!("model-{tail}");
                let stripped = matches!(month, 1 | 2 | 12) && matches!(day, 1 | 28 | 31) && build != "-100";
                let name = if stripped {
                    "Model".into()
                } else {
                    format!("Model {}", tail.replace('-', " "))
                };
                model(
                    json!({"operation":"display","id":id}),
                    json!({"name":name,"context":""}),
                );
                model(
                    json!({"operation":"same","picked":"model","answered":id}),
                    json!(stripped),
                );
            }
        }
    }
}

#[test]
fn aliases_are_symmetric_not_transitive_and_never_promote_a_single_suffix() {
    // These groups overlap by design: a tier or a gateway spelling is not a transitive identity.
    let groups: &[&[&str]] = &[
        &["opus", "claude-opus-5"],
        &["opus", "claude-opus-5-5", "claude-5-5-opus"],
        &["Opus 5.5", "claude-opus-5-5", "claude-5-5-opus"],
        &["group-claude-opus-5-5", "claude-opus-5-5"],
        &[
            "seed-lite",
            "SEED_LITE",
            "seed   Lite",
            "seed---lite",
            "seed:lite",
            "~route/seed-lite-260101[1m]",
        ],
        &["claude-sonnet-5-5"],
        &["pro"],
        &["x-pro"],
        &["model-123456"],
    ];
    let values: BTreeSet<_> = groups
        .iter()
        .flat_map(|g| g.iter().copied())
        .chain(["", "<synthetic>"])
        .collect();
    assert_eq!(values.len(), 18);
    for &picked in &values {
        for &answered in &values {
            let same = groups
                .iter()
                .any(|group| group.contains(&picked) && group.contains(&answered));
            model(
                json!({"operation":"same","picked":picked,"answered":answered}),
                json!(same),
            );
        }
    }
}

#[test]
fn only_display_can_fall_back_to_a_route_and_a_window_requires_a_prefix() {
    for (id, name, context, short, matches_name) in [
        ("route/opus[1m]/", "Opus", "", "Opus", false),
        ("vendor/", "Vendor", "", "Vendor", false),
        ("/", "", "", "", false),
        ("[1m]", "[1m]", "", "[1m]", true),
        ("(1M context)", "(1M context)", "", "(1M context)", true),
        ("route/opus/[1m]", "", "1M", "Opus 1M", false),
        ("/route/seed-lite[1m]/", "Seed Lite", "", "Seed Lite", false),
        ("model[.5m]", "Model[.5m]", "", "Model", true),
        ("model-20261231-15", "Model", "", "Model", true),
        (
            "model-20261231-123",
            "Model 20261231 123",
            "",
            "Model 20261231 123",
            true,
        ),
    ] {
        model(
            json!({"operation":"display", "id":id}),
            json!({"name":name, "context":context}),
        );
        model(json!({"operation":"compact", "input":id}), json!(short));
        model(
            json!({"operation":"same", "picked":id, "answered":name}),
            json!(matches_name),
        );
    }
}

#[test]
fn compact_qualifiers_do_not_change_the_tier_or_override_a_window() {
    for (name, short) in [
        ("Gemini 4 Nano", "4 Nano"),
        ("Gemini 4 Argon", "Argon"),
        ("GPT-4o", "GPT-4o"),
        ("Qwen 32B", "Qwen 32B"),
        ("Seed Lite", "Seed Lite"),
        ("DeepSeek V4", "DS V4"),
    ] {
        for (suffix, tail) in [
            (" (beta)", ""),
            (" [recommended]", ""),
            (" (200 K tokens)", " 200K"),
            (" [1.25m ctx]", " 1.25M"),
            ("（2M上下文）", " 2M"),       // i18n-ignore
            ("（8kコンテキスト）", " 8K"), // i18n-ignore
            (" 3.5m", " 3.5M"),
            (" (2M context)[1m]", " 1M"),
        ] {
            model(
                json!({"operation":"compact","input":format!("{name}{suffix}")}),
                json!(format!("{short}{tail}")),
            );
        }
    }
}

#[derive(Deserialize)]
struct Files {
    version: u8,
    kinds: Vec<Kind>,
    other: Vec<String>,
}

#[derive(Deserialize)]
struct Kind {
    kind: String,
    color: Option<String>,
    extensions: Vec<String>,
}

#[test]
fn all_extensions_case_paths_hidden_names_and_unknown_suffixes() {
    let doc: Files = serde_json::from_str(include_str!("../../../../../spec/fixtures/file-kinds/kinds.json")).unwrap();
    assert_eq!((doc.version, doc.kinds.len(), doc.other.len()), (1, 14, 10));
    let other = json!({"kind":"other","color":null});
    let mut kinds = BTreeSet::new();
    let mut seen = BTreeSet::new();
    let mut colors = BTreeSet::new();
    for row in doc.kinds {
        assert!(kinds.insert(row.kind.clone()) && row.kind != "other" && !row.extensions.is_empty());
        if let Some(color) = &row.color {
            assert!(colors.insert(color.clone()));
        }
        let expected = json!({"kind":row.kind,"color":row.color});
        for ext in row.extensions {
            assert!(seen.insert(ext.clone()) && ext == ext.to_ascii_lowercase());
            let upper = ext.to_ascii_uppercase();
            for name in [format!("a.{ext}"), format!("/work/Notes 2.{upper}")] {
                check("file_kinds", "fixture", json!({"name":name}), expected.clone());
            }
            for name in [
                format!(".hidden.v1.{ext}"),
                format!(r"C:\dir.md\report.{upper}"),
                format!(r"\\share\work\a.b.{ext}"),
            ] {
                check("file_kinds", "matrix", json!({"name":name}), expected.clone());
            }
            for name in [
                format!(".{ext}"),
                format!("dir.pdf/.{upper}"),
                format!("dir.{ext}/"),
                format!("a.{ext}."),
                format!("a.{ext}.KEY"),
                format!("a.{ext}.unknown"),
                format!(r"D:\dir\.{ext}"),
            ] {
                check("file_kinds", "matrix", json!({"name":name}), other.clone());
            }
        }
    }
    assert_eq!((seen.len(), colors.len()), (208, 7));
    for name in doc.other {
        check("file_kinds", "fixture", json!({"name":name}), other.clone());
    }
}

#[test]
fn ascii_fast_paths_keep_unicode_spelling_and_boundaries() {
    use file_kinds::FileKind::{Code, Other};
    assert_eq!(file_kinds::classify("report.mK"), Code);
    for n in [15, 16, 17, 4096] {
        assert_eq!(file_kinds::classify(&format!("report.{}", "X".repeat(n))), Other);
    }
    assert_eq!(
        model_names::display("β/lite-ßeta AnD SAVED AS later").name,
        "Lite SSeta"
    );
    assert_eq!(model_names::display("ßeta AND SAVED AS later").name, "SSeta");
    assert_eq!(
        model_names::display(" and saved as next and saved as last").name,
        "And Saved As Next And Saved As Last"
    );
}

#[test]
fn malformed_requests_are_not_successful_empty_results() {
    for invalid in ["", "null", "{}", "[]", "not JSON", r#"{"expected":"x"}"#] {
        assert!(model_names::project_json(invalid).is_err());
        assert!(file_kinds::project_json(invalid).is_err());
    }
    for invalid in [
        r#"["display","x"]"#,
        r#"{"operation":"display"}"#,
        r#"{"operation":0,"id":"x"}"#,
        r#"{"operation":"same","picked":"x"}"#,
        r#"{"operation":"compact","input":null}"#,
        r#"{"operation":"compact","input":"x","input":"y"}"#,
        r#"{"operation":"display","id":"x","name":"X"}"#,
    ] {
        assert_eq!(model_names::project_json(invalid), Err("model_names: invalid input"));
    }
    for invalid in [
        r#"["a.rs"]"#,
        r#"{"name":1}"#,
        r#"{"name":"a.key","kind":"code"}"#,
        r#"{"name":"a","name":"b"}"#,
    ] {
        assert_eq!(file_kinds::project_json(invalid), Err("file_kinds: invalid input"));
    }
}
