//! Separate the link, the client batch and the query sent to one provider. Each has a different bound.

use std::borrow::Cow;
use std::collections::HashSet;

use serde::{Deserialize, Serialize};

use crate::deep_links::codec::unescape;
use crate::projection_input::{Text, encode_sized, record, replay_request, web_whitespace};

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
struct Href<'a> {
    #[serde(borrow)]
    href: Cow<'a, str>,
}

#[derive(Serialize)]
struct ParsedHref<'a> {
    query: String,
    source: Option<Cow<'a, str>>,
}

fn person_path(query: &str) -> Option<&str> {
    let (root, path) = query.split_at_checked(ROOT.len())?;
    root.eq_ignore_ascii_case(ROOT).then_some(path)
}

fn valid_query(query: &str) -> bool {
    !query.is_empty()
        && (query.len() <= LIMIT || (query.len() <= LIMIT * 4 && query.chars().nth(LIMIT).is_none()))
        && !query.as_bytes().iter().any(|b| matches!(b, b'\r' | b'\n' | 0))
}

fn scoped(prefix: &str, id: &str) -> String {
    let mut query = String::with_capacity(ROOT.len() + prefix.len() + 1 + id.len());
    query.push_str(ROOT);
    query.push_str(prefix);
    query.push('/');
    query.push_str(id);
    query
}

fn parse_href(href: &str) -> Option<ParsedHref<'_>> {
    // Controls in the trim margin still invalidate a link. The rest of the path is
    // checked again after percent decoding, before trimming the decoded identifier.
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
            (Some(source), raw)
        }
    };
    // Each scalar needs at most four percent-encoded UTF-8 bytes. This is a path, not form data.
    if raw.len() > LIMIT * 12 || raw.chars().any(|c| matches!(c, '/' | '?' | '#') || web_whitespace(c)) {
        return None;
    }
    let decoded = unescape(raw, false, true)?;
    if matches!(decoded, Cow::Owned(_)) && decoded.contains(char::is_control) {
        return None;
    }
    let id = decoded.trim_matches(web_whitespace);
    // Only scoped links include the ASCII prefix in the scalar limit. Keep explicit
    // intent until the client knows whether the hub understands a source-less URI.
    let limit = LIMIT - source.map_or(0, |s| ROOT.len() + s.len() + 1);
    if id.is_empty() || (id.len() > limit && id.chars().nth(limit).is_some()) {
        return None;
    }
    let source = source.map(|s| {
        if s.bytes().any(|b| b.is_ascii_uppercase()) {
            Cow::Owned(s.to_ascii_lowercase())
        } else {
            Cow::Borrowed(s)
        }
    });
    let query = match &source {
        Some(prefix) => scoped(prefix, id),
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
struct Batch<'a> {
    #[serde(default)]
    supports_sourceless_uri: bool,
    #[serde(borrow)]
    queries: Vec<Text<'a>>,
}

#[derive(Serialize)]
struct ClientWire<'a> {
    wire_queries: Vec<&'a str>,
}

impl Batch<'_> {
    fn encode(&self) -> Option<String> {
        let mut seen = HashSet::new();
        let mut wire_queries = Vec::new();
        let mut size = 20;
        for Text(query) in &self.queries {
            let wire = if self.supports_sourceless_uri {
                query.as_ref()
            } else {
                sourceless_id(query, web_whitespace).unwrap_or(query)
            };
            let wire = wire.trim_matches(web_whitespace);
            if valid_query(wire) && seen.insert(wire) {
                wire_queries.push(wire);
                size += wire.len() + 3;
            }
        }
        encode_sized(&ClientWire { wire_queries }, size)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ProviderQuery<'a> {
    #[serde(borrow)]
    prefixes: Vec<Text<'a>>,
    #[serde(default, borrow)]
    target_source: Cow<'a, str>,
    #[serde(borrow)]
    query: Cow<'a, str>,
}

#[derive(Serialize)]
struct ProviderWire<'a> {
    ok: bool,
    wire_query: Cow<'a, str>,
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

impl ProviderQuery<'_> {
    fn prefix(&self) -> Option<&str> {
        let mut first = None;
        let ascii = self.target_source.is_ascii();
        for Text(prefix) in &self.prefixes {
            let prefix = prefix.trim();
            if prefix.is_empty() || prefix.bytes().any(|b| matches!(b, b'/' | b'\r' | b'\n' | 0)) {
                continue;
            }
            first.get_or_insert(prefix);
            let matched = if ascii && prefix.is_ascii() {
                prefix.eq_ignore_ascii_case(&self.target_source)
            } else {
                prefix.chars().map(fold).eq(self.target_source.chars().map(fold))
            };
            if matched {
                return Some(prefix);
            }
        }
        first
    }

    fn wire(&self) -> ProviderWire<'_> {
        let q = self.query.as_ref();
        let id = sourceless_id(q, char::is_whitespace).or_else(|| {
            // A scoped URI, mention or prefix shorthand already carries its own routing.
            (!self.target_source.is_empty() && !q.starts_with('@') && !q.contains(':')).then_some(q)
        });
        let wire = match id {
            Some(id) => match self.prefix() {
                Some(prefix) => Cow::Owned(scoped(prefix, id)),
                None => Cow::Borrowed(id),
            },
            None => Cow::Borrowed(q),
        };
        let ok = valid_query(&wire);
        ProviderWire {
            ok,
            wire_query: if ok { wire } else { Cow::Borrowed("") },
        }
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "people_lookup_bounds: invalid input";
    let (operation, input) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::ParseHref => {
            let href: Href<'_> = record(input).ok_or(INVALID)?;
            let parsed = parse_href(&href.href);
            let size = parsed
                .as_ref()
                .map_or(4, |p| 28 + p.query.len() + p.source.as_deref().map_or(0, str::len));
            encode_sized(&parsed, size)
        }
        Operation::ClientWire => record::<Batch<'_>>(input).ok_or(INVALID)?.encode(),
        Operation::ProviderWire => {
            let request: ProviderQuery<'_> = record(input).ok_or(INVALID)?;
            let wire = request.wire();
            encode_sized(&wire, 30 + wire.wire_query.len())
        }
    }
    .ok_or(INVALID)
}
