//! `server/internal/chatsearch/searchtext/index.go`'s searchPlain, not rendered CommonMark.
//! Each line stands alone, even inside emphasis. Keep code verbatim and never case-fold here.

use std::borrow::Cow;
use std::ops::Range;

use regex_lite::{Captures, Regex};

use crate::markdown_syntax::closing_backtick_run;

pub(super) fn search_plain(md: &str) -> Result<String, &'static str> {
    // The hub leaves plain text alone, including its surrounding space.
    if !md.bytes().any(|b| b"*_`#>[~|-+!<\\0123456789".contains(&b)) {
        return Ok(md.to_owned());
    }
    // Normally each code span is restored at most once. Literal occurrences of the hub's
    // reserved code points can also name spans. Bound their total expansion per message.
    let mut code_budget = md.len().max(16 << 20);
    let mut fence: Option<&str> = None;
    let mut out = String::with_capacity(md.len());
    let marker = |s: &str| s.trim_start_matches([' ', '\t']).as_bytes().first().copied();
    for mut line in md.split('\n') {
        if let Some(marker) = fence {
            let t = line.trim();
            if t.starts_with(marker) && t.bytes().all(|b| b == marker.as_bytes()[0]) {
                fence = None;
            } else {
                out.push_str(line);
                out.push('\n');
            }
            continue;
        }
        // Skip impossible anchored matches, but let each original pattern check indentation and width.
        let first = marker(line);
        if matches!(first, Some(b'`' | b'~'))
            && let Some(m) = pattern!(r"^[ \t]{0,3}(`{3,}|~{3,})").find(line)
        {
            fence = Some(m.as_str().trim_start());
            continue;
        }
        if matches!(first, Some(b'-' | b'*' | b'_'))
            && pattern!(r"^[ \t]{0,3}(?:(?:-[ \t]*){3,}|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,})$").is_match(line)
            || matches!(first, Some(b'|' | b':' | b'-'))
                && pattern!(r"^[ \t]*\|?[ \t]*:?-{3,}:?[ \t]*(?:\|[ \t]*:?-{3,}:?[ \t]*)*\|?[ \t]*$").is_match(line)
        {
            continue;
        }
        if first == Some(b'#')
            && let Some(m) = pattern!(r"^[ \t]{0,3}#{1,6}[ \t]+").find(line)
        {
            line = &line[m.end()..];
        }
        while marker(line) == Some(b'>')
            && let Some(m) = pattern!(r"^[ \t]{0,3}>[ \t]?").find(line)
        {
            line = &line[m.end()..];
        }
        if matches!(marker(line), Some(b'-' | b'*' | b'+' | b'0'..=b'9'))
            && let Some(m) = pattern!(r"^[ \t]*(?:[-*+]|[0-9]{1,9}[.)])[ \t]+(?:\[[ xX]\][ \t]+)?").find(line)
        {
            line = &line[m.end()..];
        }
        if line.trim_start().starts_with('|') {
            let row = line
                .trim()
                .trim_matches('|')
                .split('|')
                .map(str::trim)
                .collect::<Vec<_>>()
                .join(" ");
            inline(&row, &mut code_budget, &mut out)?;
        } else {
            inline(line, &mut code_budget, &mut out)?;
        }
        out.push('\n');
    }
    // The Markdown path trims the entire joined index, not the individual lines.
    out.truncate(out.trim_end().len());
    out.drain(..out.len() - out.trim_start().len());
    Ok(out)
}

// Use the same single-rune stand-ins as searchInline. A code span can be surrounded by markup
// but must be opaque to it, including when it contains the code placeholder itself.
const ESCAPED: u32 = 0xe000;
const CODE: u32 = 0xf0000;

fn unescape(c: char) -> char {
    match (c as u32).checked_sub(ESCAPED) {
        Some(ascii @ 0..128) => ascii as u8 as char,
        _ => c,
    }
}

fn inline(line: &str, code_budget: &mut usize, out: &mut String) -> Result<(), &'static str> {
    // Literal reserved escape scalars also decode, even without a backslash in the input.
    if !line
        .bytes()
        .any(|b| matches!(b, b'\\' | b'`' | b'[' | b'<' | b'*' | b'_' | b'~' | 0xee))
    {
        out.push_str(line);
        return Ok(());
    }
    let mut saved = Vec::new();
    let escaped = if line.contains('\\') {
        pattern!(r"\\[\\`*_{}\[\]()#+\-.!|>~<]").replace_all(line, |m: &Captures<'_>| {
            char::from_u32(ESCAPED + u32::from(m[0].as_bytes()[1]))
                .unwrap()
                .to_string()
        })
    } else {
        Cow::Borrowed(line)
    };
    let mut text = if escaped.contains('`') {
        mask_code(&escaped, &mut saved)
    } else {
        escaped.into_owned()
    };
    if text.contains(['[', '<']) {
        for link in [
            pattern!(r"!\[([^\]\n]*)\]\([^)\n]*\)"),
            pattern!(r"\[([^\]\n]+)\]\([^)\n]*\)"),
            pattern!(r"\[([^\]\n]+)\]\[[^\]\n]*\]"),
            pattern!(r"<((?:https?|mailto):[^> \t\n]+)>"),
        ] {
            replace(&mut text, link, "$1");
        }
    }
    if text.contains("**") {
        text = strong(&text);
    }
    if text.contains(['*', '_', '~']) {
        let bold = pattern!(r"(^|[^0-9A-Za-z_])__([^ \t\n_]|[^ \t\n_][^\n]*?[^ \t\n_])__($|[^0-9A-Za-z_])");
        let italic = pattern!(r"(^|[^0-9A-Za-z_])_([^ \t\n_]|[^ \t\n_][^_\n]*?[^ \t\n_])_($|[^0-9A-Za-z_])");
        // A matched underscore pair consumes its boundary. Repeat once for the adjacent pair.
        for (re, replacement) in [
            (bold, "$1$2$3"),
            (bold, "$1$2$3"),
            (pattern!(r"~~([^~\n]+?)~~"), "$1"),
            (pattern!(r"\*([^ \t\n*]|[^ \t\n*][^*\n]*?[^ \t\n*])\*"), "$1"),
            (italic, "$1$2$3"),
            (italic, "$1$2$3"),
        ] {
            replace(&mut text, re, replacement);
        }
    }
    for c in text.chars() {
        if let Some(code) = (c as u32).checked_sub(CODE).and_then(|i| saved.get(i as usize)) {
            *code_budget = code_budget
                .checked_sub(code.len())
                .ok_or("chat search code expansion limit")?;
            out.push_str(code);
        } else {
            out.push(unescape(c));
        }
    }
    Ok(())
}

fn replace(text: &mut String, pattern: &Regex, replacement: &str) {
    if let Cow::Owned(new) = pattern.replace_all(text, replacement) {
        *text = new;
    }
}

fn mask_code(line: &str, saved: &mut Vec<String>) -> String {
    let chars: Vec<char> = line.chars().collect();
    let mut out = String::with_capacity(line.len());
    let mut at = 0;
    while at < chars.len() {
        if chars[at] != '`' {
            out.push(chars[at]);
            at += 1;
            continue;
        }
        let n = chars[at..].iter().take_while(|&&c| c == '`').count();
        at += n;
        let Some(end) = closing_backtick_run(n, &chars, at) else {
            out.extend(&chars[at - n..at]);
            continue;
        };
        let mut code = &chars[at..end];
        if code.starts_with(&[' ']) && code.ends_with(&[' ']) && code.iter().any(|&c| c != ' ') {
            code = &code[1..code.len() - 1];
        }
        // Go's WriteRune emits the replacement character when all reserved scalars are used.
        out.push(char::from_u32(CODE + saved.len() as u32).unwrap_or(char::REPLACEMENT_CHARACTER));
        saved.push(code.iter().copied().map(unescape).collect());
        at = end + n;
    }
    out
}

/// A run closes the nearest opener before it can open. Cut only the two inner stars from each
/// partner so `***word***` still has italics. Unpaired runs survive only between two horizontal
/// spaces or two ASCII operands (`2 ** 3`, `a**b`); a clipped or cross-line bold loses its stars.
fn strong(text: &str) -> String {
    let bytes = text.as_bytes();
    let space = |b: u8| matches!(b, b' ' | b'\t');
    let mut open: Vec<usize> = Vec::new();
    let mut cuts: Vec<Range<usize>> = Vec::new();
    for run in pattern!(r"\*{2,}").find_iter(text) {
        let (start, end) = (run.start(), run.end());
        let left = start.checked_sub(1).map(|i| bytes[i]);
        let right = bytes.get(end).copied();
        if left.is_some_and(|b| !space(b))
            && let Some(i) = open.pop()
        {
            cuts[i].start = cuts[i].end - 2;
            cuts.push(start..start + 2);
            continue;
        }
        if right.is_some_and(|b| !space(b)) {
            open.push(cuts.len());
        }
        let expression = left
            .zip(right)
            .is_some_and(|(a, b)| space(a) && space(b) || a.is_ascii_alphanumeric() && b.is_ascii_alphanumeric());
        cuts.push(if expression { end..end } else { start..end });
    }
    let mut out = String::with_capacity(text.len());
    let mut from = 0;
    for cut in cuts {
        out.push_str(&text[from..cut.start]);
        from = cut.end;
    }
    out.push_str(&text[from..]);
    out
}
