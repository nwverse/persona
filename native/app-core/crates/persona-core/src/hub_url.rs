//! Shared net/url checks for offline hub projections. Neither DNS nor a browser URL parser.

use core::net::Ipv6Addr;

pub(super) fn valid_escapes(raw: &str) -> bool {
    raw.split('%').skip(1).all(|p| {
        p.as_bytes()
            .get(..2)
            .is_some_and(|pair| pair.iter().all(u8::is_ascii_hexdigit))
    })
}

pub(super) fn split_authority(authority: &str) -> Option<(&str, &str)> {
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
    if host.is_empty() || !port.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    Some((host, port))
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
fn decode_component(raw: &str, part: HostPart, mut emit: impl FnMut(u8)) -> Option<()> {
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
        emit(byte);
    }
    Some(())
}

// Validate every host byte even when the caller can reuse the original name.
#[cfg(any(feature = "snapshot-replay", feature = "handoff-replay"))]
pub(super) fn check_host_name(raw: &str) -> Option<()> {
    decode_component(raw, HostPart::Name, |_| {})
}

fn hub_component(raw: &str, part: HostPart) -> Option<String> {
    let mut decoded = Vec::with_capacity(raw.len());
    decode_component(raw, part, |b| decoded.push(b))?;
    // strings.ToLower uses Unicode simple case mapping and substitutes one
    // replacement character per invalid byte. Never rewrite the draft URL.
    let mut result = String::with_capacity(decoded.len());
    for chunk in decoded.utf8_chunks() {
        result.extend(chunk.valid().chars().map(|c| c.to_lowercase().next().unwrap_or(c)));
        result.extend(std::iter::repeat_n(char::REPLACEMENT_CHARACTER, chunk.invalid().len()));
    }
    Some(result)
}

pub(super) fn hub_host(host: &str, bracketed: bool) -> Option<String> {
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
