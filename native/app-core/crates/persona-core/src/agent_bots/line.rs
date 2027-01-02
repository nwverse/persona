//! Row previews follow agents.botLine: PushText, one line, then the first 200 Unicode scalars.

use std::borrow::Cow;
use std::sync::LazyLock;

use regex_lite::Regex;
use serde::{Deserialize, Deserializer};

pub(super) fn read<'de, D: Deserializer<'de>>(d: D) -> Result<String, D::Error> {
    let text = crate::projection_input::Text::deserialize(d)?;
    Ok(bot_line(&text.0).into_owned())
}

pub(super) fn bot_line(source: &str) -> Cow<'_, str> {
    if matches!(source.trim(), "" | "NO_REPLY") {
        return Cow::Borrowed("");
    }
    // These words cannot contain Markdown syntax, a code indent or any whitespace
    // to collapse. Keep all other inputs on the shared visible-text reader.
    if source.len() <= 200
        && source.as_bytes().first().is_some_and(u8::is_ascii_alphanumeric)
        && !source.ends_with(' ')
        && !source.contains("  ")
        && source.bytes().all(|b| b.is_ascii_alphanumeric() || b == b' ')
    {
        return Cow::Borrowed(source);
    }
    let flattened;
    let markdown = if source.contains('|') && source.contains("---") {
        flattened = source.split('\n').map(table).collect::<Vec<_>>().join("\n");
        &flattened
    } else {
        source
    };
    let visible = crate::visible_text::plain(markdown);
    let mut line = String::with_capacity(visible.len().min(200));
    for word in visible
        .lines()
        .flat_map(|s| s.trim_matches([' ', '·']).split_whitespace())
    {
        if !line.is_empty() {
            line.push(' ');
        }
        // A scalar is at most four bytes. Keep enough of a long word to
        // decide whether the original 200-scalar cut needs an ellipsis.
        let limit = (4 * 200 + 1_usize).saturating_sub(line.len());
        if word.len() >= limit {
            line.push_str(&word[..word.ceil_char_boundary(limit)]);
            break;
        }
        line.push_str(word);
    }
    if let Some((end, _)) = line.char_indices().nth(200) {
        line.truncate(end);
        line.push('…');
    }
    Cow::Owned(line)
}

// The node can already have flattened a table. Mask code spans at the same byte offsets
// so a pipe in code is neither a delimiter nor a cell boundary (textfmt.oneLineTables).
fn table(line: &str) -> Cow<'_, str> {
    static CODE: LazyLock<Regex> = LazyLock::new(|| Regex::new(r"`+[^`]*`+").unwrap());
    static DIVIDER: LazyLock<Regex> = LazyLock::new(|| Regex::new(r"\|(?:\s*:?-{3,}:?\s*\|){2,}").unwrap());
    let bare = CODE.replace_all(line, |m: &regex_lite::Captures<'_>| "x".repeat(m[0].len()));
    let mut dividers = DIVIDER.find_iter(&bare).peekable();
    if dividers.peek().is_none() {
        return Cow::Borrowed(line);
    }
    let mut cells = Vec::new();
    let mut start = 0;
    for (at, _) in bare.match_indices('|').chain([(line.len(), "")]) {
        if at < start {
            continue;
        }
        let cell = line[start..at].trim();
        if !cell.is_empty() {
            cells.push(cell);
        }
        start = dividers.next_if(|d| d.start() == at).map_or(at + 1, |d| d.end());
    }
    if cells.len() < 2 {
        Cow::Borrowed(line)
    } else {
        Cow::Owned(cells.join(" · "))
    }
}
