//! Swift `ToolNaming.subject` and `arguments` share a field priority, not a conversion policy.

use std::collections::BTreeSet;

use serde::Serialize;
use serde_json::{Map, Number, Value};
use unicode_normalization::UnicodeNormalization;
use unicode_segmentation::UnicodeSegmentation;

use super::names::humanize;
use crate::apple_text::{is_apple_whitespace, trim_whitespaces};

const SUBJECT_KEYS: &[&str] = &[
    "description",
    "title",
    "subject",
    "name",
    "file_path",
    "filePath",
    "notebook_path",
    "path",
    "url",
    "uri",
    "query",
    "pattern",
    "command",
    "prompt",
];

fn newline(c: char) -> bool {
    matches!(c, '\n'..='\r' | '\u{85}' | '\u{2028}' | '\u{2029}')
}

pub(super) fn trim(text: &str) -> &str {
    text.trim_matches(|c| is_apple_whitespace(c) || newline(c))
}

pub(super) fn basename(path: &str) -> &str {
    path.rsplit(['/', '\\']).find(|s| !s.is_empty()).unwrap_or(path)
}

fn text(value: &Value) -> Option<&str> {
    value.as_str().map(trim).filter(|s| !s.is_empty())
}

fn first_line(text: &str) -> &str {
    text.split(newline)
        .map(trim_whitespaces)
        .find(|s| !s.is_empty())
        .unwrap_or_default()
}

pub(super) fn subject(input: &Value) -> String {
    let Some(fields) = input.as_object() else {
        return String::new();
    };
    for &key in SUBJECT_KEYS {
        if let Some(value) = fields.get(key).and_then(text) {
            return match key {
                "file_path" | "filePath" | "notebook_path" | "path" => basename(value),
                _ => first_line(value),
            }
            .to_owned();
        }
    }
    fields
        .iter()
        .filter_map(|(key, value)| Some((key, text(value)?)))
        .min_by(|(a, _), (b, _)| a.nfc().cmp(b.nfc()))
        .map(|(_, value)| first_line(value).to_owned())
        .unwrap_or_default()
}

/// JSONValue reads *every* number as Double. In a top-level scalar or a flat list,
/// Int(exactly:) precedes Double's shortest representation. JSONEncoder instead
/// writes Double directly (including -0, and scientific notation past 2^53).
fn number(value: &Number, nested: bool) -> String {
    let n = value.as_f64().expect("finite JSON number");
    if nested && n == 0.0 && n.is_sign_negative() {
        return "-0".into();
    }
    if n.fract() == 0.0
        && (i64::MIN as f64..-(i64::MIN as f64)).contains(&n)
        && (!nested || n.abs() <= 9_007_199_254_740_992.0)
    {
        return (n as i64).to_string();
    }
    // Use serde_json's shortest round-tripping digits (ties to even, unlike Rust
    // LowerExp). Swift uses a different exponent threshold and at least two digits.
    let shortest = Number::from_f64(n).expect("finite Double").to_string();
    if let Some((mantissa, exponent)) = shortest.split_once('e') {
        let exponent: i32 = exponent.parse().expect("base-ten exponent");
        return format!("{mantissa}e{exponent:+03}");
    }
    if n.abs() >= 1e-4 && n.fract() != 0.0 {
        return shortest;
    }
    // Move the decimal point without rounding again (e.g. 0.00001 or 2^53 + 2).
    let unsigned = shortest.trim_start_matches('-');
    let dot = unsigned.find('.').unwrap_or(unsigned.len());
    let raw = unsigned.replace('.', "");
    let exponent = dot as i32 - 1 - (raw.len() - raw.trim_start_matches('0').len()) as i32;
    let mut mantissa = raw.trim_matches('0').to_owned();
    if mantissa.len() > 1 {
        mantissa.insert(1, '.');
    }
    let sign = if n < 0.0 { "-" } else { "" };
    format!("{sign}{mantissa}e{exponent:+03}")
}

pub(super) fn scalar(value: &Value) -> Option<String> {
    match value {
        Value::String(s) => Some(s.clone()),
        Value::Number(n) => Some(number(n, false)),
        Value::Bool(b) => Some(b.to_string()),
        Value::Null | Value::Array(_) | Value::Object(_) => None,
    }
}

const CAP: usize = 300;

fn prefix(text: &str, count: usize) -> &str {
    if text.len() <= count {
        return text;
    }
    text.grapheme_indices(true)
        .nth(count)
        .map_or(text, |(end, _)| &text[..end])
}

// A following combining mark may still extend the final grapheme. Stop only after
// seeing the start of the next one, and never copy a whole long field for a preview.
fn full(out: &str) -> bool {
    out.len() > CAP && out.graphemes(true).nth(CAP).is_some()
}

fn preview_join<'a>(parts: impl Iterator<Item = std::borrow::Cow<'a, str>>, separator: &str) -> String {
    let mut out = String::new();
    for (index, part) in parts.enumerate() {
        if index > 0 {
            out.push_str(separator);
        }
        out.push_str(prefix(&part, CAP + 1));
        if full(&out) {
            break;
        }
    }
    out
}

fn quoted(text: &str, out: &mut String) {
    // Escaping a character cannot shrink its display prefix.
    out.push_str(&serde_json::to_string(prefix(text, CAP + 1)).expect("JSON string"));
}

// JSONEncoder.sortedKeys orders the encoded keys by UTF-8 (not Swift String's NFC
// order for the outer row IDs). serde_json's default map already has that order.
fn compact(value: &Value, out: &mut String) {
    match value {
        Value::String(text) => quoted(text, out),
        Value::Number(n) => out.push_str(&number(n, true)),
        Value::Array(values) => {
            out.push('[');
            for (index, item) in values.iter().enumerate() {
                if index > 0 {
                    out.push(',');
                }
                compact(item, out);
                if full(out) {
                    return;
                }
            }
            out.push(']');
        }
        Value::Object(fields) => {
            out.push('{');
            for (index, (key, item)) in fields.iter().enumerate() {
                if index > 0 {
                    out.push(',');
                }
                quoted(key, out);
                if full(out) {
                    return;
                }
                out.push(':');
                compact(item, out);
                if full(out) {
                    return;
                }
            }
            out.push('}');
        }
        _ => out.push_str(&value.to_string()),
    }
}

#[derive(Debug, Serialize, PartialEq, Eq)]
pub struct Argument {
    pub id: String,
    pub label: String,
    pub value: String,
    pub code: bool,
    pub lines: u8,
}

fn argument(id: &str, input: &Value) -> Option<Argument> {
    let (mut value, code, lines) = match input {
        Value::String(s) => {
            let text = trim(s);
            if text.is_empty() {
                return None;
            }
            let token = text.is_ascii() && !text.contains(char::is_whitespace);
            if text.contains(newline) {
                let lines = text
                    .split(newline)
                    .filter(|line| !line.chars().all(char::is_whitespace))
                    .map(Into::into);
                (preview_join(lines, "\n"), false, 3)
            } else {
                (prefix(text, CAP).to_owned(), token, 1)
            }
        }
        Value::Null => ("null".into(), true, 1),
        Value::Bool(_) | Value::Number(_) => (scalar(input)?, true, 1),
        Value::Object(o) if o.is_empty() => return None,
        Value::Array(a) if a.is_empty() => return None,
        Value::Array(a) if a.iter().all(|v| !v.is_array() && !v.is_object()) => {
            let values = a.iter().filter_map(|value| match value {
                Value::String(text) => Some(text.as_str().into()),
                _ => scalar(value).map(Into::into),
            });
            (preview_join(values, ", "), true, 1)
        }
        Value::Array(_) | Value::Object(_) => {
            let mut json = String::new();
            compact(input, &mut json);
            (json, true, 1)
        }
    };
    // Determine the face and line budget from the full text before cutting Swift Characters.
    value.truncate(prefix(&value, CAP).len());
    Some(Argument {
        id: id.to_owned(),
        label: humanize(id),
        value,
        code,
        lines,
    })
}

fn ordered_keys(fields: &Map<String, Value>) -> impl Iterator<Item = &str> {
    let mut rest: Vec<_> = fields
        .keys()
        .map(String::as_str)
        .filter(|key| !SUBJECT_KEYS.contains(key))
        .collect();
    rest.sort_by(|a, b| a.nfc().cmp(b.nfc()));
    SUBJECT_KEYS.iter().copied().chain(rest)
}

pub(super) fn rows(input: &Value, skipping: &[String]) -> Vec<Argument> {
    let Some(fields) = input.as_object() else {
        return Vec::new();
    };
    // Swift compares strings by canonical equivalence; retain the original spelling in the row id.
    let skip: BTreeSet<String> = skipping.iter().map(|s| s.nfc().collect()).collect();
    ordered_keys(fields)
        .filter(|key| skip.is_empty() || !skip.contains(&key.nfc().collect::<String>()))
        .filter_map(|key| argument(key, fields.get(key)?))
        .collect()
}
