use super::{Comment, Diff, Draft, INVALID, Message, trim, web_whitespace};
use std::fmt::Write;

// Clamp before trimming, counting UTF-16 units without splitting a surrogate pair.
fn note(text: &str) -> &str {
    if text.len() <= 4000 {
        return trim(text);
    }
    let mut units = 0;
    for (offset, ch) in text.char_indices() {
        units += ch.len_utf16();
        if units > 4000 {
            return trim(&text[..offset]);
        }
    }
    trim(text)
}

fn collapse(out: &mut String, text: &str) {
    let mut space = false;
    for c in text.chars() {
        let next = web_whitespace(c);
        if !next || !space {
            out.push(if next { ' ' } else { c });
        }
        space = next;
    }
}

fn nonempty(s: &Option<String>) -> Option<&str> {
    s.as_deref().filter(|s| !s.is_empty())
}

fn fenced(out: &mut String, text: &str, omitted: i64, lang: &str) -> Result<(), &'static str> {
    let (mut shown, mut run, mut longest) = (1i64, 0, 0);
    for b in text.bytes() {
        shown += i64::from(b == b'\n');
        run = if b == b'`' { run + 1 } else { 0 };
        longest = longest.max(run);
    }
    if omitted > 0 {
        let total = shown.checked_add(omitted).ok_or(INVALID)?;
        write!(out, "\nTruncated: the first {shown} of {total} lines").unwrap();
    }
    let ticks = (longest + 1).max(3);
    out.push('\n');
    let start = out.len();
    out.extend(std::iter::repeat_n('`', ticks));
    out.push_str(lang);
    out.push('\n');
    out.push_str(text);
    out.push('\n');
    out.extend_from_within(start..start + ticks);
    Ok(())
}

fn block(out: &mut String, comment: &Comment<'_>, n: usize) -> Result<(), &'static str> {
    match (&comment.code, &comment.element) {
        (Some(_), Some(_)) => return Err(INVALID),
        (Some(code), None) => {
            write!(out, "Code comment {n}\nFile: {}:{}", code.file, code.from).unwrap();
            if code.from != code.to {
                write!(out, "-{}", code.to).unwrap();
            }
            if code.old {
                out.push_str("\nSide: old");
            }
            if let Some(diff) = code.diff.as_ref().and_then(Diff::label) {
                out.push_str("\nDiff: ");
                out.push_str(&diff);
            }
            fenced(
                out,
                &comment.quoted,
                code.omitted,
                code.lang.as_deref().unwrap_or_default(),
            )?;
        }
        (None, Some(el)) => {
            write!(out, "Element comment {n}\nPage: {}\nElement: {}", el.url, el.selector).unwrap();
            match (nonempty(&el.component), nonempty(&el.source)) {
                (Some(component), Some(source)) => write!(out, "\nComponent: {component} ({source})").unwrap(),
                (Some(component), None) => write!(out, "\nComponent: {component}").unwrap(),
                (None, Some(source)) => write!(out, "\nSource: {source}").unwrap(),
                (None, None) => {}
            }
            if let Some(text) = nonempty(&el.text) {
                out.push_str("\nText: ");
                collapse(out, text);
            }
            fenced(out, &comment.quoted, el.omitted, "html")?;
        }
        (None, None) => {
            write!(out, "Comment {n}\nSelected text:").unwrap();
            for line in comment.quoted.split('\n') {
                out.push_str("\n> ");
                out.push_str(line);
            }
        }
    }
    let note = note(&comment.note);
    if !note.is_empty() {
        out.push_str("\n\n");
        out.push_str(note);
    }
    Ok(())
}

pub(super) fn message(draft: Draft<'_>) -> Result<Message<'_>, &'static str> {
    if draft.comments.is_empty() {
        return Ok(Message { message: draft.text });
    }
    let mut body = String::new();
    let mut message = String::with_capacity(draft.comments.len() * 96);
    for (i, comment) in draft.comments.iter().enumerate() {
        body.clear();
        block(&mut body, comment, i + 1)?;
        if i != 0 {
            message.push_str("\n\n");
        }
        // Prefix every line after trimming the complete block, including blank lines and
        // newlines embedded in metadata. Only the separator between blocks is bare.
        for line in body.trim_end_matches(web_whitespace).split_inclusive('\n') {
            message.push_str("> ");
            message.push_str(line);
        }
    }
    if !trim(&draft.text).is_empty() {
        message.push_str("\n\n");
        message.push_str(&draft.text);
    }
    Ok(Message {
        message: message.into(),
    })
}
