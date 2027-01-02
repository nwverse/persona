//! Clean disagreements independently of the legacy lists. A newer status is neither open nor
//! settled; only the latter may carry an outcome. Never infer a decision link from a timestamp.

use crate::minutes::{self, array, text, time, whole};
use serde::Serialize;
use serde_json::{Number, Value};

#[derive(Clone, Copy, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum Resolution {
    Open,
    Settled,
}

#[derive(Serialize)]
pub(super) struct Position<'a> {
    pub stance: &'a str,
    pub at: Option<&'a Number>,
    pub who: Option<&'a str>,
}

#[derive(Serialize)]
pub(super) struct Outcome<'a> {
    pub text: &'a str,
    pub at: Option<&'a Number>,
    decision: Option<usize>,
}

#[derive(Serialize)]
pub(super) struct Disagreement<'a> {
    pub question: &'a str,
    topic: Option<&'a str>,
    pub status: Option<Resolution>,
    at: Option<&'a Number>,
    pub positions: Vec<Position<'a>>,
    pub outcome: Option<Outcome<'a>>,
}

fn clean_one(row: &Value, decisions: usize) -> Option<Disagreement<'_>> {
    let question = text(&row["question"])?;
    let positions: Vec<_> = array(&row["positions"])
        .iter()
        .filter_map(|p| {
            Some(Position {
                stance: text(&p["stance"])?,
                at: time(&p["at"]),
                who: text(&p["who"]),
            })
        })
        .collect();
    if positions.len() < 2 {
        return None;
    }
    let status = match row["status"].as_str() {
        Some("open") => Some(Resolution::Open),
        Some("settled") => Some(Resolution::Settled),
        _ => None,
    };
    let outcome = if status == Some(Resolution::Settled) {
        let value = &row["outcome"];
        text(&value["text"]).map(|text| Outcome {
            text,
            at: time(&value["at"]),
            decision: whole(&value["decision"])
                .and_then(|i| usize::try_from(i).ok())
                .filter(|&i| i < decisions),
        })
    } else {
        None
    };
    Some(Disagreement {
        question,
        topic: text(&row["topic"]),
        status,
        at: time(&row["at"]),
        positions,
        outcome,
    })
}

pub(super) fn clean(raw: &Value, decisions: usize) -> Vec<Disagreement<'_>> {
    array(raw).iter().filter_map(|row| clean_one(row, decisions)).collect()
}

#[derive(Serialize)]
struct DebatesView<'a> {
    debates: Vec<Disagreement<'a>>,
    markdown: Option<String>,
}

/// Project `{minutes}` into ordered disagreements and the same Markdown as the overview reader.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let doc = minutes::document(json).ok_or("minutes_debates: invalid input")?;
    let views = minutes::views(&doc);
    minutes::encode(
        &DebatesView {
            debates: views.debates,
            markdown: views.markdown,
        },
        "minutes_debates: invalid result",
    )
}
