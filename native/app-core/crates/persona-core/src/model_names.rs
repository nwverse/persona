//! Friendly model names for display only (`spec/fixtures/model-names`). References include
//! confirmations and labels, not just IDs. Never use the result for routing, selection or storage.

#![forbid(unsafe_code)]

mod compact;
pub(crate) mod parse;

use serde::{Deserialize, Serialize};

use crate::projection_input::Record;
pub use compact::compact;
use parse::{base, claude, gpt, reference, tier, without_ansi};

#[derive(Debug, Deserialize)]
#[serde(tag = "operation", rename_all = "lowercase", deny_unknown_fields)]
enum Request {
    Display { id: String },
    Same { picked: String, answered: String },
    Compact { input: String },
}

/// A successful comparison is a JSON boolean. An empty compact label is a JSON string (`""`),
/// distinct from a failed bridge call. No input or model name is echoed in errors.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Request> = serde_json::from_str(json).map_err(|_| "model_names: invalid input")?;
    match &*input {
        Request::Display { id } => serde_json::to_string(&display(id)),
        Request::Same { picked, answered } => serde_json::to_string(&same(picked, answered)),
        Request::Compact { input } => serde_json::to_string(&compact(input)),
    }
    .map_err(|_| "model_names: invalid result")
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct Display {
    pub name: String,
    pub context: String,
}

// A size without a model is not a window annotation. Search has its own fallback for this case.
fn cut_window(text: &str) -> (&str, &str) {
    let (name, size) = parse::window(text);
    if name.is_empty() { (text, "") } else { (name, size) }
}

/// The readable name and explicit context window, never an inferred model or capacity.
pub fn display(id: &str) -> Display {
    let clean = without_ansi(id);
    let mut text = reference(&clean);
    let (stem, size) = cut_window(text);
    let mut model = base(stem);
    // A trailing slash can leave only the route. Re-read it as a name, without changing the
    // original reference's context or ever falling back to a route for comparison keys.
    while model.is_empty() {
        let trimmed = text.trim_matches('/');
        if trimmed.len() == text.len() {
            break;
        }
        text = parse::unwrapped(trimmed);
        model = base(cut_window(text).0);
    }
    Display {
        name: name(model),
        context: size.to_ascii_uppercase(),
    }
}

fn name(model: &str) -> String {
    let lower = model.to_lowercase();
    if let Some((tier, version)) = claude(&lower) {
        let mut name = title(tier);
        if !version.is_empty() {
            name.push(' ');
            name.push_str(&version.replace('-', "."));
        }
        return name;
    }
    if let Some(rest) = gpt(&lower) {
        let mut parts = rest.split('-');
        let mut name = format!("GPT-{}", parts.next().unwrap_or_default());
        for part in parts {
            name.push(' ');
            name.push_str(&title(part));
        }
        return name;
    }
    if model.contains(char::is_whitespace) {
        return title_words(model);
    }
    if model != lower {
        return model.to_owned();
    }
    model
        .split(['-', '_', ':'])
        .filter(|w| !w.is_empty())
        .map(word)
        .collect::<Vec<_>>()
        .join(" ")
}

fn title(text: &str) -> String {
    let mut chars = text.chars();
    let Some(first) = chars.next() else {
        return String::new();
    };
    let mut result = first.to_uppercase().to_string();
    result.push_str(chars.as_str());
    result
}

fn letters(s: &str) -> bool {
    !s.is_empty() && s.bytes().all(|b| b.is_ascii_alphabetic())
}

fn word(w: &str) -> String {
    use parse::digits;
    match w {
        "deepseek" => "DeepSeek".into(),
        "minimax" => "MiniMax".into(),
        "openai" => "OpenAI".into(),
        _ if w.strip_prefix('o').is_some_and(digits) => w.into(),
        _ if w.len() <= 4 && letters(w) && !w.contains(['a', 'e', 'i', 'o', 'u', 'y']) => w.to_ascii_uppercase(),
        _ if w.strip_suffix(['b', 'k', 'm']).is_some_and(digits) => w.to_ascii_uppercase(),
        _ => title(w),
    }
}

fn title_words(s: &str) -> String {
    s.split_whitespace()
        .map(|w| {
            if w.bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'.')
            {
                word(w)
            } else {
                w.to_owned()
            }
        })
        .collect::<Vec<_>>()
        .join(" ")
}

fn joined(s: &str, hyphens: bool) -> String {
    s.to_lowercase()
        .split(|c: char| c.is_whitespace() || c == '_' || hyphens && c == '-')
        .filter(|w| !w.is_empty())
        .collect::<Vec<_>>()
        .join("-")
}

fn alias_or_route(short: &str, long: &str) -> bool {
    (tier(short) && claude(long).is_some_and(|(name, _)| name == short))
        || (short.contains('-') && long.strip_suffix(short).is_some_and(|prefix| prefix.ends_with('-')))
}

/// Reply attribution only. A tier can stand for more than one version; this is not key equality.
pub fn same(picked: &str, answered: &str) -> bool {
    let p = without_ansi(picked);
    let a = without_ansi(answered);
    let picked = base(cut_window(reference(&p)).0);
    let answered = base(cut_window(reference(&a)).0);
    let p = joined(picked, false);
    let a = joined(answered, false);
    if p.is_empty() || a.is_empty() {
        return false;
    }
    if p == a || alias_or_route(&p, &a) || alias_or_route(&a, &p) {
        return true;
    }
    let named = joined(&name(picked), true);
    !named.is_empty() && named == joined(&name(answered), true)
}
