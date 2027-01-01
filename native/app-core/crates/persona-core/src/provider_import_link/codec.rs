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
        // QueryUnescape accepts any escaped octet. An invalid UTF-8 sequence
        // cannot be an ASCII version or base64url data: classify it exactly like
        // an empty value, *after* checking for duplicates and malformed escapes.
        let value = unescape(raw, true, true)
            .or_else(|| valid_escapes(raw).then_some(Cow::Borrowed("")))
            .ok_or_else(invalid)?;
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

fn valid_escapes(raw: &str) -> bool {
    raw.split('%').skip(1).all(|p| {
        p.as_bytes()
            .get(..2)
            .is_some_and(|pair| pair.iter().all(u8::is_ascii_hexdigit))
    })
}

fn host_port(authority: &str) -> Option<(&str, &str)> {
    let (host, port) = if let Some(bracket) = authority.strip_prefix('[') {
        let (host, suffix) = bracket.rsplit_once(']')?;
        (
            host,
            if suffix.is_empty() {
                ""
            } else {
                suffix.strip_prefix(':')?
            },
        )
    } else {
        authority.split_once(':').unwrap_or((authority, ""))
    };
    if host.is_empty()
        || !port.is_empty() && (!port.bytes().all(|b| b.is_ascii_digit()) || port.parse::<u16>().is_err())
    {
        return None;
    }
    Some((host, port))
}

// For a browser special URL an all-numeric last label triggers an IPv4 parse.
// Short, octal and hexadecimal forms are valid here, not for keyless loopback.
fn browser_host(host: &str) -> bool {
    let host = host.strip_suffix('.').unwrap_or(host);
    let last = host.rsplit('.').next().unwrap_or_default();
    if last.is_empty()
        || !last.bytes().all(|b| b.is_ascii_digit())
            && !last
                .strip_prefix("0x")
                .is_some_and(|h| h.bytes().all(|b| b.is_ascii_hexdigit()))
    {
        return true;
    }
    let mut parts = host.split('.').peekable();
    for index in 0..4 {
        let Some(part) = parts.next().filter(|s| !s.is_empty()) else {
            return false;
        };
        let (digits, radix) = if let Some(hex) = part.strip_prefix("0x") {
            (hex, 16)
        } else if part.starts_with('0') && part.len() > 1 {
            (&part[1..], 8)
        } else {
            (part, 10)
        };
        if digits.starts_with('+') {
            return false;
        }
        let Ok(n) = u64::from_str_radix(if digits.is_empty() { "0" } else { digits }, radix) else {
            return false;
        };
        if parts.peek().is_none() {
            return n < (1u64 << (32 - index * 8));
        }
        if n > 255 {
            return false;
        }
    }
    false
}

/// The copy dialog checks the browser's URL, but writes the original text. In
/// particular a literal percent in the *path* doesn't invalidate an export.
pub(super) fn plain_url(url: &str) -> bool {
    if url.contains(['?', '#']) {
        return false;
    }
    let Some((scheme, rest)) = url.trim_matches(|c| c <= ' ').split_once(':') else {
        return false;
    };
    if !scheme.eq_ignore_ascii_case("https") && !scheme.eq_ignore_ascii_case("http") {
        return false;
    }
    let authority = rest
        .trim_start_matches(['/', '\\'])
        .split(['/', '\\'])
        .next()
        .unwrap_or_default();
    // The URL API treats empty userinfo as no username or password.
    let authority = authority
        .strip_prefix('@')
        .or_else(|| authority.strip_prefix(":@"))
        .unwrap_or(authority);
    let Some((host, _)) = host_port(authority) else {
        return false;
    };
    if authority.starts_with('[') {
        return host.parse::<Ipv6Addr>().is_ok();
    }
    let Some(decoded) = unescape(host, false, true) else {
        return false;
    };
    if decoded
        .bytes()
        .any(|b| b <= b' ' || b == 127 || b"#%/:<>?@[\\]^|".contains(&b))
    {
        return false;
    }
    browser_host(&decoded.to_lowercase())
}

fn host_byte(b: u8) -> bool {
    !b.is_ascii() || b.is_ascii_alphanumeric() || b"!\"$&'()*+,-.;<=>[]_~:".contains(&b)
}

#[derive(Clone, Copy)]
enum HostPart {
    Name,
    Zone,
}

// Match net/url's distinct escape tables. A host may contain escaped non-ASCII
// octets, even when they don't form UTF-8. Escaped zone bytes must be ASCII.
fn hub_component(raw: &str, part: HostPart) -> Option<String> {
    let mut decoded = Vec::with_capacity(raw.len());
    let mut bytes = raw.bytes();
    while let Some(b) = bytes.next() {
        let byte = if b == b'%' {
            let mut digit = || (bytes.next()? as char).to_digit(16).map(|n| n as u8);
            let value = (digit()? << 4) | digit()?;
            let allowed = match part {
                HostPart::Name => !value.is_ascii() || value == b'%',
                HostPart::Zone => value.is_ascii() && (host_byte(value) || matches!(value, b'%' | b' ')),
            };
            if !allowed {
                return None;
            }
            value
        } else if b != b'[' && host_byte(b) {
            b
        } else {
            return None;
        };
        decoded.push(byte);
    }
    // strings.ToLower uses Unicode simple case mapping and substitutes one
    // replacement character per invalid byte. Never rewrite the draft URL.
    let mut result = String::with_capacity(decoded.len());
    for chunk in decoded.utf8_chunks() {
        result.extend(chunk.valid().chars().map(|c| c.to_lowercase().next().unwrap_or(c)));
        result.extend(std::iter::repeat_n(char::REPLACEMENT_CHARACTER, chunk.invalid().len()));
    }
    Some(result)
}

fn hub_host(host: &str, bracketed: bool) -> Option<String> {
    if !bracketed {
        return hub_component(host, HostPart::Name);
    }
    let (name, zone) = host
        .split_once("%25")
        .map_or((host, None), |(ip, zone)| (ip, Some(zone)));
    let mut result = hub_component(name, HostPart::Name)?;
    result.parse::<Ipv6Addr>().ok()?;
    if let Some(zone) = zone {
        if zone.is_empty() {
            return None;
        }
        result.push('%');
        result.push_str(&hub_component(zone, HostPart::Zone)?);
    }
    Some(result)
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
        if !valid_escapes(path) || authority.contains('@') {
            return None;
        }
        let (host, port) = host_port(authority)?;
        let host = hub_host(host, authority.starts_with('['))?;
        let default_port = if https { "443" } else { "80" };
        let port = if port == default_port { "" } else { port };
        Some(Self { https, host, port })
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
    fn browser_and_hub_validate_different_url_components() {
        for (url, browser, hub) in [
            ("https://example.invalid/v1/%zz", true, false),
            ("https://exa%6dple.invalid/v1", true, false),
            ("https://%C3%BC.example.invalid/v1", true, true),
            ("https://%25.example.invalid/v1", false, true),
            ("https://[fe80::1%25en0]/v1", false, true),
            ("https://[::1]/v1", true, true),
            ("https://example.invalid:65536/v1", false, false),
            ("https://user@example.invalid/v1", false, false),
            ("https://127.1/v1", true, true),
            ("https://256.1.1.1/v1", false, true),
        ] {
            assert_eq!(plain_url(url), browser, "{url}");
            assert_eq!(Origin::parse(url).is_some(), hub, "{url}");
        }
        assert!(!Origin::parse("http://127.1").unwrap().loopback());
    }

    #[test]
    fn host_escapes_follow_the_hub_byte_table_not_the_browser_utf8_decoder() {
        for byte in 0..=255u8 {
            let escaped = format!("%{byte:02X}");
            let host = format!("https://{escaped}.example.invalid/v1");
            assert_eq!(Origin::parse(&host).is_some(), byte == b'%' || byte >= 128, "{host}");
        }
        for name in ["foo]bar", "a\"b", "a<b", "a>b"] {
            assert!(Origin::parse(&format!("https://{name}/v1")).is_some());
        }
        assert!(Origin::parse("https://%8z.example.invalid").is_none());
        assert!(Origin::parse("https://[::1%25en%C3%BC]").is_none());
        assert!(Origin::parse("https://[::1%25enü]").is_some());
        assert_eq!(hub_host("%E2%82", false).as_deref(), Some("\u{fffd}\u{fffd}"));
    }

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
