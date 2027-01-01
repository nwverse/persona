//! Block HTML is one opaque Markdown node. Do not let Markdown delimiters inside a script, style,
//! comment or attribute determine where its visible text resumes.

use comrak::{Arena, Options, parse_document};

use super::Visible;

impl Visible {
    pub(super) fn html(&mut self, mut raw: &str, block: bool) {
        let mut visible = String::new();
        while !raw.is_empty() {
            if let Some(hidden) = self.hidden {
                // Even <script/> starts a raw-text element. Only a matching close ends it.
                let Some(end) = raw_end(raw, hidden) else { break };
                self.hidden = None;
                raw = &raw[end..];
                continue;
            }
            let (words, after) = raw.split_once('<').unwrap_or((raw, ""));
            visible.push_str(words);
            if after.is_empty() {
                break;
            }
            if let Some(comment) = after.strip_prefix("!--") {
                let Some((_, tail)) = comment.split_once("-->") else {
                    break;
                };
                raw = tail;
            } else if after.starts_with(['!', '?', '/']) || after.as_bytes()[0].is_ascii_alphabetic() {
                let Some(end) = tag_end(after) else { break };
                let name = after[..end].split(delimiter).next().unwrap_or("");
                self.hidden = ["script", "style"]
                    .into_iter()
                    .find(|tag| name.eq_ignore_ascii_case(tag));
                raw = &after[end..];
            } else {
                visible.push('<');
                raw = after;
                continue;
            }
            // SearchMarkdown separates adjacent block text tokens but elides inline formatting tags.
            if block {
                visible.push(' ');
            }
        }
        if visible.contains('&') {
            // The parser already knows all named and numeric character references. Only pass text,
            // never the raw tags or their attributes. A space keeps the text in paragraph context.
            let arena = Arena::new();
            let text = format!("\u{a0}{}", visible.replace(['\r', '\n'], " "));
            self.prose(&parse_document(&arena, &text, &Options::default()).collect_text());
        } else {
            self.prose(&visible);
        }
    }
}

fn delimiter(c: char) -> bool {
    c.is_ascii_whitespace() || matches!(c, '/' | '>')
}

// Return the byte after the closing '>', not one inside a quoted attribute.
fn tag_end(raw: &str) -> Option<usize> {
    let mut quote = None;
    for (i, byte) in raw.bytes().enumerate() {
        match quote {
            None if byte == b'>' => return Some(i + 1),
            None if matches!(byte, b'\'' | b'"') => quote = Some(byte),
            Some(q) if q == byte => quote = None,
            _ => (),
        }
    }
    None
}

fn raw_end(raw: &str, name: &str) -> Option<usize> {
    for (at, _) in raw.match_indices("</") {
        let tail = &raw[at + 2..];
        if let Some((tag, rest)) = tail.split_at_checked(name.len())
            && name.eq_ignore_ascii_case(tag)
            && rest.starts_with(delimiter)
        {
            return tag_end(tail).map(|end| at + 2 + end);
        }
    }
    None
}
