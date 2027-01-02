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

// Keep a slice of the untouched suffix. Splitting the whole suffix into lines for
// every comment would make reading many small blocks quadratic.
fn block(mut text: &str) -> Option<(String, &str)> {
    let mut lines = Vec::new();
    while !text.is_empty() {
        let (line, rest) = text.split_once('\n').unwrap_or((text, ""));
        let Some(body) = unquote(line) else { break };
        lines.push(body);
        text = rest;
    }
    let body = lines.join("\n");
    let quote = trim(&body);
    (!quote.is_empty()).then(|| (quote.into(), trim(text)))
}

pub(super) fn split(text: &str) -> Option<Split<'_>> {
    // /^\s*\n/ removes leading blank lines, not indentation on the first content line.
    let leading = text.len() - text.trim_start_matches(web_whitespace).len();
    let start = text[..leading].rfind('\n').map_or(0, |i| i + 1);
    let (first, rest) = block(&text[start..])?;
    let mut result = Split {
        quote: None,
        comments: Vec::new(),
        rest,
    };
    if let Some(comment) = parse(&first) {
        result.comments.push(comment);
    } else {
        result.quote = Some(first);
    }
    while let Some((next, rest)) = block(result.rest) {
        if head(next.split('\n').next()?).is_none() {
            break;
        }
        if let Some(comment) = parse(&next) {
            result.comments.push(comment);
        }
        result.rest = rest;
    }
    Some(result)
}

fn selected(mut lines: &[&str]) -> Comment {
    if lines.first().is_some_and(|s| trim(s) == "Selected text:") {
        lines = &lines[1..];
    }
    let words: Vec<_> = lines.iter().map_while(|line| unquote(line)).collect();
    // Once an unquoted blank separates the note, a leading '>' belongs to the note.
    let note = trim(&lines[words.len()..].join("\n")).into();
    Comment {
        quoted: trim(&words.join("\n")).into(),
        note,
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

fn parse(block: &str) -> Option<Comment> {
    let mut lines = block.split('\n');
    let kind = head(lines.next()?)?;
    let lines: Vec<_> = lines.collect();
    if matches!(kind, Head::Selected) {
        return Some(selected(&lines));
    }
    let fence = lines
        .iter()
        .position(|line| line.starts_with("```"))
        .unwrap_or(lines.len());
    let mut file = None;
    let mut old = false;
    let mut diff = None;
    let (mut url, mut selector, mut component, mut source, mut text) = (None, None, None, None, None);
    let mut skipped = 0;
    for line in &lines[..fence] {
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
    let mut quoted = String::new();
    let mut note = String::new();
    let mut lang = None;
    if let Some(open) = lines.get(fence).filter(|line| single_line(line)) {
        let suffix = open.trim_start_matches('`');
        let close = &open[..open.len() - suffix.len()];
        lang = (!suffix.is_empty()).then(|| suffix.to_owned());
        let body = &lines[fence + 1..];
        let end = body.iter().position(|line| *line == close).unwrap_or(body.len());
        quoted = body[..end].join("\n");
        if end < body.len() {
            note = trim(&body[end + 1..].join("\n")).into();
        }
    } else if fence < lines.len() {
        note = trim(&lines[fence..].join("\n")).into();
    }
    let mut comment = Comment {
        quoted,
        note,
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
