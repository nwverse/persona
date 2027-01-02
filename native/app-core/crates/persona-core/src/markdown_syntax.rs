//! Delimiter rules shared by rendering, stream repair and search. Each caller owns indentation,
//! line endings and the treatment of unmatched markers.

pub(crate) fn opening_fence(line: &str) -> Option<(char, usize)> {
    let character = line.chars().next()?;
    if !matches!(character, '`' | '~') {
        return None;
    }
    let count = line.chars().take_while(|next| *next == character).count();
    if count < 3 || character == '`' && line.chars().skip(count).any(|next| next == '`') {
        return None;
    }
    Some((character, count))
}

/// Inline code closes on a run of exactly the opening width, not a longer run.
#[cfg(any(feature = "markdown", feature = "chat-search"))]
pub(crate) fn closing_backtick_run(count: usize, c: &[char], from: usize) -> Option<usize> {
    let mut j = from;
    while j < c.len() {
        if c[j] != '`' {
            j += 1;
            continue;
        }
        let mut n = 0;
        while j + n < c.len() && c[j + n] == '`' {
            n += 1;
        }
        if n == count {
            return Some(j);
        }
        j += n;
    }
    None
}
