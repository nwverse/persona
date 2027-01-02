use super::{Code, Comment, Diff, Element, Split, trim, web_whitespace};

#[derive(Clone, Copy)]
enum Head {
    Selected,
    Code,
    Element,
}

fn digits(s: &str) -> bool {
    !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit())
}

fn head(line: &str) -> Option<Head> {
    let (label, number) = trim(line).rsplit_once(' ')?;
    if !digits(number) {
        return None;
    }
    match label {
        "Comment" => Some(Head::Selected),
        "Code comment" => Some(Head::Code),
        "Element comment" => Some(Head::Element),
        _ => None,
    }
}

fn unquote(line: &str) -> Option<&str> {
    let marker = line.trim_start_matches(' ');
    if line.len() - marker.len() > 3 {
        return None;
    }
    let words = marker.strip_prefix('>')?;
    Some(words.strip_prefix(' ').unwrap_or(words))
}

// Reuse the unquoted block across comments. The borrowed suffix remains untouched until
// the block has a recognized header, even when it starts with another Markdown quote.
fn block<'a>(mut text: &'a str, body: &mut String) -> Option<&'a str> {
    body.clear();
    while !text.is_empty() {
        let (line, rest) = text.split_once('\n').unwrap_or((text, ""));
        let Some(words) = unquote(line) else { break };
        body.push_str(words);
        body.push('\n');
        text = rest;
    }
    (!trim(body).is_empty()).then(|| trim(text))
}

pub(super) fn split(text: &str) -> Option<Split<'_>> {
    // /^\s*\n/ removes leading blank lines, not indentation on the first content line.
    let leading = text.len() - text.trim_start_matches(web_whitespace).len();
    let start = text[..leading].rfind('\n').map_or(0, |i| i + 1);
    let mut body = String::new();
    let rest = block(&text[start..], &mut body)?;
    let first = trim(&body);
    let mut result = Split {
        quote: None,
        comments: Vec::new(),
        rest,
    };
    if let Some(comment) = parse(first) {
        result.comments.push(comment);
    } else {
        result.quote = Some(first.into());
    }
    while let Some(rest) = block(result.rest, &mut body) {
        let next = trim(&body);
        if head(next.split('\n').next()?).is_none() {
            break;
        }
        if let Some(comment) = parse(next) {
            result.comments.push(comment);
        }
        result.rest = rest;
    }
    Some(result)
}

fn next_line<'a>(text: &mut &'a str) -> &'a str {
    let (line, rest) = text.split_once('\n').unwrap_or((text, ""));
    *text = rest;
    line
}

fn selected(mut text: &str) -> Comment<'static> {
    if trim(text.split('\n').next().unwrap_or_default()) == "Selected text:" {
        next_line(&mut text);
    }
    let mut words = String::new();
    while !text.is_empty() {
        let mut rest = text;
        let Some(line) = unquote(next_line(&mut rest)) else {
            break;
        };
        words.push_str(line);
        words.push('\n');
        text = rest;
    }
    // Once an unquoted blank separates the note, a leading '>' belongs to the note.
    Comment {
        quoted: trim(&words).to_owned().into(),
        note: trim(text).to_owned().into(),
        code: None,
        element: None,
    }
}

fn location(value: &str) -> Option<(&str, u64, u64)> {
    let (file, range) = value.rsplit_once(':')?;
    let (from, to) = range.split_once('-').unwrap_or((range, range));
    if !digits(from) || !digits(to) {
        return None;
    }
    Some((file, from.parse().ok()?, to.parse().ok()?))
}

fn omitted(value: &str) -> Option<i64> {
    let (shown, all) = value
        .strip_prefix("the first ")?
        .strip_suffix(" lines")?
        .split_once(" of ")?;
    if !digits(shown) || !digits(all) {
        return None;
    }
    Some(all.parse::<i64>().ok()? - shown.parse::<i64>().ok()?)
}

fn single_line(value: &str) -> bool {
    !value.contains(['\r', '\u{2028}', '\u{2029}'])
}

fn parse(mut block: &str) -> Option<Comment<'static>> {
    let kind = head(next_line(&mut block))?;
    if matches!(kind, Head::Selected) {
        return Some(selected(block));
    }
    let mut file = None;
    let mut old = false;
    let mut diff = None;
    let (mut url, mut selector, mut component, mut source, mut text) = (None, None, None, None, None);
    let mut skipped = 0;
    while !block.is_empty() && !block.starts_with("```") {
        let line = next_line(&mut block);
        let Some((key, value)) = line.split_once(':') else {
            continue;
        };
        if !single_line(value) {
            continue;
        }
        let value = value.strip_prefix(' ').unwrap_or(value);
        match (kind, key) {
            (Head::Code, "File") => file = location(value).or(file),
            (Head::Code, "Side") => old = value == "old",
            (Head::Code, "Diff") => {
                let label = Diff::from(value.to_owned());
                if !matches!(label, Diff::Unknown) {
                    diff = Some(label);
                }
            }
            (Head::Element, "Page") => url = Some(value.into()),
            (Head::Element, "Element") => selector = Some(value.into()),
            (Head::Element, "Component") => {
                let (name, src) = value
                    .strip_suffix(')')
                    .and_then(|v| v.split_once(" ("))
                    .unwrap_or((value, ""));
                component = (!name.is_empty()).then(|| name.into());
                if !src.is_empty() {
                    source = Some(src.into());
                }
            }
            (Head::Element, "Source") => source = Some(value.into()),
            (Head::Element, "Text") => text = Some(value.into()),
            (_, "Truncated") => skipped = omitted(value).unwrap_or(skipped),
            _ => {}
        }
    }
    let mut quoted = "";
    let mut note = "";
    let mut lang = None;
    if !block.is_empty() {
        let fence = block;
        let open = next_line(&mut block);
        if single_line(open) {
            let suffix = open.trim_start_matches('`');
            let close = &open[..open.len() - suffix.len()];
            lang = (!suffix.is_empty()).then(|| suffix.to_owned());
            quoted = block;
            while !block.is_empty() {
                let start = quoted.len() - block.len();
                if next_line(&mut block) == close {
                    // Strip the separator before the closing fence, not a blank line of code.
                    quoted = &quoted[..start.saturating_sub(1)];
                    note = trim(block);
                    break;
                }
            }
        } else {
            note = trim(fence);
        }
    }
    let mut comment = Comment {
        quoted: quoted.to_owned().into(),
        note: note.to_owned().into(),
        code: None,
        element: None,
    };
    match kind {
        Head::Selected => return None,
        Head::Code => {
            let (file, from, to) = file?;
            comment.code = Some(Code {
                file: file.into(),
                from,
                to,
                old,
                diff,
                lang,
                omitted: skipped,
            });
        }
        Head::Element => {
            comment.element = Some(Element {
                url: url?,
                selector: selector?,
                component,
                source,
                text,
                omitted: skipped,
            });
        }
    }
    Some(comment)
}
