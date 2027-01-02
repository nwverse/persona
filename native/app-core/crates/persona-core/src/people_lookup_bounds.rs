//! Separate the link, the client batch and the query sent to one provider. Each has a different bound.

use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use crate::deep_links::codec::unescape;
use crate::projection_input::{record, replay_request, web_whitespace};

const ROOT: &str = "persona://person/";
const LIMIT: usize = 128;

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    ParseHref,
    ClientWire,
    ProviderWire,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Href {
    href: String,
}

#[derive(Serialize)]
struct ParsedHref {
    query: String,
    source: Option<String>,
}

fn person_path(query: &str) -> Option<&str> {
    let (root, path) = query.split_at_checked(ROOT.len())?;
    root.eq_ignore_ascii_case(ROOT).then_some(path)
}

fn valid_query(query: &str) -> bool {
    !query.is_empty() && query.chars().nth(LIMIT).is_none() && !query.contains(['\r', '\n', '\0'])
}

fn parse_href(href: &str) -> Option<ParsedHref> {
    if href.contains(char::is_control) {
        return None;
    }
    let path = person_path(href.trim_matches(web_whitespace))?;
    let (source, raw) = match path.split_once('/') {
        None => (None, path),
        Some((source, raw)) => {
            let mut bytes = source.bytes();
            if source.len() > 32
                || !bytes.next()?.is_ascii_alphanumeric()
                || !bytes.all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-'))
            {
                return None;
            }
            (Some(source.to_ascii_lowercase()), raw)
        }
    };
    // Each scalar needs at most four percent-encoded UTF-8 bytes. This is a path, not form data.
    if raw.len() > LIMIT * 12 || raw.contains(['/', '?', '#']) || raw.contains(web_whitespace) {
        return None;
    }
    let decoded = unescape(raw, false, true)?;
    if decoded.contains(char::is_control) {
        return None;
    }
    let id = decoded.trim_matches(web_whitespace);
    if !valid_query(id) {
        return None;
    }
    let query = match &source {
        Some(prefix) => {
            let query = format!("{ROOT}{prefix}/{id}");
            valid_query(&query).then_some(query)?
        }
        // Keep explicit intent until the client knows whether the hub understands a source-less URI.
        None => format!("{ROOT}{id}"),
    };
    Some(ParsedHref { query, source })
}

fn sourceless_id(query: &str, whitespace: fn(char) -> bool) -> Option<&str> {
    let id = person_path(query)?.trim_matches(whitespace);
    (!id.is_empty() && !id.contains('/')).then_some(id)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Batch {
    #[serde(default)]
    supports_sourceless_uri: bool,
    queries: Vec<String>,
}

#[derive(Serialize)]
struct ClientWire<'a> {
    wire_queries: Vec<&'a str>,
}

impl Batch {
    fn wire(&self) -> ClientWire<'_> {
        let mut seen = BTreeSet::new();
        let mut wire_queries = Vec::new();
        for query in &self.queries {
            let wire = if self.supports_sourceless_uri {
                query.as_str()
            } else {
                sourceless_id(query, web_whitespace).unwrap_or(query)
            };
            let wire = wire.trim_matches(web_whitespace);
            if valid_query(wire) && seen.insert(wire) {
                wire_queries.push(wire);
            }
        }
        ClientWire { wire_queries }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ProviderQuery {
    prefixes: Vec<String>,
    #[serde(default)]
    target_source: String,
    query: String,
}

#[derive(Serialize)]
struct ProviderWire {
    ok: bool,
    wire_query: String,
}

// Go compares each scalar with SimpleFold. Real manifest prefixes are ASCII, but a
// replay may also supply Unicode aliases. Never equate a multi-scalar expansion with an ID.
fn fold(c: char) -> char {
    match c {
        c if c.is_ascii() => return c.to_ascii_uppercase(),
        // Dotless i is not in the default I/i class. The other pairs share a full
        // uppercase expansion but have distinct single-scalar spellings (Unicode 17).
        '\u{131}' => return c,
        '\u{1fd3}' => return '\u{390}',
        '\u{1fe3}' => return '\u{3b0}',
        '\u{fb05}' => return '\u{fb06}',
        _ => (),
    }
    let mut lower = c.to_lowercase();
    let first = lower.next().unwrap_or(c);
    if lower.next().is_some() {
        return c;
    }
    let mut upper = first.to_uppercase();
    let folded = upper.next().unwrap_or(first);
    if upper.next().is_some() { first } else { folded }
}

impl ProviderQuery {
    fn prefix(&self) -> Option<&str> {
        let mut first = None;
        for prefix in &self.prefixes {
            let prefix = prefix.trim();
            if prefix.is_empty() || prefix.contains(['/', '\r', '\n', '\0']) {
                continue;
            }
            first.get_or_insert(prefix);
            if prefix.chars().map(fold).eq(self.target_source.chars().map(fold)) {
                return Some(prefix);
            }
        }
        first
    }

    fn wire(&self) -> ProviderWire {
        let q = self.query.as_str();
        let id = sourceless_id(q, char::is_whitespace).or_else(|| {
            // A scoped URI, mention or prefix shorthand already carries its own routing.
            (!self.target_source.is_empty() && !q.starts_with('@') && !q.contains(':')).then_some(q)
        });
        let wire = match id {
            Some(id) => match self.prefix() {
                Some(prefix) => format!("{ROOT}{prefix}/{id}"),
                None => id.to_owned(),
            },
            None => q.to_owned(),
        };
        let ok = valid_query(&wire);
        ProviderWire {
            ok,
            wire_query: if ok { wire } else { String::new() },
        }
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "people_lookup_bounds: invalid input";
    let (operation, input) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::ParseHref => serde_json::to_string(&parse_href(&record::<Href>(input).ok_or(INVALID)?.href)),
        Operation::ClientWire => serde_json::to_string(&record::<Batch>(input).ok_or(INVALID)?.wire()),
        Operation::ProviderWire => serde_json::to_string(&record::<ProviderQuery>(input).ok_or(INVALID)?.wire()),
    }
    .map_err(|_| INVALID)
}
