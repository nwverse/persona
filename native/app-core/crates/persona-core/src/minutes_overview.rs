//! The retained summary card. Group titles and bold places have already been chosen by the
//! writer; a reader prunes empty branches, but does not regroup, normalize or strip punctuation.

use crate::minutes::{self, array, citation, text, time};
use serde::{Deserialize, Serialize, Serializer};
use serde_json::{Number, Value};

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Layout {
    Overview,
    Legacy,
}

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum Glyph {
    Progress,
    Schedule,
    Release,
    Performance,
    Metrics,
    Tooling,
    Quality,
    Design,
    People,
    Customer,
    Budget,
    Risk,
    #[serde(other)]
    General,
}

#[derive(Serialize)]
pub(super) struct Segment<'a> {
    pub text: &'a str,
    pub bold: bool,
}

/// Exact UTF-8 substring search has the same boundaries as exact code-unit search on valid
/// Unicode. A miss leaves the cursor alone; even two identical entries need separate matches.
fn split<'a>(text: &'a str, strong: &Value) -> Vec<Segment<'a>> {
    let mut rest = text;
    let mut spans = Vec::new();
    for s in array(strong).iter().filter_map(Value::as_str).filter(|s| !s.is_empty()) {
        if let Some((plain, tail)) = rest.split_once(s) {
            if !plain.is_empty() {
                spans.push(Segment {
                    text: plain,
                    bold: false,
                });
            }
            spans.push(Segment {
                text: &rest[plain.len()..plain.len() + s.len()],
                bold: true,
            });
            rest = tail;
        }
    }
    if !rest.is_empty() {
        spans.push(Segment {
            text: rest,
            bold: false,
        });
    }
    spans
}

// The display joins adjacent runs of equal weight. Keep the individual matches above for
// Markdown, which encloses every match in its own delimiters, even when they touch.
fn display_runs<S: Serializer>(spans: &[Segment<'_>], serializer: S) -> Result<S::Ok, S::Error> {
    use serde::ser::SerializeSeq;
    let mut seq = serializer.serialize_seq(None)?;
    for run in spans.chunk_by(|a, b| a.bold == b.bold) {
        if let [one] = run {
            seq.serialize_element(one)?;
        } else {
            let joined: String = run.iter().map(|p| p.text).collect();
            seq.serialize_element(&Segment {
                text: &joined,
                bold: run[0].bold,
            })?;
        }
    }
    seq.end()
}

#[derive(Serialize)]
pub(super) struct CitedLine<'a> {
    #[serde(serialize_with = "display_runs")]
    pub segments: Vec<Segment<'a>>,
    pub at: Option<&'a Number>,
    pub photo: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub artifact: Option<u64>,
}

#[derive(Serialize)]
pub(super) struct Bullet<'a> {
    #[serde(flatten)]
    pub line: CitedLine<'a>,
    pub who: Option<&'a str>,
    pub decision: bool,
}

#[derive(Serialize)]
pub(super) struct Topic<'a> {
    pub title: &'a str,
    icon: Glyph,
    pub bullets: Vec<Bullet<'a>>,
}

#[derive(Serialize)]
pub(super) struct Group<'a> {
    pub title: &'a str,
    pub topics: Vec<Topic<'a>>,
}

#[derive(Serialize)]
pub(super) struct Card<'a> {
    pub headline: Option<&'a str>,
    pub conclusions: Vec<CitedLine<'a>>,
    pub groups: Vec<Group<'a>>,
}

fn line<'a>(row: &'a Value, renderable: &mut bool) -> Option<CitedLine<'a>> {
    let words = text(&row["text"])?;
    let photo = citation(&row["photo"]);
    let artifact = citation(&row["artifact"]);
    *renderable &= row["photo"].is_null() || photo.is_some();
    *renderable &= row["artifact"].is_null() || artifact.is_some();
    *renderable &= row["strong"].is_null()
        || row["strong"]
            .as_array()
            .is_some_and(|items| items.iter().all(Value::is_string));
    Some(CitedLine {
        segments: split(words, &row["strong"]),
        at: time(&row["at"]),
        photo,
        artifact,
    })
}

pub(super) fn clean(raw: &Value) -> (Option<Card<'_>>, bool) {
    let source = array(&raw["groups"]);
    if source.is_empty() {
        return (None, true);
    }
    // Optional members can be absent. A wrong type can still yield a useful client
    // view but the writer cannot have produced this card. Do not render that lossy view.
    let optional_string = |v: &Value| v.is_null() || v.is_string();
    // The writer skips only empty strings. Omitting a whitespace-only label from the
    // client view must not silently remove a line or speaker suffix from its export.
    let optional_label = |v: &Value| v.is_null() || v.as_str() == Some("") || text(v).is_some();
    let mut renderable =
        optional_label(&raw["headline"]) && (raw["conclusions"].is_null() || raw["conclusions"].is_array());
    let mut groups = Vec::new();
    for g in source {
        // The display treats a whitespace-only title as absent. It is not a writer-produced
        // heading, so do not silently change its bytes in the Markdown of a multi-group card.
        let title = text(&g["title"]).unwrap_or_default();
        renderable &=
            optional_string(&g["title"]) && (source.len() == 1 || g["title"].as_str().unwrap_or_default() == title);
        let mut topics = Vec::new();
        for t in array(&g["topics"]) {
            renderable &= optional_string(&t["icon"]);
            let Some(title) = text(&t["title"]) else {
                renderable = false;
                continue;
            };
            let mut bullets = Vec::new();
            for row in array(&t["bullets"]) {
                if let Some(line) = line(row, &mut renderable) {
                    renderable &=
                        optional_label(&row["who"]) && (row["decision"].is_null() || row["decision"].is_boolean());
                    bullets.push(Bullet {
                        line,
                        who: text(&row["who"]),
                        decision: row["decision"] == true,
                    });
                } else {
                    renderable = false;
                }
            }
            if bullets.is_empty() {
                renderable = false;
                continue;
            }
            let icon = match &t["icon"] {
                value @ Value::String(_) => Glyph::deserialize(value).unwrap_or(Glyph::General),
                _ => Glyph::General,
            };
            topics.push(Topic { title, icon, bullets });
        }
        if topics.is_empty() {
            renderable = false;
        } else {
            groups.push(Group { title, topics });
        }
    }
    if groups.is_empty() {
        return (None, false);
    }
    let raw_conclusions = array(&raw["conclusions"]);
    let conclusions: Vec<_> = raw_conclusions
        .iter()
        .filter_map(|c| line(c, &mut renderable))
        .collect();
    renderable &= conclusions.len() == raw_conclusions.len();
    let card = Card {
        headline: text(&raw["headline"]),
        conclusions,
        groups,
    };
    (Some(card), renderable)
}

#[derive(Serialize)]
struct OverviewView<'a> {
    layout: Layout,
    overview: Option<Card<'a>>,
    markdown: Option<String>,
}

/// Project `{minutes}` into the summary-card or legacy layout, and its reproducible Markdown.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let doc = minutes::document(json).ok_or("minutes_overview: invalid input")?;
    let views = minutes::views(&doc);
    let layout = if views.card.is_some() {
        Layout::Overview
    } else {
        Layout::Legacy
    };
    minutes::encode(
        &OverviewView {
            layout,
            overview: views.card,
            markdown: views.markdown,
        },
        "minutes_overview: invalid result",
    )
}
