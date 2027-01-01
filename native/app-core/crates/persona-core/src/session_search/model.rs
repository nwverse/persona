//! Only the case-folded search label (`sessionModelId` and `modelDisplayName` on Web). Never
//! use it for identity or selection. The `model:` predicate separately checks the raw id and launcher.

use crate::model_names::parse;

pub(super) fn label(model: &str, launcher: &str) -> String {
    let name = display(model);
    if !name.is_empty() {
        return name;
    }
    let launcher = launcher.trim();
    let sep = |c: char| c.is_ascii_whitespace() || matches!(c, '-' | '_' | ':' | '/');
    let cleaned = match launcher.split_once(sep) {
        Some((key, rest))
            if matches!(
                key.to_ascii_lowercase().as_str(),
                "claude" | "codex" | "opencode" | "gemini" | "pi"
            ) =>
        {
            rest.trim_start_matches(sep)
        }
        _ => launcher,
    };
    let name = display(cleaned);
    if name.is_empty() { cleaned.to_lowercase() } else { name }
}

// Preserve the original search index: strip a window even without a name, then trim trailing
// slashes without parsing a second window. A label with spaces keeps its internal whitespace.
fn display(raw: &str) -> String {
    let clean = parse::without_ansi(raw);
    let (text, _) = parse::window(parse::reference(&clean));
    let base = parse::base(text.trim_end_matches('/'));
    let lower = base.to_lowercase();
    if let Some((tier, version)) = parse::claude(&lower) {
        return if version.is_empty() {
            tier.into()
        } else {
            format!("{tier} {}", version.replace('-', "."))
        };
    }
    if let Some(rest) = parse::gpt(&lower) {
        return format!("gpt-{}", rest.replace('-', " "));
    }
    if base != lower || base.contains(char::is_whitespace) {
        return lower;
    }
    lower
        .split(['-', '_', ':'])
        .filter(|s| !s.is_empty())
        .collect::<Vec<_>>()
        .join(" ")
}

#[cfg(test)]
#[test]
fn search_labels_are_the_existing_display_names_folded_for_matching() {
    let doc: serde_json::Value =
        serde_json::from_str(include_str!("../../../../../../spec/fixtures/model-names/names.json")).unwrap();
    let cases = doc["display"].as_array().unwrap();
    assert_eq!(cases.len(), 56);
    for case in cases {
        let id = case[0].as_str().unwrap();
        assert_eq!(display(id), case[1].as_str().unwrap().to_lowercase(), "{id}");
    }
}

#[cfg(test)]
#[test]
fn search_only_folding_and_launcher_fallback_are_stable() {
    for (input, search, name) in [
        ("seed   Lite", "seed   lite", "Seed Lite"),
        ("[1m]", "", "[1m]"),
        ("route/opus[1m]/", "opus[1m]", "Opus"),
        ("<synthetic>/", "<synthetic>", ""),
    ] {
        assert_eq!(display(input), search);
        assert_eq!(crate::model_names::display(input).name, name);
    }
    assert_eq!(label("[1m]", "codex:gpt-4o-mini"), "gpt-4o mini");
}
