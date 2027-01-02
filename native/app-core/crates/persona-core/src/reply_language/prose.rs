//! The node filters each line in this order. These are deliberately not full Markdown rules.

use std::borrow::Cow;

use super::{Counts, script};

pub(super) fn count(sample: &str) -> Counts {
    let mut counts = Counts::default();
    let mut fence: Option<&str> = None;
    for line in sample.split_inclusive('\n') {
        let marker = fence_marker(line);
        if let Some(open) = fence {
            if marker.is_some_and(|close| close.starts_with(open)) {
                fence = None;
            }
        } else if marker.is_some() {
            fence = marker;
        } else {
            let line = drop_inline_code(line);
            words(&drop_targets(&line), &mut counts);
            counts.finish_word();
        }
    }
    counts
}

fn fence_marker(line: &str) -> Option<&str> {
    let mut line = line.trim_start_matches([' ', '\t', '>']);
    for prefix in ["- ", "* ", "+ "] {
        line = line.strip_prefix(prefix).unwrap_or(line);
    }
    let line = line.trim_start_matches(' ');
    let marker = *line.as_bytes().first()?;
    if !matches!(marker, b'`' | b'~') {
        return None;
    }
    let n = line.bytes().take_while(|&b| b == marker).count();
    (n >= 3 && (marker == b'~' || !line[n..].contains('`'))).then_some(&line[..n])
}

fn next_ticks(line: &str) -> Option<(&str, usize, &str)> {
    let (before, ticks) = line.split_at(line.find('`')?);
    let rest = ticks.trim_start_matches('`');
    Some((before, ticks.len() - rest.len(), rest))
}

fn drop_inline_code(mut line: &str) -> Cow<'_, str> {
    if !line.contains('`') {
        return Cow::Borrowed(line);
    }
    let mut out = String::with_capacity(line.len());
    while let Some((before, open, after)) = next_ticks(line) {
        out.push_str(before);
        line = after; // An unmatched run disappears without inserting a word break.
        let mut rest = after;
        while let Some((_, close, tail)) = next_ticks(rest) {
            if open == close {
                out.push(' ');
                line = tail;
                break;
            }
            rest = tail;
        }
    }
    out.push_str(line);
    Cow::Owned(out)
}

fn drop_targets(mut line: &str) -> Cow<'_, str> {
    if !line.contains([']', '<']) {
        return Cow::Borrowed(line);
    }
    let mut out = String::with_capacity(line.len());
    while let Some(i) = line.find([']', '<']) {
        out.push_str(&line[..i]);
        line = &line[i..];
        let end = match line.as_bytes() {
            [b']', b'(', ..] => line.find(')'),
            [b'<', b'a'..=b'z' | b'A'..=b'Z' | b'/' | b'!', ..] => line.find('>'),
            _ => None,
        };
        if let Some(end) = end {
            out.push(' ');
            line = &line[end + 1..];
        } else {
            out.push(line.as_bytes()[0] as char);
            line = &line[1..];
        }
    }
    out.push_str(line);
    Cow::Owned(out)
}

fn address(run: &str) -> bool {
    run.contains(['/', '\\', '@'])
        || run
            .as_bytes()
            .windows(3)
            .any(|w| w[1] == b'.' && w[0].is_ascii_alphanumeric() && w[2].is_ascii_alphanumeric())
}

// CJK characters and punctuation delimit address runs even without surrounding spaces. Keep the
// delimiters themselves: some (including full-width Latin) still carry a letter for the counter.
fn words(line: &str, counts: &mut Counts) {
    let mut start = 0;
    for (i, c) in line.char_indices().chain([(line.len(), ' ')]) {
        let space = c.is_whitespace();
        if space
            || (!c.is_ascii()
                && (script::han(c) || script::kana(c) || matches!(c as u32, 0x3000..=0x303f | 0xff00..=0xffef)))
        {
            if start < i {
                let run = &line[start..i];
                if !address(run) {
                    for letter in run.chars() {
                        counts.push(letter);
                    }
                }
                // Only nonempty runs emitted a space. A full-width Latin delimiter can
                // still start a word that continues into the next run, even across spaces.
                counts.finish_word();
            }
            if !space {
                counts.push(c);
            }
            start = i + c.len_utf8();
        }
    }
}
