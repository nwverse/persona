//! Replay the node's no-lookup handoff fields. An offer is neither consent nor permission to open a URL.

use core::net::IpAddr;
use std::borrow::Cow;

use serde::{Deserialize, Serialize};

use crate::hub_url::{check_host_name, hub_host, split_authority};
use crate::link_routing::{LinkUrlClass, MAX_URL_BYTES, ipv4, ipv6, metadata_host, valid_escapes, valid_port};
use crate::projection_input::{encode_sized, replay_record};

// Use the node's policy data, not a list of modules or the caller's installed apps.
const SCHEMES: &str = include_str!("../../../../../server/internal/node/preview/local/handoff_custom_schemes.txt");
const APP_LINK: &[&str] = &["applink.larkoffice.com", "applink.larksuite.com", "applink.feishu.cn"];
const SIGN_IN: &[&str] = &[
    "login.microsoftonline.com",
    "login.microsoft.com",
    "login.live.com",
    "okta.com",
    "oktapreview.com",
];

#[derive(Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case", deny_unknown_fields)]
enum Navigation<'a> {
    Blocked {
        #[serde(borrow)]
        url: Cow<'a, str>,
        #[serde(borrow)]
        origin: Cow<'a, str>,
        allow_private: bool,
    },
    Page {
        #[serde(borrow)]
        url: Cow<'a, str>,
        allow_private: bool,
    },
}

#[derive(Default, Serialize)]
#[serde(rename_all = "snake_case")]
enum Reason {
    #[default]
    #[serde(rename = "")]
    Absent,
    CustomScheme,
    AppLink,
    SsoDeviceBinding,
}

#[derive(Default, Serialize)]
struct Offer<'a> {
    #[serde(skip_serializing_if = "Option::is_none")]
    include_eligible: Option<bool>,
    handoff_eligible: bool,
    handoff_reason: Reason,
    handoff_url: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    handoff_host: Option<Cow<'a, str>>,
}

fn http(scheme: &str) -> bool {
    scheme.eq_ignore_ascii_case("http") || scheme.eq_ignore_ascii_case("https")
}

// netaddr rejects noncanonical literals, not ordinary DNS names ending in a number.
fn literal_like(host: &str) -> bool {
    let decimal = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
    if !host.contains('.') {
        return host.starts_with("0x") || decimal(host) || host.contains(':');
    }
    host.contains(':')
        || (host.split('.').count() <= 4
            && host.split('.').all(|part| {
                decimal(part)
                    || part
                        .strip_prefix("0x")
                        .is_some_and(|s| !s.is_empty() && s.bytes().all(|b| b.is_ascii_hexdigit()))
            }))
}

// Validate the IDNA-mapped name, but match page redirectors against the original
// net/url hostname. With no DNS lookup even a local *name* has no resolved address.
fn static_class(host: &str) -> LinkUrlClass {
    use idna::uts46::{DnsLength, Hyphens, Uts46};

    let dotted = if host.is_ascii() {
        Cow::Borrowed(host)
    } else {
        Cow::Owned(host.replace(['\u{3002}', '\u{ff0e}', '\u{ff61}'], "."))
    };
    // Go's Lookup checks hyphens and STD3, but not DNS lengths. On error,
    // netaddr still classifies the lowercased, dot-mapped input.
    let ascii = Uts46::new().to_ascii(
        dotted.as_bytes(),
        idna::AsciiDenyList::STD3,
        Hyphens::Check,
        DnsLength::Ignore,
    );
    let mapped = ascii.as_deref().ok().filter(|s| !s.is_empty()).unwrap_or(&dotted);
    if let Ok(ip) = mapped.parse::<IpAddr>() {
        return match ip {
            IpAddr::V4(v4) => ipv4(v4),
            IpAddr::V6(v6) => ipv6(v6),
        };
    }
    let name = mapped.strip_suffix('.').unwrap_or(mapped);
    if literal_like(name) {
        LinkUrlClass::Invalid
    } else if metadata_host(name) {
        LinkUrlClass::Metadata
    } else {
        LinkUrlClass::Public
    }
}

fn validated_host(raw: &str, allow_private: bool) -> Option<Cow<'_, str>> {
    if raw.len() > MAX_URL_BYTES || raw.bytes().any(|b| b <= b' ' || b == 0x7f || b == b'\\') {
        return None;
    }
    let (scheme, rest) = raw.split_once("://")?;
    let (authority, tail) = rest.split_at(rest.find(['/', '?', '#']).unwrap_or(rest.len()));
    if !http(scheme) || authority.contains('@') || !valid_escapes(tail) {
        return None;
    }
    let (host, port) = split_authority(authority)?;
    if !port.is_empty() && !valid_port(port) {
        return None;
    }
    // Only reuse a canonical name after the same host-byte check. Brackets,
    // escaped octets, zones and non-ASCII case mappings still use the full decoder.
    let bracketed = authority.starts_with('[');
    let host = if !bracketed && host.is_ascii() && !host.contains('%') {
        check_host_name(host)?;
        if host.bytes().any(|b| b.is_ascii_uppercase()) {
            Cow::Owned(host.to_ascii_lowercase())
        } else {
            Cow::Borrowed(host)
        }
    } else {
        Cow::Owned(hub_host(host, bracketed)?)
    };
    match static_class(&host) {
        LinkUrlClass::Public => Some(host),
        LinkUrlClass::Private if allow_private => Some(host),
        _ => None,
    }
}

fn blocked<'a>(url: &str, origin: &'a str, allow_private: bool) -> Offer<'a> {
    // Only an entire ASCII scheme followed by a colon can match. Do not parse
    // the payload or hand it back, even if it contains another URL.
    let scheme = url.split_once(':').map_or("", |(s, _)| s);
    let mut offer = Offer {
        include_eligible: Some(!http(scheme)),
        ..Offer::default()
    };
    if !scheme.is_empty()
        && SCHEMES
            .lines()
            .any(|allowed| allowed.trim().eq_ignore_ascii_case(scheme))
    {
        offer.handoff_reason = Reason::CustomScheme;
        if validated_host(origin, allow_private).is_some() {
            offer.handoff_eligible = true;
            offer.handoff_url = origin;
        }
    }
    offer
}

fn page(url: &str, allow_private: bool) -> Offer<'_> {
    let absent = Offer {
        handoff_host: Some(Cow::Borrowed("")),
        ..Offer::default()
    };
    let Some(original) = validated_host(url, allow_private) else {
        return absent;
    };
    let host = original.trim();
    let host = host.strip_suffix('.').unwrap_or(host);
    let matches = |domains: &[&str]| {
        domains
            .iter()
            .any(|d| host.strip_suffix(d).is_some_and(|p| p.is_empty() || p.ends_with('.')))
    };
    let reason = if matches(APP_LINK) {
        Reason::AppLink
    } else if matches(SIGN_IN) {
        Reason::SsoDeviceBinding
    } else {
        return absent;
    };
    Offer {
        handoff_eligible: true,
        handoff_reason: reason,
        handoff_url: url,
        handoff_host: Some(match &original {
            Cow::Borrowed(raw) => {
                let name = raw.trim();
                Cow::Borrowed(name.strip_suffix('.').unwrap_or(name))
            }
            Cow::Owned(_) => Cow::Owned(host.to_owned()),
        }),
        ..Offer::default()
    }
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    const INVALID: &str = "preview_handoff: invalid input";
    let request: Navigation<'_> = replay_record(input).ok_or(INVALID)?;
    let offer = match &request {
        Navigation::Blocked {
            url,
            origin,
            allow_private,
        } => blocked(url, origin, *allow_private),
        Navigation::Page { url, allow_private } => page(url, *allow_private),
    };
    let size = 120 + offer.handoff_url.len() + offer.handoff_host.as_deref().map_or(0, str::len);
    encode_sized(&offer, size).ok_or(INVALID)
}
