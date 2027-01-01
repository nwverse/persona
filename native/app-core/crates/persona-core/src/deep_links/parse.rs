//! Match configured addresses without resolving a host, normalizing away a traversal,
//! or allowing the query of a web link to choose a different hub.

use core::net::Ipv6Addr;
use serde::Serialize;

use super::codec::{Encoding, Path, Query, escape};
use super::{Hub, HubID, MachineID, Page, Record, SessionID, route};
use crate::compat::message_namespaces;

#[derive(Serialize)]
#[serde(rename_all = "kebab-case")]
enum Reason {
    External,
    NotAPage,
    Unsafe,
}

#[derive(Serialize)]
struct Destination {
    #[serde(flatten)]
    page: Page,
    #[serde(skip_serializing_if = "Option::is_none")]
    hub: Option<HubID>,
}

#[derive(Serialize)]
pub(super) struct Parsed {
    page: Option<Destination>,
    #[serde(skip_serializing_if = "Option::is_none")]
    reason: Option<Reason>,
    #[serde(skip_serializing_if = "Option::is_none")]
    route: Option<String>,
}

impl Parsed {
    fn rejected(reason: Reason) -> Self {
        Self {
            page: None,
            reason: Some(reason),
            route: None,
        }
    }

    fn result(page: Option<Page>, hub: Option<&HubID>, route: Option<String>) -> Self {
        Self {
            reason: page.is_none().then_some(Reason::NotAPage),
            page: page.map(|page| Destination {
                page,
                hub: hub.cloned(),
            }),
            route,
        }
    }
}

fn forbidden(raw: &str) -> bool {
    raw.chars().any(|c| c.is_control() || c.is_whitespace() || c == '\\')
}

fn split_address(raw: &str) -> (&str, &str) {
    raw.split_at(raw.find(['/', '?', '#']).unwrap_or(raw.len()))
}

fn split_route(raw: &str) -> (&str, &str) {
    let route = raw.split_once('#').map_or(raw, |(r, _)| r);
    route.split_once('?').unwrap_or((route, ""))
}

struct Origin<'a> {
    host: &'a str,
    port: u16,
}

impl<'a> Origin<'a> {
    // A syntactically ordinary external host need not be a native pairing identity.
    // Compare only literal, ASCII pairing names and IPs; never resolve an authority.
    fn pairable(&self) -> bool {
        self.host.is_ascii() && !self.host.contains('_')
    }

    fn parse(scheme: &str, authority: &'a str) -> Option<Self> {
        let (host, rest) = if let Some(ip) = authority.strip_prefix('[') {
            let (host, rest) = ip.split_once(']')?;
            host.parse::<Ipv6Addr>().ok()?;
            (host, rest)
        } else {
            let (host, rest) = authority.split_at(authority.find(':').unwrap_or(authority.len()));
            if host.strip_suffix('.').unwrap_or(host).split('.').any(|label| {
                label.is_empty()
                    || label.starts_with('-')
                    || label.ends_with('-')
                    || !label.chars().all(|c| c.is_alphanumeric() || matches!(c, '-' | '_'))
            }) {
                return None;
            }
            (host, rest)
        };
        let default = if scheme.eq_ignore_ascii_case("https") {
            443
        } else if scheme.eq_ignore_ascii_case("http") {
            80
        } else {
            return None;
        };
        let port = if rest.is_empty() {
            default
        } else {
            let digits = rest.strip_prefix(':')?;
            if !digits.bytes().all(|b| b.is_ascii_digit()) {
                return None;
            }
            digits.parse::<u16>().ok()?
        };
        (port != 0).then_some(Self { host, port })
    }
}

fn address(value: &str, allow_bare: bool) -> Option<(Origin<'_>, &str)> {
    if forbidden(value) || value.contains(['?', '#']) {
        return None;
    }
    let (scheme, rest) = match value.split_once("://") {
        Some(pair) => pair,
        None if allow_bare => ("http", value),
        None => return None,
    };
    let (authority, raw) = split_address(rest);
    let origin = Origin::parse(scheme, authority)?;
    let prefix = raw.trim_end_matches('/');
    Path::parse(prefix)?;
    Some((origin, prefix))
}

pub(super) fn valid_web_base(base: &str) -> bool {
    address(base, false).is_some()
}

fn web(scheme: &str, authority: &str, raw: &str, hubs: &[Record<Hub>]) -> Result<Parsed, Reason> {
    let origin = Origin::parse(scheme, authority).ok_or(Reason::Unsafe)?;
    if !origin.pairable() {
        return Err(Reason::External);
    }
    let (path, search) = split_route(raw);
    let mut best = None;
    for hub in hubs {
        for addr in &hub.addresses {
            let Some((base, prefix)) = address(addr.trim(), true) else {
                continue;
            };
            if origin.port != base.port || !origin.host.eq_ignore_ascii_case(base.host) {
                continue;
            }
            let Some(rest) = path.strip_prefix(prefix) else {
                continue;
            };
            if !rest.is_empty() && !rest.starts_with('/') {
                continue;
            }
            // Longest complete path prefix wins. Equal matches retain the first paired profile.
            if best.is_none_or(|(_, length)| prefix.len() > length) {
                best = Some((&hub.id, prefix.len()));
            }
        }
    }
    let (id, length) = best.ok_or(Reason::External)?;
    let path = Path::parse(&path[length..]).ok_or(Reason::Unsafe)?;
    let query = Query::parse(search).ok_or(Reason::Unsafe)?;
    Ok(Parsed::result(route::page("", &path, &query), Some(id), None))
}

fn live_activity(query: &Query, desktop: bool) -> Result<(Page, Option<String>), Reason> {
    let (machine, session) = (query.get("machine"), query.get("session"));
    let mut raw = String::from("/s");
    for id in [machine, session] {
        if id.trim().is_empty() || id.contains(['/', '\\']) {
            return Err(Reason::Unsafe);
        }
        raw.push('/');
        escape(&mut raw, id, Encoding::Component);
    }
    let path = Path::parse(&raw).ok_or(Reason::Unsafe)?;
    let page = Page::Session {
        machine: MachineID::new(machine),
        session: SessionID::new(session),
        at: String::new(),
        view: None,
    };
    Ok((page, desktop.then(|| route::desktop(&path, query, true))))
}

fn app(host: &str, raw: &str, hubs: &[Record<Hub>], desktop: bool) -> Result<Parsed, Reason> {
    if host.is_empty() || !host.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-') {
        return Err(Reason::Unsafe);
    }
    let (raw_path, search) = split_route(raw);
    let query = Query::parse(search).ok_or(Reason::Unsafe)?;
    let path = Path::parse(raw_path).ok_or(Reason::Unsafe)?;
    let desktop = desktop && !raw.contains('#');
    let host = host.to_ascii_lowercase();
    let (page, route) = if host != "open" {
        (route::page(&host, &path, &query), None)
    } else if !path.parts.is_empty() {
        (
            route::page("", &path, &query),
            desktop.then(|| route::desktop(&path, &query, false)),
        )
    } else if query.0.iter().any(|(k, _)| k == "route") {
        // Desktop's original form wraps exactly one path and its own query. Do not
        // recursively interpret a nested URL, or merge keys from two query strings.
        let carried = query.get("route");
        if !carried.starts_with('/')
            || carried.contains('\\')
            || query.0.iter().filter(|(k, _)| k == "route").count() != 1
        {
            return Err(Reason::Unsafe);
        }
        let (raw, search) = split_route(carried);
        let inner = Path::parse(raw).ok_or(Reason::Unsafe)?;
        let fields = Query::parse(search).ok_or(Reason::Unsafe)?;
        (
            route::page("", &inner, &fields),
            (desktop && query.0.len() == 1).then(|| route::desktop(&inner, &fields, false)),
        )
    } else if query.0.iter().any(|(k, _)| k == "machine" || k == "session") {
        let (page, route) = live_activity(&query, desktop)?;
        (Some(page), route)
    } else {
        (
            None,
            (desktop && raw_path == "/").then(|| route::desktop(&path, &query, false)),
        )
    };
    let requested = query.get("hub");
    if query.0.iter().any(|(k, v)| k == "hub" && v != requested) {
        return Err(Reason::Unsafe);
    }
    let hub = if requested.is_empty() {
        None
    } else if let Some(hub) = hubs.iter().find(|h| h.id.as_str() == requested) {
        Some(&hub.id)
    } else {
        // Action hosts own their own hub parameter. Only an actual page can
        // be off-hub; neither case may hand a route to the current Desktop.
        return Err(if page.is_some() {
            Reason::External
        } else {
            Reason::NotAPage
        });
    };
    Ok(Parsed::result(page, hub, route))
}

fn resolve(url: &str, hubs: &[Record<Hub>], desktop: bool) -> Result<Parsed, Reason> {
    let (scheme, rest) = url.split_once(':').ok_or(Reason::External)?;
    let is_app = message_namespaces().iter().any(|s| s.eq_ignore_ascii_case(scheme));
    if forbidden(url)
        || matches!(
            scheme.to_ascii_lowercase().as_str(),
            "javascript" | "data" | "file" | "vbscript"
        )
    {
        return Err(Reason::Unsafe);
    }
    if !is_app && !scheme.eq_ignore_ascii_case("https") && !scheme.eq_ignore_ascii_case("http") {
        return Err(Reason::External);
    }
    let (authority, raw) = split_address(rest.strip_prefix("//").ok_or(Reason::Unsafe)?);
    if authority.contains('@') {
        return Err(Reason::Unsafe);
    }
    if is_app {
        app(authority, raw, hubs, desktop)
    } else {
        web(scheme, authority, raw, hubs)
    }
}

pub(super) fn parse(url: &str, hubs: &[Record<Hub>], desktop: bool) -> Parsed {
    resolve(url, hubs, desktop).unwrap_or_else(Parsed::rejected)
}
