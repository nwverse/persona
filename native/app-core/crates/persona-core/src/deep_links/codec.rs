//! Go writes decoded page values. Desktop instead keeps the original escaped path and
//! serializes the filtered query with URLSearchParams. The two encoders differ even on `~`.

use std::borrow::Cow;

#[derive(Clone, Copy)]
pub(crate) enum Encoding {
    Segment,
    Query,
    ForwardSegment,
    ForwardItem,
    DesktopPath,
    Component,
    Form,
}

pub(crate) fn escape(out: &mut String, value: &str, mode: Encoding) {
    const HEX: &[u8; 16] = b"0123456789ABCDEF";
    for byte in value.bytes() {
        let keep = byte.is_ascii_alphanumeric()
            || b"-_.".contains(&byte)
            || match mode {
                Encoding::Segment => b"~$&+:=@".contains(&byte),
                Encoding::Query => byte == b'~',
                Encoding::ForwardSegment => b"~!$&'()*+,;=:@".contains(&byte),
                // Keep an item in a single query value even for readers using form decoding.
                Encoding::ForwardItem => b"~!$'()*,;=:@/?".contains(&byte),
                Encoding::DesktopPath => byte.is_ascii_graphic() && !b"\"<>`{}".contains(&byte),
                Encoding::Component => b"~!*'()".contains(&byte),
                Encoding::Form => byte == b'*',
            };
        if keep {
            out.push(byte as char);
        } else if byte == b' ' && matches!(mode, Encoding::Query | Encoding::Form) {
            out.push('+');
        } else {
            out.push('%');
            out.push(HEX[(byte >> 4) as usize] as char);
            out.push(HEX[(byte & 15) as usize] as char);
        }
    }
}

pub(crate) fn unescape(value: &str, form: bool, strict: bool) -> Option<Cow<'_, str>> {
    if !value.contains('%') && !(form && value.contains('+')) {
        return Some(Cow::Borrowed(value));
    }
    let mut bytes = value.bytes();
    let mut out = Vec::with_capacity(value.len());
    while let Some(b) = bytes.next() {
        match b {
            b'%' => {
                let mut pair = bytes.clone();
                let mut digit = || (pair.next()? as char).to_digit(16);
                if let (Some(high), Some(low)) = (digit(), digit()) {
                    out.push((high * 16 + low) as u8);
                    bytes = pair;
                } else if strict {
                    return None;
                } else {
                    // A literal percent produced by %25 is ordinary data on subsequent safety passes.
                    out.push(b'%');
                }
            }
            b'+' if form => out.push(b' '),
            _ => out.push(b),
        }
    }
    String::from_utf8(out).ok().map(Cow::Owned)
}

/// Keep duplicates in wire order for Desktop. Page fields read the first value, even
/// if it is empty. Only form fields turn `+` into a space.
pub(super) struct Query<'a>(pub Vec<(Cow<'a, str>, Cow<'a, str>)>);

impl<'a> Query<'a> {
    pub fn parse(raw: &'a str) -> Option<Self> {
        let mut pairs = Vec::new();
        for pair in raw.split('&').filter(|p| !p.is_empty()) {
            let (key, value) = pair.split_once('=').unwrap_or((pair, ""));
            let key = unescape(key, true, true)?;
            let value = unescape(value, true, true)?;
            if key.chars().any(char::is_control)
                || value
                    .chars()
                    .any(|c| c.is_control() && !(key == "text" && matches!(c, '\n' | '\r' | '\t')))
            {
                return None;
            }
            pairs.push((key, value));
        }
        Some(Self(pairs))
    }

    pub fn get(&self, key: &str) -> &str {
        self.0.iter().find(|(k, _)| k == key).map_or("", |(_, v)| v)
    }
}

pub(super) struct Path<'a> {
    pub raw: &'a str,
    pub parts: Vec<Cow<'a, str>>,
    pub allows_text: bool,
}

impl<'a> Path<'a> {
    /// A Settings subroute can contain empty components. Its inner source codec also
    /// needs the original escapes. Only use this on slices of the already checked path.
    pub(super) fn component(raw: &str) -> Option<String> {
        unescape(raw, false, true).map(Cow::into_owned)
    }

    /// Inspect the raw path **before** any URL normalization can erase dot segments.
    /// Decode once for identity. Additional bounded passes only reject dangerous paths or
    /// withhold text; they must never split an escaped slash into a new route segment.
    pub fn parse(raw: &'a str) -> Option<Self> {
        if !raw.is_empty() && !raw.starts_with('/') || raw.starts_with("//") {
            return None;
        }
        let mut parts = Vec::new();
        let mut allows_text = raw == "/persona"
            || raw
                .strip_prefix("/persona/")
                .is_some_and(|s| !s.is_empty() && !s.contains('/'));
        for (index, raw_part) in raw.split('/').skip(1).enumerate() {
            if raw_part.is_empty() {
                continue;
            }
            let decoded = unescape(raw_part, false, true)?;
            // Keep the once-decoded identity, even when a later safety pass decodes again.
            let mut check = Cow::Borrowed(decoded.as_ref());
            for depth in 1..=8 {
                if (index == 0 && check.starts_with('/'))
                    || check.contains('\\')
                    || check.chars().any(char::is_control)
                    || check.split('/').any(|s| matches!(s, "." | ".."))
                {
                    return None;
                }
                if check.trim().is_empty() || check.contains('/') {
                    allows_text = false;
                }
                if !check.contains('%') {
                    break;
                }
                let next = unescape(&check, false, false)?;
                if next == check {
                    break;
                }
                if depth == 8 {
                    return None;
                }
                check = Cow::Owned(next.into_owned());
            }
            parts.push(decoded);
        }
        Some(Self {
            raw,
            parts,
            allows_text,
        })
    }
}
