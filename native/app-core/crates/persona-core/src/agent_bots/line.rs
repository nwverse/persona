//! Row previews follow agents.botLine: PushText, one line, then the first 200 Unicode scalars.

use std::borrow::Cow;
use std::sync::LazyLock;

use regex_lite::Regex;
use serde::{Deserialize, Deserializer};

pub(super) fn read<'de, D: Deserializer<'de>>(d: D) -> Result<String, D::Error> {
    String::deserialize(d).map(|s| bot_line(&s))
}

pub(super) fn bot_line(source: &str) -> String {
    if matches!(source.trim(), "" | "NO_REPLY") {
        return String::new();
    }
    let flattened;
    let markdown = if source.contains('|') && source.contains("---") {
        flattened = source.split('\n').map(table).collect::<Vec<_>>().join("\n");
        &flattened
    } else {
        source
    };
    let mut line = crate::visible_text::plain(markdown)
        .lines()
        .flat_map(|s| s.trim_matches([' ', '·']).split_whitespace())
        .collect::<Vec<_>>()
        .join(" ");
    if let Some((end, _)) = line.char_indices().nth(200) {
        line.truncate(end);
        line.push('…');
    }
    line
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
