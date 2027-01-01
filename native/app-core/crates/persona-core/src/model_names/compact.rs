use super::parse::{reference, size_token, tier, without_ansi};
use super::{cut_window, display, letters, title_words};

/// A narrow visual label. Keep the full name for tooltips and accessibility.
pub fn compact(input: &str) -> String {
    let clean = without_ansi(input);
    let (stem, window) = cut_window(reference(&clean));
    let name = if stem.contains(char::is_whitespace) {
        title_words(stem)
    } else {
        display(stem).name
    };
    let (name, qualifier) = cut_qualifier(&name);
    let mut words = name.split_whitespace().collect::<Vec<_>>();
    let mut size = window.to_ascii_uppercase();
    if size.is_empty() {
        size = qualifier;
    }
    if size.is_empty() && words.len() > 1 && words.last().is_some_and(|s| size_token(s)) {
        size = words.pop().unwrap_or_default().to_ascii_uppercase();
    }
    let mut short = shorten(&words);
    if !short.is_empty() && !size.is_empty() {
        short.push(' ');
        short.push_str(&size);
    }
    short
}

// Compact names also accept list qualifiers such as "(200 K tokens)". Drop a recommendation
// or status note but only promote a recognized size to a window.
fn cut_qualifier(name: &str) -> (&str, String) {
    let Some((head, inner)) = [('(', ')'), ('（', '）'), ('[', ']')]
        .into_iter()
        .find_map(|(open, close)| name.strip_suffix(close)?.rsplit_once(open))
        .filter(|(head, inner)| !head.trim().is_empty() && !inner.contains(['(', ')', '（', '）', '[', ']']))
    else {
        return (name, String::new());
    };
    let lower = inner.trim().to_ascii_lowercase();
    let value = [" context", " ctx", " tokens", " token", "上下文", "コンテキスト"] // i18n-ignore
        .iter()
        .find_map(|suffix| lower.strip_suffix(suffix))
        .unwrap_or(&lower)
        .trim_end();
    let mut size = String::new();
    if let Some(number) = value.strip_suffix(['k', 'm']) {
        let candidate = format!("{}{}", number.trim_end(), &value[number.len()..]);
        if size_token(&candidate) {
            size = candidate.to_ascii_uppercase();
        }
    }
    (head.trim(), size)
}

fn version(s: &str) -> bool {
    s.starts_with(|c: char| c.is_ascii_digit()) && s.bytes().all(|b| b.is_ascii_digit() || b == b'.')
}

fn codename(s: &str) -> bool {
    letters(s)
        && !matches!(
            s.to_ascii_lowercase().as_str(),
            "flash" | "pro" | "ultra" | "nano" | "lite" | "thinking" | "exp" | "preview" | "experimental"
        )
}

fn without_last<'a>(words: &'a [&str], suffix: &str, min: usize) -> &'a [&'a str] {
    if words.len() >= min && words[words.len() - 1].eq_ignore_ascii_case(suffix) {
        &words[..words.len() - 1]
    } else {
        words
    }
}

fn shorten(words: &[&str]) -> String {
    let Some((&first, rest)) = words.split_first() else {
        return String::new();
    };
    let lower = first.to_ascii_lowercase();
    let Some(&next) = rest.first() else {
        return if lower.starts_with("minimax-") && first.len() > 8 {
            first[8..].into()
        } else {
            first.into()
        };
    };
    let has_word = || rest.iter().any(|w| letters(w));
    match lower.as_str() {
        "claude" if tier(&next.to_ascii_lowercase()) => rest.join(" "),
        "gemini"
            if next.eq_ignore_ascii_case("pro")
                && rest.get(1).is_some_and(|s| s.eq_ignore_ascii_case("orchestrator")) =>
        {
            rest[1..].join(" ")
        }
        "gemini" if next.eq_ignore_ascii_case("orchestrator") => rest.join(" "),
        "gemini" if rest.len() >= 2 && version(next) => {
            if rest.len() == 2 && codename(rest[1]) {
                rest[1].into()
            } else {
                rest.join(" ")
            }
        }
        "doubao" if next.eq_ignore_ascii_case("seed") => without_last(rest, "thinking", 3).join(" "),
        "deepseek" => format!("DS {}", rest.join(" ")),
        "kimi" => without_last(rest, "thinking", 2).join(" "),
        "minimax" => without_last(rest, "highspeed", 2).join(" "),
        "qwen" if rest.len() >= 2 && has_word() => rest.join(" "),
        _ if lower.starts_with("gpt-") && first.len() > 4 && has_word() => {
            format!("{} {}", &first[4..], rest.join(" "))
        }
        _ => words.join(" "),
    }
}
