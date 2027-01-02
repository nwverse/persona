//! Web pages named by a run's successful calls (`spec/fixtures/fold-sources`).

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};
use serde_json::Value;

pub use crate::fold_input::Input;
use crate::fold_input::{Results, Tool, ToolResult};
use crate::projection_input::Record;

const MAX_SOURCES: usize = 10;
const MAX_TITLE: usize = 200;
const CUT_NOTE: &str = "\n…（已截断"; // i18n-ignore: hub result clipping marker

#[derive(Debug, Serialize)]
pub struct Projection {
    pub sources: Vec<Source>,
}

#[derive(Debug, Serialize)]
pub struct Source {
    pub url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub title: String,
}

pub fn project(input: &Input) -> Projection {
    let mut pages = Projection { sources: Vec::new() };
    let mut searches = Vec::new();
    for (tool, args, result) in input.successful_calls(Results::LastSuccess) {
        match tool {
            Tool::WebFetch => {
                if let Some(url) = args.get("url").and_then(Value::as_str) {
                    pages.add(url, "");
                }
            }
            Tool::WebSearch => searches.push(result),
            _ => (),
        }
    }
    for result in searches {
        // Searches cannot displace opened pages or replace a nonempty title. A full
        // list alone is not enough: a later search can still name an untitled page.
        if pages.sources.len() == MAX_SOURCES && pages.sources.iter().all(|page| !page.title.is_empty()) {
            break;
        }
        pages.search(result);
    }
    pages
}

impl Projection {
    fn add(&mut self, url: &str, title: &str) {
        let url = url.trim();
        if !web_url(url) {
            return;
        }
        // Even after the cap, a search can fill in the first title of an opened page.
        if let Some(page) = self.sources.iter_mut().find(|page| page.url == url) {
            if page.title.is_empty() {
                page.title = source_title(title);
            }
        } else if self.sources.len() < MAX_SOURCES {
            self.sources.push(Source {
                url: url.into(),
                title: source_title(title),
            });
        }
    }

    fn search(&mut self, result: &ToolResult) {
        let text = result.text.as_deref().unwrap_or_default();
        let cut = text
            .rsplit_once(CUT_NOTE)
            .filter(|_| result.full_size.unwrap_or_default() > 0);
        let text = cut.map_or(text, |(prefix, _)| prefix);
        // A Links line selects the format for the entire result, even if its list is broken.
        let mut linked = false;
        for list in text.split('\n').filter_map(|line| line.strip_prefix("Links: ")) {
            linked = true;
            self.links(list);
        }
        if linked {
            return;
        }
        // A clipped line might end in a plausible but incomplete URL.
        let complete = if cut.is_some() {
            text.rsplit_once('\n').map_or("", |(lines, _)| lines)
        } else {
            text
        };
        for line in complete.split('\n').map(str::trim) {
            let (title, url) = line.rsplit_once("  ").unwrap_or(("", line));
            self.add(url, title);
        }
    }

    fn links(&mut self, list: &str) {
        #[derive(Deserialize)]
        struct Link {
            url: Option<String>,
            title: Option<String>,
        }
        // Decode one complete object at a time. Do not require a closing bracket, scan braces
        // in quoted text or resume after a malformed entry.
        let Some(mut rest) = list.strip_prefix('[') else { return };
        loop {
            let mut decoder = serde_json::Deserializer::from_str(rest).into_iter::<Record<Link>>();
            let Some(Ok(link)) = decoder.next() else { break };
            if let Some(url) = &link.url {
                self.add(url, link.title.as_deref().unwrap_or_default());
            }
            let Some(next) = rest[decoder.byte_offset()..].trim_start().strip_prefix(',') else {
                break;
            };
            rest = next;
        }
    }
}

fn web_url(url: &str) -> bool {
    let Some((scheme, rest)) = url.split_once("://") else {
        return false;
    };
    (scheme.eq_ignore_ascii_case("http") || scheme.eq_ignore_ascii_case("https"))
        && !rest.is_empty()
        && !rest.contains(char::is_whitespace)
}

fn source_title(title: &str) -> String {
    let mut chars = title.trim().chars();
    let mut title: String = chars.by_ref().take(MAX_TITLE).collect();
    if chars.next().is_some() {
        title.pop();
        title.push('…');
    }
    title
}
