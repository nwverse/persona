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
        let mut name = String::with_capacity(tier.len() + 1 + version.len());
        push_title(&mut name, tier);
        if !version.is_empty() {
            name.push(' ');
            name.extend(version.chars().map(|c| if c == '-' { '.' } else { c }));
        }
        return name;
    }
    if let Some(rest) = gpt(&lower) {
        let mut parts = rest.split('-');
        let mut name = String::with_capacity(lower.len());
        name.push_str("GPT-");
        name.push_str(parts.next().unwrap_or_default());
        for part in parts {
            name.push(' ');
            push_title(&mut name, part);
        }
        return name;
    }
    if model.contains(char::is_whitespace) {
        return title_words(model);
    }
    if model != lower {
        return model.to_owned();
    }
    let mut name = String::with_capacity(model.len());
    for part in model.split(['-', '_', ':']).filter(|w| !w.is_empty()) {
        if !name.is_empty() {
            name.push(' ');
        }
        push_word(&mut name, part);
    }
    name
}

fn push_title(out: &mut String, text: &str) {
    let mut chars = text.chars();
    if let Some(first) = chars.next() {
        out.extend(first.to_uppercase());
        out.push_str(chars.as_str());
    }
}

fn letters(s: &str) -> bool {
    !s.is_empty() && s.bytes().all(|b| b.is_ascii_alphabetic())
}

fn push_word(out: &mut String, w: &str) {
    use parse::digits;
    match w {
        "deepseek" => out.push_str("DeepSeek"),
        "minimax" => out.push_str("MiniMax"),
        "openai" => out.push_str("OpenAI"),
        _ if w.strip_prefix('o').is_some_and(digits) => out.push_str(w),
        _ if (w.len() <= 4 && letters(w) && !w.contains(['a', 'e', 'i', 'o', 'u', 'y']))
            || w.strip_suffix(['b', 'k', 'm']).is_some_and(digits) =>
        {
            let start = out.len();
            out.push_str(w);
            out[start..].make_ascii_uppercase();
        }
        _ => push_title(out, w),
    }
}

fn title_words(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for w in s.split_whitespace() {
        if !out.is_empty() {
            out.push(' ');
        }
        if w.bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'.')
        {
            push_word(&mut out, w);
        } else {
            out.push_str(w);
        }
    }
    out
}

fn joined(s: &str, hyphens: bool) -> String {
    // Lowercase the whole string before splitting for contextual Unicode casing.
    let lower = s.to_lowercase();
    let separator = |c: char| c.is_whitespace() || c == '_' || hyphens && c == '-';
    if !lower.contains(separator) {
        return lower;
    }
    let mut out = String::with_capacity(lower.len());
    for part in lower.split(separator).filter(|w| !w.is_empty()) {
        if !out.is_empty() {
            out.push('-');
        }
        out.push_str(part);
    }
    out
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
