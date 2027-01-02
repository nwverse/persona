//! Two independent views of the same retained document. Both use one renderer: a disagreement
//! cannot choose a different layout, and the absence of one must not add even a newline.

mod markdown;
mod words;

use crate::minutes_debates::{self, Disagreement};
use crate::minutes_overview::{self, Card};
use crate::projection_input::{Record, record, web_whitespace};
use serde::Deserialize;
use serde_json::{Number, Value};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    minutes: Record<Value>,
}

pub(super) fn document(json: &str) -> Option<Record<Value>> {
    if json.len() > crate::REPLAY_LIMIT {
        return None;
    }
    Some(record::<Request>(json)?.minutes)
}

pub(super) fn array(value: &Value) -> &[Value] {
    value.as_array().map_or(&[], Vec::as_slice)
}

/// Use trimming only to decide whether the field exists. Never move the boundaries of a span.
pub(super) fn text(value: &Value) -> Option<&str> {
    value.as_str().filter(|s| !s.trim_matches(web_whitespace).is_empty())
}

pub(super) fn time(value: &Value) -> Option<&Number> {
    value.as_number().filter(|n| n.as_f64().is_some_and(|x| x >= 0.0))
}

pub(super) fn whole(value: &Value) -> Option<u64> {
    if let Some(n) = value.as_u64() {
        return Some(n);
    }
    let x = value.as_f64()?;
    (x >= 0.0 && x < u64::MAX as f64 && x.fract() == 0.0).then_some(x as u64)
}

pub(super) fn citation(value: &Value) -> Option<u64> {
    whole(value).filter(|&n| n > 0)
}

// One long reference title can appear at many citation sites. Respect the host frame limit
// both during expansion and after JSON escaping (the record tag consumes one byte).
pub(super) const MAX_FRAME: usize = 16 * 1024 * 1024;

pub(super) fn encode(view: &impl serde::Serialize, error: &'static str) -> Result<String, &'static str> {
    let json = serde_json::to_string(view).map_err(|_| error)?;
    (json.len() < MAX_FRAME).then_some(json).ok_or(error)
}

pub(super) struct Views<'a> {
    pub card: Option<Card<'a>>,
    pub debates: Vec<Disagreement<'a>>,
    pub markdown: Option<String>,
}

pub(super) fn views(doc: &Value) -> Views<'_> {
    let (card, card_renderable) = minutes_overview::clean(&doc["overview"]);
    let (debates, debates_renderable) = minutes_debates::clean(&doc["debates"], array(&doc["decisions"]).len());
    // Partial client data can still be read. Do not invent a writer's document from lost
    // bullets or invalid citations (in particular, missing time is not a citation at zero).
    let markdown = if card_renderable && debates_renderable {
        markdown::render(doc, card.as_ref(), &debates)
    } else {
        None
    };
    Views {
        card,
        debates,
        markdown,
    }
}
