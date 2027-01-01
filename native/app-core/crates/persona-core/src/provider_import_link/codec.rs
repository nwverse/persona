//! Only the app path/query or the web fragment carries data. Never interpret the
//! address before a web fragment as a provider address or a credential source.

use core::net::{Ipv4Addr, Ipv6Addr};
use std::borrow::Cow;

use serde_json::Value;

use super::{MAX_JSON, MAX_LINK, Note, NoteCode};
use crate::deep_links::codec::unescape;

const ALPHABET: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

pub(super) fn fragment(bytes: &[u8]) -> Option<String> {
    let size = 7 + (bytes.len() * 4).div_ceil(3);
    if size > MAX_LINK {
        return None;
    }
    let mut out = String::with_capacity(size);
    out.push_str("import=");
    for chunk in bytes.chunks(3) {
        let mut word = 0u32;
        for (i, &byte) in chunk.iter().enumerate() {
            word |= u32::from(byte) << (16 - i * 8);
        }
        for shift in [18, 12, 6, 0].into_iter().take(chunk.len() + 1) {
            out.push(ALPHABET[((word >> shift) & 63) as usize] as char);
        }
    }
    Some(out)
}

fn decode(data: &str) -> Option<Vec<u8>> {
    if data.is_empty() || data.len() % 4 == 1 {
        return None;
    }
    let mut out = Vec::with_capacity(data.len() * 3 / 4);
    let (mut acc, mut bits) = (0u16, 0);
    for byte in data.bytes() {
        let digit = match byte {
            b'A'..=b'Z' => byte - b'A',
            b'a'..=b'z' => byte - b'a' + 26,
            b'0'..=b'9' => byte - b'0' + 52,
            b'-' => 62,
            b'_' => 63,
            _ => return None,
        };
        acc = (acc << 6) | u16::from(digit);
        bits += 6;
        if bits >= 8 {
            bits -= 8;
            out.push((acc >> bits) as u8);
        }
    }
    // The unused bits in the last digit must be zero (strict unpadded base64url).
    (acc & ((1 << bits) - 1) == 0).then_some(out)
}

fn pairs(query: &str) -> impl Iterator<Item = (&str, &str)> {
    query
        .split('&')
        .filter(|s| !s.is_empty())
        .map(|s| s.split_once('=').unwrap_or((s, "")))
}

fn params<'a>(query: &'a str, field: &str, require_version: bool) -> Result<Cow<'a, str>, Note> {
    let invalid = || Note::invalid("");
    let (mut version, mut data) = (None, None);
    for (key, raw) in pairs(query) {
        let key = unescape(key, true, true).ok_or_else(invalid)?;
        let value = unescape(raw, true, true).ok_or_else(invalid)?;
        match key.as_ref() {
            "v" if version.is_none() => version = Some(value),
            k if k == field && data.is_none() => data = Some(value),
            _ => return Err(invalid()),
        }
    }
    let data = data.ok_or_else(invalid)?;
    match version.as_deref() {
        None if require_version => Err(invalid()),
        None | Some("1") => Ok(data),
        Some(v) if (1..=4).contains(&v.len()) && v.bytes().all(|b| b.is_ascii_digit()) => {
            Err(Note::named(NoteCode::LinkVersion, v))
        }
        _ => Err(Note::new(NoteCode::LinkVersion)),
    }
}

pub(super) fn payload(text: &str) -> Result<Value, Note> {
    let unrecognized = || Note::new(NoteCode::Unrecognized);
    let invalid = || Note::invalid("");
    let word = text.split_whitespace().next().ok_or_else(unrecognized)?;
    let (scheme, rest) = word.split_once("://").ok_or_else(unrecognized)?;
    let app = scheme.eq_ignore_ascii_case("cindy") || scheme.eq_ignore_ascii_case("persona");
    let carrier = if app {
        rest
    } else {
        if !scheme.eq_ignore_ascii_case("http") && !scheme.eq_ignore_ascii_case("https") {
            return Err(unrecognized());
        }
        let (_, fragment) = rest.split_once('#').ok_or_else(unrecognized)?;
        // Recognize the field even when its value has a broken escape. A query
        // before '#' or a value containing the word 'import' is not an import.
        if !pairs(fragment).any(|(key, _)| unescape(key, true, true).as_deref() == Some("import")) {
            return Err(unrecognized());
        }
        fragment
    };
    if text != word {
        return Err(invalid());
    }
    if carrier.len() > MAX_LINK {
        return Err(Note::new(NoteCode::LinkTooLong));
    }
    let data = if app {
        let query = carrier
            .strip_prefix("provider/import?")
            .filter(|s| !s.contains('#'))
            .ok_or_else(invalid)?;
        params(query, "data", true)?
    } else {
        params(carrier, "import", false)?
    };
    let bytes = decode(&data).ok_or_else(invalid)?;
    if bytes.len() > MAX_JSON {
        return Err(Note::new(NoteCode::LinkTooLong));
    }
    let value: Value = serde_json::from_slice(&bytes).map_err(|_| invalid())?;
    value.is_object().then_some(value).ok_or_else(invalid)
}

#[derive(PartialEq)]
pub(super) struct Origin<'a> {
    https: bool,
    host: String,
    port: &'a str,
}

impl<'a> Origin<'a> {
    /// A literal base URL, never a browser-relative or shell-expanded address.
    /// Keep the original spelling in drafts, normalizing only for origin comparison.
    pub(super) fn parse(url: &'a str) -> Option<Self> {
        if url.contains(['?', '#']) || url.bytes().any(|b| b.is_ascii_control()) {
            return None;
        }
        let (scheme, rest) = url.split_once("://")?;
        let https = scheme.eq_ignore_ascii_case("https");
        if !https && !scheme.eq_ignore_ascii_case("http") {
            return None;
        }
        let (authority, path) = rest.split_once('/').unwrap_or((rest, ""));
        if authority.contains(['@', '\\', ' ', '"', '<', '>', '^', '`', '{', '}', '|', '%'])
            || path.split('%').skip(1).any(|p| {
                !p.as_bytes()
                    .get(..2)
                    .is_some_and(|b| b.iter().all(u8::is_ascii_hexdigit))
            })
        {
            return None;
        }
        let (host, port) = if let Some(bracket) = authority.strip_prefix('[') {
            let (host, suffix) = bracket.split_once(']')?;
            host.parse::<Ipv6Addr>().ok()?;
            (
                host,
                if suffix.is_empty() {
                    ""
                } else {
                    suffix.strip_prefix(':')?
                },
            )
        } else {
            if authority.contains(['[', ']']) {
                return None;
            }
            authority.split_once(':').unwrap_or((authority, ""))
        };
        if host.is_empty()
            || !port.is_empty() && (!port.bytes().all(|b| b.is_ascii_digit()) || port.parse::<u16>().is_err())
        {
            return None;
        }
        let default_port = if https { "443" } else { "80" };
        let port = if port == default_port { "" } else { port };
        Some(Self {
            https,
            host: host.to_lowercase(),
            port,
        })
    }

    pub(super) fn loopback(&self) -> bool {
        self.host == "localhost"
            || self.host.parse::<Ipv4Addr>().is_ok_and(|ip| ip.is_loopback())
            || self.host.parse::<Ipv6Addr>().is_ok_and(|ip| ip.is_loopback())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn all_byte_values_and_canonical_tails() {
        let mut bytes = Vec::new();
        for i in 0..=255 {
            bytes.push(i);
            let encoded = fragment(&bytes).unwrap();
            assert_eq!(decode(&encoded[7..]).as_ref(), Some(&bytes));
        }
        for s in ["", "A", "Zg=", "Zg==", "Zh", "Zm9", "a+", "a/", "Zg\n"] {
            assert_eq!(decode(s), None);
        }
    }
}
