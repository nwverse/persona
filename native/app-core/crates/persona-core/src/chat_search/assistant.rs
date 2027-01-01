//! Standalone fences as in sdk/go/wire.AssistantCardText. The renderer would normalize line
//! endings, parse examples inside prose and discard the original spans needed by search.

use std::borrow::Cow;

use crate::{markdown_syntax::opening_fence, search_card::Card};

fn take_line<'a>(rest: &mut &'a str) -> (&'a str, &'a str) {
    let end = rest.find(['\r', '\n']).unwrap_or(rest.len());
    let (line, tail) = rest.split_at(end);
    let width = if tail.starts_with("\r\n") {
        2
    } else {
        usize::from(!tail.is_empty())
    };
    let (ending, next) = tail.split_at(width);
    *rest = next;
    (line, ending)
}

fn fence(line: &str) -> Option<(char, usize, &str)> {
    let body = line.trim_start_matches(' ');
    if line.len() - body.len() > 3 {
        return None;
    }
    let (marker, width) = opening_fence(body)?;
    Some((marker, width, body[width..].trim()))
}

/// Keep the two consumers distinct: Web preserves the closing line ending and omits a missing
/// fallback; the hub substitutes its placeholder and writes one LF even at EOF.
pub(super) fn card_text(markdown: &str) -> (Cow<'_, str>, Cow<'_, str>) {
    let unchanged = || (Cow::Borrowed(markdown), Cow::Borrowed(markdown));
    if !markdown.contains('-') || !pattern!(r"(?i)persona-(view|card)").is_match(markdown) {
        return unchanged();
    }
    let (mut visible, mut hub) = (String::new(), String::new());
    let mut rest = markdown;
    let mut untouched = markdown;
    while !rest.is_empty() {
        let start = rest;
        let (line, _) = take_line(&mut rest);
        let Some((marker, width, info)) = fence(line) else {
            continue;
        };
        let body = rest;
        // Skip a whole outer code fence, even when it is not a card.
        let (raw, ending) = loop {
            if rest.is_empty() {
                break (body, "");
            }
            let before = rest;
            let (line, ending) = take_line(&mut rest);
            if matches!(fence(line), Some((c, n, "")) if c == marker && n >= width) {
                break (&body[..body.len() - before.len()], ending);
            }
        };
        let Some(card) = Card::from_info(info) else { continue };
        let prefix = &untouched[..untouched.len() - start.len()];
        let label = card.label(raw);
        visible.push_str(prefix);
        visible.push_str(label.as_deref().unwrap_or_default().trim());
        visible.push_str(ending);
        hub.push_str(prefix);
        hub.push_str(label.as_deref().unwrap_or(Card::UNREADABLE));
        hub.push('\n');
        untouched = rest;
    }
    if untouched.len() == markdown.len() {
        return unchanged();
    }
    visible.push_str(untouched);
    hub.push_str(untouched);
    (Cow::Owned(visible), Cow::Owned(hub))
}
