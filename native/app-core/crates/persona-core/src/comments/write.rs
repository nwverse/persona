use super::{Comment, Diff, Draft, INVALID, Message, trim, web_whitespace};

// Clamp before trimming, counting UTF-16 units without splitting a surrogate pair.
fn note(text: &str) -> &str {
    let mut units = 0;
    for (offset, ch) in text.char_indices() {
        units += ch.len_utf16();
        if units > 4000 {
            return trim(&text[..offset]);
        }
    }
    trim(text)
}

fn collapse(text: &str) -> String {
    let mut space = false;
    let mut out = String::new();
    for c in text.chars() {
        let next = web_whitespace(c);
        if !next || !space {
            out.push(if next { ' ' } else { c });
        }
        space = next;
    }
    out
}

fn nonempty(s: &Option<String>) -> Option<&str> {
    s.as_deref().filter(|s| !s.is_empty())
}

fn fenced(out: &mut Vec<String>, text: &str, omitted: i64, lang: &str) -> Result<(), &'static str> {
    if omitted > 0 {
        let shown = text.split('\n').count() as i64;
        let total = shown.checked_add(omitted).ok_or(INVALID)?;
        out.push(format!("Truncated: the first {shown} of {total} lines"));
    }
    let run = text.split(|c| c != '`').map(str::len).max().unwrap_or(0);
    let fence = "`".repeat((run + 1).max(3));
    out.push(format!("{fence}{lang}"));
    out.push(text.into());
    out.push(fence);
    Ok(())
}

fn block(comment: &Comment, n: usize) -> Result<String, &'static str> {
    let mut lines = Vec::new();
    match (&comment.code, &comment.element) {
        (Some(_), Some(_)) => return Err(INVALID),
        (Some(code), None) => {
            lines.push(format!("Code comment {n}"));
            let range = if code.from == code.to {
                code.from.to_string()
            } else {
                format!("{}-{}", code.from, code.to)
            };
            lines.push(format!("File: {}:{range}", code.file));
            if code.old {
                lines.push("Side: old".into());
            }
            if let Some(diff) = code.diff.as_ref().and_then(Diff::label) {
                lines.push(format!("Diff: {diff}"));
            }
            fenced(
                &mut lines,
                &comment.quoted,
                code.omitted,
                code.lang.as_deref().unwrap_or_default(),
            )?;
        }
        (None, Some(el)) => {
            lines.push(format!("Element comment {n}"));
            lines.push(format!("Page: {}", el.url));
            lines.push(format!("Element: {}", el.selector));
            match (nonempty(&el.component), nonempty(&el.source)) {
                (Some(component), Some(source)) => lines.push(format!("Component: {component} ({source})")),
                (Some(component), None) => lines.push(format!("Component: {component}")),
                (None, Some(source)) => lines.push(format!("Source: {source}")),
                (None, None) => {}
            }
            if let Some(text) = nonempty(&el.text) {
                lines.push(format!("Text: {}", collapse(text)));
            }
            fenced(&mut lines, &comment.quoted, el.omitted, "html")?;
        }
        (None, None) => {
            lines.push(format!("Comment {n}"));
            lines.push("Selected text:".into());
            lines.extend(comment.quoted.split('\n').map(|line| format!("> {line}")));
        }
    }
    let note = note(&comment.note);
    if !note.is_empty() {
        lines.push(String::new());
        lines.push(note.into());
    }
    // Prefix even a blank line inside a block. Only the separator between blocks is bare.
    let body = lines.join("\n");
    Ok(format!(
        "> {}",
        body.trim_end_matches(web_whitespace).replace('\n', "\n> ")
    ))
}

pub(super) fn message(draft: Draft) -> Result<Message, &'static str> {
    let mut blocks = draft
        .comments
        .iter()
        .enumerate()
        .map(|(i, c)| block(c, i + 1))
        .collect::<Result<Vec<_>, _>>()?;
    if blocks.is_empty() || !trim(&draft.text).is_empty() {
        blocks.push(draft.text);
    }
    Ok(Message {
        message: blocks.join("\n\n"),
    })
}
