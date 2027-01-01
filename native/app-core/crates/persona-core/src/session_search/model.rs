//! Only the case-folded search label (`sessionModelId` and `modelDisplayName` on Web). Never
//! use it for identity or selection. The `model:` predicate separately checks the raw id and launcher.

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

fn display(raw: &str) -> String {
    let clean = without_ansi(raw);
    let saved = clean.to_ascii_lowercase().find(" and saved as ").filter(|&i| i > 0);
    let text = &clean[..saved.unwrap_or(clean.len())];
    let text = text.trim_matches(|c: char| c.is_whitespace() || matches!(c, '`' | '*' | '"' | '\''));
    if text.is_empty() || (text.starts_with('<') && text.ends_with('>')) {
        return String::new();
    }
    let base = without_window(text)
        .trim_end_matches('/')
        .rsplit('/')
        .next()
        .unwrap_or("");
    let base = base.strip_prefix('~').unwrap_or(base);
    let folded = base.to_ascii_lowercase();
    let base = match folded.split_once("anthropic.") {
        Some((prefix, tail))
            if prefix.is_empty()
                || prefix.strip_suffix('.').is_some_and(|region| {
                    (1..=8).contains(&region.len()) && region.bytes().all(|c| c.is_ascii_alphabetic())
                }) =>
        {
            &base[base.len() - tail.len()..]
        }
        _ => base,
    };
    let base = base
        .rsplit_once('@')
        .filter(|(s, _)| !s.is_empty())
        .map_or(base, |(s, _)| s);
    let base = match base.rsplit_once("-v") {
        Some((id, version))
            if version
                .split_once(':')
                .is_some_and(|(major, minor)| digits(major) && digits(minor)) =>
        {
            id
        }
        _ => base,
    };
    let base = without_date(base);
    let lower = base.to_lowercase();
    if let Some(rest) = lower.strip_prefix("claude-") {
        let parts = rest.split('-').collect::<Vec<_>>();
        let tier = |s: &str| matches!(s, "opus" | "sonnet" | "haiku" | "fable");
        let version = |xs: &[&str]| xs.iter().all(|s| s.len() <= 2 && digits(s));
        match parts.as_slice() {
            [name, v @ ..] if tier(name) && version(v) => return format!("{name} {}", v.join(".")).trim_end().into(),
            [v @ .., name] if tier(name) && version(v) => return format!("{name} {}", v.join(".")).trim_end().into(),
            _ => (),
        }
    }
    if let Some(rest) = lower.strip_prefix("gpt-")
        && rest.split('-').all(|s| !s.is_empty())
    {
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

fn digits(value: &str) -> bool {
    !value.is_empty() && value.bytes().all(|c| c.is_ascii_digit())
}

fn without_window(s: &str) -> &str {
    let (base, size) = if let Some((base, size)) = s.strip_suffix(']').and_then(|s| s.rsplit_once('[')) {
        (base, size)
    } else if let Some((base, text)) = s.strip_suffix(')').and_then(|s| s.rsplit_once('('))
        && let Some((size, unit)) = text.trim().rsplit_once(char::is_whitespace)
        && unit.eq_ignore_ascii_case("context")
    {
        (base, size.trim())
    } else {
        return s;
    };
    if let Some(n) = size.strip_suffix(['m', 'M', 'k', 'K'])
        && (digits(n) || n.split_once('.').is_some_and(|(a, b)| digits(a) && digits(b)))
    {
        return base.trim_end();
    }
    s
}

fn without_date(s: &str) -> &str {
    let Some((before, end)) = s.rsplit_once('-') else {
        return s;
    };
    let (base, date) = if end.len() <= 2 && digits(end) {
        before.rsplit_once('-').unwrap_or((before, end))
    } else {
        (before, end)
    };
    if !base.is_empty()
        && digits(date)
        && (date.len() == 8
            || date.len() == 6 && ("01"..="12").contains(&&date[2..4]) && ("01"..="31").contains(&&date[4..]))
    {
        return base;
    }
    s
}

fn without_ansi(mut s: &str) -> std::borrow::Cow<'_, str> {
    if !s.contains("\x1b[") {
        return s.into();
    }
    let mut clean = String::new();
    while let Some((plain, rest)) = s.split_once("\x1b[") {
        clean.push_str(plain);
        let command = rest.trim_start_matches(|c: char| c.is_ascii_digit() || c == ';');
        if matches!(command.as_bytes().first(), Some(b'@'..=b'~')) {
            s = &command[1..];
        } else {
            clean.push_str("\x1b[");
            s = rest;
        }
    }
    clean.push_str(s);
    clean.into()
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
