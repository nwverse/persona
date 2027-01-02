//! Literal-host classification only. A public name still needs the hub and node's
//! resolution, consent and pre-launch checks. Never open a link on this result alone.

#![forbid(unsafe_code)]

use core::net::{Ipv4Addr, Ipv6Addr};

use serde::{Deserialize, Serialize};

use crate::projection_input::{Record, web_whitespace};

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum LinkUrlClass {
    Public,
    Private,
    Metadata,
    Invalid,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input {
    url: String,
}

/// Keep a malformed request distinct from a well-formed request for an invalid URL.
/// Neither the output nor errors include any part of the URL.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| "link_routing: invalid input")?;
    serde_json::to_string(&classify_url(&input.url)).map_err(|_| "link_routing: invalid result")
}

pub fn classify_url(raw: &str) -> LinkUrlClass {
    if raw.len() > 8192 || raw.chars().any(|c| c.is_control() || web_whitespace(c) || c == '\\') {
        return LinkUrlClass::Invalid;
    }
    let Some((scheme, rest)) = raw.split_once("://") else {
        return LinkUrlClass::Invalid;
    };
    if !scheme.eq_ignore_ascii_case("http") && !scheme.eq_ignore_ascii_case("https") {
        return LinkUrlClass::Invalid;
    }

    // Inspect the original authority before a browser can canonicalize a short,
    // octal or integer IPv4 address, drop empty userinfo or decode an escaped host.
    let (authority, tail) = rest.split_at(rest.find(['/', '?', '#']).unwrap_or(rest.len()));
    if authority.is_empty() || authority.contains(['@', '%']) || !valid_escapes(tail) {
        return LinkUrlClass::Invalid;
    }
    if let Some(bracketed) = authority.strip_prefix('[') {
        let Some((host, suffix)) = bracketed.split_once(']') else {
            return LinkUrlClass::Invalid;
        };
        if !suffix.is_empty() && !suffix.strip_prefix(':').is_some_and(valid_port) {
            return LinkUrlClass::Invalid;
        }
        return host.parse().map_or(LinkUrlClass::Invalid, ipv6);
    }
    let host = match authority.split_once(':') {
        Some((host, port)) if valid_port(port) => host,
        Some(_) => return LinkUrlClass::Invalid,
        None => authority,
    };
    classify_host(host)
}

fn valid_port(port: &str) -> bool {
    port.bytes().all(|b| b.is_ascii_digit()) && port.parse::<u16>().is_ok_and(|n| n != 0)
}

// Like net/url, validate escapes in the path and fragment but leave the raw query opaque.
fn valid_escapes(tail: &str) -> bool {
    let (before, fragment) = tail.split_once('#').unwrap_or((tail, ""));
    let path = before.split_once('?').map_or(before, |(path, _)| path);
    [path, fragment].iter().all(|s| {
        s.split('%').skip(1).all(|escaped| {
            escaped
                .as_bytes()
                .get(..2)
                .is_some_and(|pair| pair.iter().all(u8::is_ascii_hexdigit))
        })
    })
}

fn classify_host(raw: &str) -> LinkUrlClass {
    // netaddr lowercases each rune before IDNA. In particular, a dotted capital I
    // becomes a single i, whereas full lowercasing adds a combining dot. Leaving
    // that dot in a metadata label would turn a hard block into an ordinary name.
    let lower: String;
    let host = if raw.is_ascii() {
        raw
    } else {
        lower = raw.chars().map(|c| c.to_lowercase().next().unwrap_or(c)).collect();
        &lower
    };
    // Apply browser width and dot mapping before inspecting the literal. Never
    // fall back to public DNS on an IDNA error.
    let Ok(ascii) = idna::domain_to_ascii_cow(host.as_bytes(), idna::AsciiDenyList::URL) else {
        return LinkUrlClass::Invalid;
    };
    if let Ok(addr) = ascii.parse::<Ipv4Addr>() {
        return ipv4(addr);
    }
    let host = ascii.strip_suffix('.').unwrap_or(&ascii);
    if host.split('.').any(str::is_empty) || !host.bytes().all(|b| b.is_ascii_alphanumeric() || b".-_".contains(&b)) {
        return LinkUrlClass::Invalid;
    }
    // A numeric last label makes a browser try IPv4. Only the strict four-octet
    // parse above may succeed, never an IP with a trailing dot or a mixed radix.
    let last = host.rsplit('.').next().unwrap_or_default();
    if last.bytes().all(|b| b.is_ascii_digit())
        || last
            .strip_prefix("0x")
            .is_some_and(|hex| last == host || hex.bytes().all(|b| b.is_ascii_hexdigit()))
    {
        return LinkUrlClass::Invalid;
    }
    match host {
        "metadata.google.internal"
        | "metadata.azure.com"
        | "instance-data"
        | "metadata"
        | "metadata.tencentyun.com" => LinkUrlClass::Metadata,
        _ if host.ends_with(".metadata.google.internal") => LinkUrlClass::Metadata,
        "localhost" => LinkUrlClass::Private,
        _ if host.ends_with(".localhost") => LinkUrlClass::Private,
        _ => LinkUrlClass::Public,
    }
}

// The complete netaddr hard block list takes precedence over local-network consent.
fn ipv4(addr: Ipv4Addr) -> LinkUrlClass {
    match addr.octets() {
        [169, 254, 169, 254]
        | [169, 254, 0, 23]
        | [169, 254, 42, 42]
        | [169, 254, 170, 2 | 23]
        | [100, 100, 100, 200]
        | [168, 63, 129, 16]
        | [192, 0, 0, 192] => LinkUrlClass::Metadata,
        [0, ..] | [100, 64..=127, ..] => LinkUrlClass::Private,
        _ if addr.is_private() || addr.is_loopback() || addr.is_link_local() || addr.is_multicast() => {
            LinkUrlClass::Private
        }
        _ => LinkUrlClass::Public,
    }
}

fn ipv6(addr: Ipv6Addr) -> LinkUrlClass {
    // Mapped and compatible addresses (including :: and ::1) carry IPv4 in the low 32 bits.
    if let Some(v4) = addr.to_ipv4() {
        return ipv4(v4);
    }
    let (hi, lo) = match addr.segments() {
        [0xfd00, 0xec2, 0, 0, 0, 0, 0, 0x254 | 0x23]
        | [0xfd20, 0xce, 0, 0, 0, 0, 0, 0x254]
        | [0xfd00, 0xc1, 0, 0, 0, 0, 0xa9fe, 0xa9fe]
        | [0xfd00, 0x42, 0, 0, 0, 0, 0, 0x42]
        | [0xfd00, 0xa9fe, 0xa9fe, 0, 0, 0, 0, 1]
        | [0xfd00, 0x100, 0, 0, 0, 0, 0x100, 0x200] => return LinkUrlClass::Metadata,
        [0x64, 0xff9b, 0, 0, 0, 0, hi, lo] => (hi, lo), // NAT64 well-known prefix only
        [0, 0, 0, 0, 0xffff, 0, hi, lo] => (hi, lo),    // IPv4-translated
        [0x2002, hi, lo, ..] => (hi, lo),               // 6to4
        [0x2001, 0, .., hi, lo] => (!hi, !lo),          // Teredo client address
        _ if addr.is_unique_local() || addr.is_unicast_link_local() || addr.is_multicast() => {
            return LinkUrlClass::Private;
        }
        _ => return LinkUrlClass::Public,
    };
    ipv4(Ipv4Addr::from(u32::from(hi) << 16 | u32::from(lo)))
}
