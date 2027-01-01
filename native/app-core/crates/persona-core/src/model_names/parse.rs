//! Model reference syntax shared with local search. Keep slices of the original spelling:
//! a folded search label, a comparison key and a display name are different consumers.

use std::borrow::Cow;

pub(crate) fn without_ansi(mut s: &str) -> Cow<'_, str> {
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

// Both delimiters are ASCII. A matching window therefore starts and ends on scalar
// boundaries, even in a reference with a non-ASCII model or route.
fn find_ascii(s: &str, delimiter: &str) -> Option<usize> {
    s.as_bytes()
        .windows(delimiter.len())
        .position(|part| part.eq_ignore_ascii_case(delimiter.as_bytes()))
}

pub(crate) fn reference(clean: &str) -> &str {
    let saved = find_ascii(clean, " and saved as ").filter(|&i| i > 0);
    unwrapped(&clean[..saved.unwrap_or(clean.len())])
}

pub(super) fn unwrapped(s: &str) -> &str {
    let s = s.trim_matches(|c: char| c.is_whitespace() || matches!(c, '`' | '*' | '"' | '\''));
    if s.starts_with('<') && s.ends_with('>') { "" } else { s }
}

pub(super) fn digits(value: &str) -> bool {
    !value.is_empty() && value.bytes().all(|c| c.is_ascii_digit())
}

pub(super) fn size_token(s: &str) -> bool {
    s.strip_suffix(['m', 'M', 'k', 'K'])
        .is_some_and(|n| digits(n) || n.split_once('.').is_some_and(|(a, b)| digits(a) && digits(b)))
}

pub(crate) fn window(s: &str) -> (&str, &str) {
    let (base, size) = if let Some(parts) = s.strip_suffix(']').and_then(|s| s.rsplit_once('[')) {
        parts
    } else if let Some((base, text)) = s.strip_suffix(')').and_then(|s| s.rsplit_once('('))
        && let Some((size, unit)) = text.trim().rsplit_once(char::is_whitespace)
        && unit.eq_ignore_ascii_case("context")
    {
        (base, size.trim())
    } else {
        return (s, "");
    };
    if size_token(size) {
        (base.trim_end(), size)
    } else {
        (s, "")
    }
}

/// Strip a gateway route, a region/vendor prefix, a deployment suffix and then one snapshot.
pub(crate) fn base(s: &str) -> &str {
    let base = s.rsplit('/').next().unwrap_or_default();
    let base = base.strip_prefix('~').unwrap_or(base);
    const PREFIX: &str = "anthropic.";
    let base = match find_ascii(base, PREFIX) {
        Some(i)
            if i == 0
                || base[..i].strip_suffix('.').is_some_and(|region| {
                    (1..=8).contains(&region.len()) && region.bytes().all(|c| c.is_ascii_alphabetic())
                }) =>
        {
            &base[i + PREFIX.len()..]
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
    without_date(base)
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
    // Eight digits are unconditional. Six can be an opaque number, so check month and day.
    if !base.is_empty()
        && digits(date)
        && (date.len() == 8
            || date.len() == 6 && ("01"..="12").contains(&&date[2..4]) && ("01"..="31").contains(&&date[4..]))
    {
        return base;
    }
    s
}

pub(super) fn tier(lower: &str) -> bool {
    matches!(lower, "opus" | "sonnet" | "haiku" | "fable")
}

/// Accept the tier either before or after the version, but never in the middle of a variant.
pub(crate) fn claude(lower: &str) -> Option<(&str, &str)> {
    let rest = lower.strip_prefix("claude-").unwrap_or(lower);
    if tier(rest) {
        return Some((rest, ""));
    }
    let rest = lower.strip_prefix("claude-")?;
    let (name, version) = match rest.split_once('-')? {
        (first, version) if tier(first) => (first, version),
        _ => {
            let (version, last) = rest.rsplit_once('-')?;
            (last, version)
        }
    };
    (tier(name) && version.split('-').all(|s| s.len() <= 2 && digits(s))).then_some((name, version))
}

pub(crate) fn gpt(lower: &str) -> Option<&str> {
    let rest = lower.strip_prefix("gpt-")?;
    rest.split('-').all(|s| !s.is_empty()).then_some(rest)
}
