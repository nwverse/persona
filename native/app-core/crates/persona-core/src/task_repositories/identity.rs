//! Repository roots are not browser URLs. Check traversal before dropping a page,
//! and keep the original path for the stricter link and clone checks.

use core::net::IpAddr;

use serde::{Deserialize, Serialize};

use crate::deep_links::codec::unescape;
use crate::hub_url::{split_authority, valid_escapes};
use crate::projection_input::web_whitespace;

#[derive(Debug, Eq, PartialEq, Ord, PartialOrd, Deserialize, Serialize)]
pub(super) struct Root {
    pub provider: String,
    pub instance_url: String,
    pub path: String,
    pub canonical_url: String,
}

#[derive(Clone, Copy, PartialEq)]
pub(super) enum Forge {
    Github,
    Gitlab,
    Generic,
    Custom,
    Reference,
}

fn provider_part(part: &str) -> bool {
    (1..=32).contains(&part.len())
        && part
            .bytes()
            .enumerate()
            .all(|(i, b)| b.is_ascii_lowercase() || b.is_ascii_digit() || i > 0 && matches!(b, b'-' | b'_'))
}

impl Forge {
    pub fn parse(id: &str) -> Option<Self> {
        match id {
            "github" => Some(Self::Github),
            "gitlab" => Some(Self::Gitlab),
            "git" => Some(Self::Generic),
            "reference" => Some(Self::Reference),
            _ if id.strip_prefix("node:").is_some_and(provider_part) => Some(Self::Custom),
            _ => {
                let (extension, contribution) = id.strip_prefix("ext:")?.split_once('/')?;
                (provider_part(extension) && provider_part(contribution)).then_some(Self::Custom)
            }
        }
    }
}

pub(super) fn plain_path(path: &str, limit: usize) -> bool {
    path.len() <= 512
        && path.split('/').enumerate().all(|(i, part)| {
            i < limit
                && !matches!(part, "" | "." | "..")
                && part.bytes().all(|b| b.is_ascii_alphanumeric() || b"-._~".contains(&b))
        })
}

fn without_git(path: &str) -> &str {
    match path.get(path.len().saturating_sub(4)..) {
        Some(end) if end.eq_ignore_ascii_case(".git") => &path[..path.len() - 4],
        _ => path,
    }
}

fn permitted_query(query: &str) -> bool {
    !query.contains(';')
        && valid_escapes(query)
        && query.split('&').all(|pair| {
            let key = pair.split_once('=').map_or(pair, |(k, _)| k);
            // Escapes are already well-formed. A non-UTF-8 key cannot be
            // one of the credential names: Go keeps its bytes and Web inserts
            // a replacement character. Still inspect every subsequent key.
            unescape(key, true, true).is_none_or(|key| {
                !matches!(
                    key.to_lowercase().as_str(),
                    "token"
                        | "access_token"
                        | "private_token"
                        | "auth"
                        | "authorization"
                        | "password"
                        | "api_key"
                        | "apikey"
                        | "signature"
                )
            })
        })
}

fn hostname(host: &str, bracketed: bool, reference: bool) -> Option<String> {
    if host.len() > 253 || host.contains(':') != bracketed {
        return None;
    }
    if let Ok(ip) = host.parse::<IpAddr>() {
        return Some(match ip.to_canonical() {
            IpAddr::V4(a) => a.to_string(),
            IpAddr::V6(a) => format!("[{a}]"),
        });
    }
    let label = host.rsplit('.').next()?.to_ascii_lowercase();
    if reference
        && (label.bytes().all(|b| b.is_ascii_digit())
            || label
                .strip_prefix("0x")
                .is_some_and(|s| s.bytes().all(|b| b.is_ascii_hexdigit())))
    {
        return None;
    }
    host.split('.')
        .all(|part| {
            (1..=63).contains(&part.len())
                && !part.starts_with('-')
                && !part.ends_with('-')
                && part.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-')
        })
        .then(|| host.to_ascii_lowercase())
}

fn port_is_valid(port: &str, minimum: u16) -> bool {
    port.parse::<u16>()
        .is_ok_and(|number| number >= minimum && number.to_string() == port)
}

const GITHUB_PAGES: &str = "tree blob raw blame commit commits pull pulls issues actions releases tags branches compare discussions wiki projects settings security network deployments packages graphs stargazers watchers forks";

// Go unescapes to bytes, not Unicode. An arbitrary escaped octet on a discarded
// subpage is allowed. Keep the byte-level traversal and RawPath checks even then.
fn path_spelling(raw: &str) -> Option<bool> {
    let plain = |b: u8| b.is_ascii_alphanumeric() || b"-._~$&+,/:;=@".contains(&b);
    let mut normal = true;
    let mut bytes = raw.bytes();
    let mut decoded = Vec::with_capacity(raw.len());
    while let Some(b) = bytes.next() {
        if b == b'%' {
            let (hi, lo) = (bytes.next()?, bytes.next()?);
            let byte = (16 * (hi as char).to_digit(16)? + (lo as char).to_digit(16)?) as u8;
            normal &= !hi.is_ascii_lowercase() && !lo.is_ascii_lowercase() && !plain(byte);
            decoded.push(byte);
        } else {
            normal &= plain(b);
            decoded.push(b);
        }
    }
    let unsafe_path = decoded
        .split(|&b| b == b'/')
        .any(|part| matches!(part, b"." | b"..") || part.iter().any(|b| matches!(b, b'\\' | 0 | b'\r' | b'\n')));
    (!unsafe_path).then_some(normal)
}

// The first two providers have page boundaries. Namespaces on other hosts must
// never be truncated to the last two components.
fn repository_path(raw: &str, forge: Forge, ssh: bool, api: bool, known: bool) -> Option<String> {
    let path = raw.strip_suffix('/').unwrap_or(raw);
    let path = if api { path.strip_prefix("repos/")? } else { path };
    let mut parts: Vec<_> = path.split('/').collect();
    // Reference addresses are roots, never subpages. Only public forges
    // canonicalize the case of a reference repository.
    if forge == Forge::Reference && api {
        return None;
    }
    if forge == Forge::Reference && !known {
        let root = without_git(path);
        return (plain_path(root, 20) && without_git(root) == root && !format!("/{root}").contains("/-/"))
            .then(|| root.to_owned());
    }
    if !ssh {
        match forge {
            Forge::Github if parts.len() > 2 => {
                if !GITHUB_PAGES.split_ascii_whitespace().any(|page| page == parts[2]) {
                    return None;
                }
                parts.truncate(2);
            }
            Forge::Gitlab => {
                if let Some(end) = parts.iter().position(|&p| p == "-") {
                    parts.truncate(end);
                }
            }
            Forge::Generic if parts.len() >= 4 && super::links::generic_segment(parts[parts.len() - 2]) => {
                parts.truncate(parts.len() - 2);
            }
            _ => (),
        }
    }
    if parts.len() < 2 || forge == Forge::Github && parts.len() != 2 {
        return None;
    }
    let last = parts.last_mut()?;
    *last = without_git(last);
    if parts
        .iter()
        .any(|p| p.starts_with(['-', '.']) || p.contains('~') || without_git(p) != *p)
    {
        return None;
    }
    let path = parts.join("/");
    plain_path(&path, 20).then(|| path.to_ascii_lowercase())
}

pub(super) struct Remote<'a> {
    pub root: Root,
    pub raw_path: &'a str,
    pub ssh: bool,
    // net/url sets RawPath when the spelling is not its default escape.
    pub default_path: bool,
}

impl<'a> Remote<'a> {
    // Web's local parseRepository handles the built-ins only. Generic and
    // custom identities on the Web come directly from the saved catalogue.
    pub fn web(url: &'a str, provider: &str) -> Option<Self> {
        if !matches!(provider, "" | "github" | "gitlab") || url.chars().any(web_whitespace) {
            return None;
        }
        let remote = Self::parse(url, provider)?;
        unescape(remote.raw_path, false, true)?;
        if remote.ssh && url.contains(['?', '#']) {
            return None;
        }
        Some(remote)
    }

    pub fn parse(url: &'a str, provider: &str) -> Option<Self> {
        if url.len() > 2048 || url.contains([' ', '\\']) || url.bytes().any(|b| b.is_ascii_control()) {
            return None;
        }
        let reference = provider == "reference";
        let (base, fragment) = url.split_once('#').unwrap_or((url, ""));
        let (base, query) = base.split_once('?').unwrap_or((base, ""));
        if !valid_escapes(fragment) || !permitted_query(query) {
            return None;
        }
        let (mut scheme, authority, raw_path) = if let Some((scheme, address)) = base.split_once("://") {
            let (authority, path) = address.split_once('/')?;
            let scheme = scheme.to_ascii_lowercase();
            let authority = match scheme.as_str() {
                "http" | "https" => authority,
                "ssh" => authority.strip_prefix("git@")?,
                _ => return None,
            };
            (scheme, authority, path)
        } else {
            let address = base.strip_prefix("git@")?;
            let colon = if reference && address.starts_with('[') {
                address.find("]:")? + 1
            } else {
                address.find(':')?
            };
            let path = &address[colon + 1..];
            (
                "ssh".to_owned(),
                &address[..colon],
                if reference {
                    path.strip_prefix('/').unwrap_or(path)
                } else {
                    path
                },
            )
        };
        let ssh = scheme == "ssh";
        if authority.ends_with(':')
            || ssh && (!query.is_empty() || !fragment.is_empty())
            || reference && (scheme == "http" || base != url)
        {
            return None;
        }
        let (host, mut port) = split_authority(authority)?;
        let mut host = hostname(host, authority.starts_with('['), reference)?;
        if Forge::parse(provider) == Some(Forge::Custom) {
            // No provider lookup: the caller must supply the exact canonical https root.
            let canonical = if port.is_empty() {
                host
            } else {
                format!("{host}:{port}")
            };
            if !url.starts_with("https://")
                || base != url
                || !plain_path(raw_path, 20)
                || !port.is_empty() && (port == "443" || !port_is_valid(port, 1))
                || authority != canonical
            {
                return None;
            }
            return Some(Self {
                root: Root {
                    provider: provider.to_owned(),
                    instance_url: format!("https://{authority}"),
                    path: raw_path.to_owned(),
                    canonical_url: url.to_owned(),
                },
                raw_path,
                ssh,
                default_path: true,
            });
        }
        let alternative = matches!(host.as_str(), "ssh.github.com" | "altssh.gitlab.com");
        if ssh {
            if !matches!(port, "" | "22") && !(alternative && port == "443") && !(reference && port_is_valid(port, 1)) {
                return None;
            }
            if alternative {
                host = if host == "ssh.github.com" {
                    "github.com"
                } else {
                    "gitlab.com"
                }
                .to_owned();
            }
            scheme = "https".to_owned();
            port = "";
        } else if alternative {
            return None;
        }
        let api = host == "api.github.com";
        if host == "www.github.com" || api {
            host = "github.com".to_owned();
        }
        if port == if scheme == "http" { "80" } else { "443" } {
            port = "";
        }
        if !port.is_empty() && !port_is_valid(port, if reference { 1 } else { 1024 }) {
            return None;
        }
        let known = match host.as_str() {
            "github.com" => "github",
            "gitlab.com" => "gitlab",
            _ => "",
        };
        if !known.is_empty() && port.is_empty() {
            scheme = "https".to_owned();
        }
        let provider = if provider.is_empty() { known } else { provider };
        if !reference && !known.is_empty() && provider != known {
            return None;
        }
        let forge = Forge::parse(provider)?;
        let path = repository_path(raw_path, forge, ssh, api, !known.is_empty())?;
        if reference && known == "github" && path.matches('/').count() != 1 {
            return None;
        }
        let mut instance_url = format!("{scheme}://{host}");
        if !port.is_empty() {
            instance_url.push(':');
            instance_url.push_str(port);
        }
        let canonical_url = format!("{instance_url}/{path}");
        Some(Self {
            root: Root {
                provider: provider.to_owned(),
                instance_url,
                path,
                canonical_url,
            },
            raw_path,
            ssh,
            default_path: path_spelling(raw_path)?,
        })
    }
}

impl Root {
    pub fn valid_transport(&self, raw: &str) -> bool {
        if raw.contains(['?', '#']) {
            return false;
        }
        if Forge::parse(&self.provider) == Some(Forge::Custom) {
            // The catalogue, not this reader, owns the provider's allowed clone hosts.
            return custom_clone(raw);
        }
        Remote::parse(raw, &self.provider).is_some_and(|r| {
            r.root == *self
                && (self.provider == "reference"
                    || without_git(r.raw_path.strip_suffix('/').unwrap_or(r.raw_path)).eq_ignore_ascii_case(&self.path))
        })
    }
}

fn custom_clone(raw: &str) -> bool {
    if raw.len() > 2048 || raw.contains([' ', '\\']) || raw.chars().any(char::is_control) {
        return false;
    }
    if let Some(address) = raw.strip_prefix("git@") {
        return address.split_once(':').is_some_and(|(host, path)| {
            !host.is_empty()
                && !host.contains(['/', '@', '[', ']'])
                && host == host.to_lowercase()
                && plain_path(path.strip_prefix('/').unwrap_or(path), 64)
        });
    }
    let Some((scheme, address)) = raw.split_once("://") else {
        return false;
    };
    let Some((authority, path)) = address.split_once('/') else {
        return false;
    };
    let Some(authority) = (match scheme.to_ascii_lowercase().as_str() {
        "https" => Some(authority),
        "ssh" => authority.strip_prefix("git@"),
        _ => None,
    }) else {
        return false;
    };
    !authority.ends_with(':')
        && split_authority(authority).is_some_and(|(host, _)| {
            host == host.to_lowercase() && !host.contains(['@', ':', '%', '[', ']']) && !authority.starts_with('[')
        })
        && plain_path(path, 64)
}
