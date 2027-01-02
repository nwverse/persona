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

// A retained client ID is an opaque s-prefixed decimal, not a roster edit operand.
// Keep its spelling even when the digits would overflow a machine integer.
#[derive(Serialize)]
struct CitedSpeakerId<'a>(&'a str);

#[derive(Serialize)]
struct CitedSpeaker<'a> {
    speaker: CitedSpeakerId<'a>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    speaker_unsure: bool,
}

fn cited_speaker(row: &Value) -> Option<CitedSpeaker<'_>> {
    let speaker = row["speaker"].as_str()?;
    let [b's', b'1'..=b'9', rest @ ..] = speaker.as_bytes() else {
        return None;
    };
    rest.iter().all(u8::is_ascii_digit).then(|| CitedSpeaker {
        speaker: CitedSpeakerId(speaker),
        speaker_unsure: row["speaker_unsure"] == true,
    })
}

#[derive(Serialize)]
struct Supporter<'a> {
    #[serde(skip_serializing_if = "Option::is_none")]
    at: Option<&'a Number>,
    #[serde(flatten)]
    attribution: Option<CitedSpeaker<'a>>,
}

fn supporter(row: &Value) -> Option<Supporter<'_>> {
    let at = time(&row["at"]);
    let attribution = cited_speaker(row);
    (at.is_some() || attribution.is_some()).then_some(Supporter { at, attribution })
}

#[derive(Serialize)]
pub(super) struct Position<'a> {
    pub stance: &'a str,
    pub at: Option<&'a Number>,
    pub who: Option<&'a str>,
    #[serde(flatten)]
    attribution: Option<CitedSpeaker<'a>>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    also: Vec<Supporter<'a>>,
}

impl CitedSpeaker<'_> {
    fn stored(&self) -> bool {
        self.speaker.0.len() <= 10
    }
}

pub(super) enum WriterLabels {
    Plain,
    Fallback,
    NeedsRoster,
}

// The Web reader also keeps speaker-only citations and IDs of any length. The Go wire
// decoder keeps IDs with up to nine digits and the first two timed supporting lines.
// A timed line without a valid speaker still occupies one of those two places.
pub(super) fn writer_labels(debates: &[Disagreement<'_>]) -> WriterLabels {
    let mut labels = WriterLabels::Plain;
    for position in debates.iter().flat_map(|d| &d.positions) {
        if let Some(main) = position.attribution.as_ref().filter(|c| c.stored()) {
            if !main.speaker_unsure {
                return WriterLabels::NeedsRoster;
            }
            labels = WriterLabels::Fallback;
        }
        for line in position.also.iter().filter(|s| s.at.is_some()).take(2) {
            if line
                .attribution
                .as_ref()
                .is_some_and(|c| c.stored() && !c.speaker_unsure)
            {
                return WriterLabels::NeedsRoster;
            }
            labels = WriterLabels::Fallback;
        }
    }
    labels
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

fn clean_one<'a>(
    row: &'a Value,
    decisions: usize,
    mut label: impl FnMut(&'a Value) -> Option<&'a str>,
) -> Option<Disagreement<'a>> {
    let question = label(&row["question"])?;
    let positions: Vec<_> = array(&row["positions"])
        .iter()
        .filter_map(|p| {
            Some(Position {
                stance: label(&p["stance"])?,
                at: time(&p["at"]),
                who: label(&p["who"]),
                attribution: cited_speaker(p),
                also: array(&p["also"]).iter().filter_map(supporter).collect(),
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
        label(&value["text"]).map(|text| Outcome {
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

// Unlike the overview writer, the hub cleans debate labels before rendering. Its
// strings.TrimSpace uses Unicode White_Space, not the clients' ECMAScript trim.
fn writer_text(value: &Value) -> Option<&str> {
    value.as_str().filter(|s| !s.trim().is_empty())
}

pub(super) fn clean(raw: &Value, decisions: usize) -> (Vec<Disagreement<'_>>, bool) {
    let mut renderable = true;
    let mut debates = Vec::new();
    for row in array(raw) {
        let mut differs = false;
        let client = clean_one(row, decisions, |value| {
            let shown = text(value);
            differs |= shown.is_some() != writer_text(value).is_some();
            shown
        });
        // Only U+FEFF and U+0085 can change the blank test. A discarded row matters
        // only if the hub would keep it. Topic is display-only, never a Markdown label.
        if differs && (client.is_some() || clean_one(row, decisions, writer_text).is_some()) {
            renderable = false;
        }
        debates.extend(client);
    }
    (debates, renderable)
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
