//! Read-only attribution and edit previews over a retained roster. The hub owns the actual
//! mutation, including any changes to the transcript. A preview never consumes a fixture answer.

mod edit;

use std::collections::{BTreeMap, BTreeSet};

use crate::projection_input::{Record, record, word};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

const INVALID: &str = "speakers_names: invalid input";

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Display,
    Edit,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request<'a> {
    #[serde(deserialize_with = "word")]
    kind: Kind,
    #[serde(borrow)]
    input: &'a RawValue,
}

/// Preserve numeric order when summing per-speaker times. The domain accepts only canonical
/// positive decimal numbers representable by the hub, never a sign or a leading zero.
#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(try_from = "String", into = "String")]
struct SpeakerId(i64);

impl SpeakerId {
    fn parse(raw: &str) -> Option<Self> {
        let digits = raw.strip_prefix('s')?;
        if !matches!(digits.as_bytes().first(), Some(b'1'..=b'9')) {
            return None;
        }
        digits.parse().ok().map(Self)
    }
}

impl TryFrom<String> for SpeakerId {
    type Error = &'static str;

    fn try_from(raw: String) -> Result<Self, Self::Error> {
        Self::parse(&raw).ok_or(INVALID)
    }
}

impl From<SpeakerId> for String {
    fn from(id: SpeakerId) -> Self {
        format!("s{}", id.0)
    }
}

#[derive(Clone, Deserialize, PartialEq, Serialize)]
struct Person {
    id: SpeakerId,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    name: String,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    me: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    merged_into: Option<SpeakerId>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    minor: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Attribution {
    people: Vec<Record<Person>>,
    position: Record<Position>,
    #[serde(rename = "next")]
    _next: Option<i64>,
}

#[derive(Deserialize)]
struct Position {
    #[serde(flatten)]
    main: Claim,
    who: Option<String>,
    #[serde(default)]
    also: Vec<Record<Claim>>,
}

#[derive(Deserialize)]
struct Claim {
    speaker: Option<String>,
    #[serde(default)]
    speaker_unsure: bool,
}

#[derive(Serialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
enum Label<'a> {
    Name { value: &'a str },
    Numbered { number: i64 },
    Who { value: &'a str },
}

#[derive(Serialize)]
struct AttributionView<'a> {
    displays: Vec<Label<'a>>,
}

impl Attribution {
    fn view(&self) -> AttributionView<'_> {
        let index: BTreeMap<_, _> = self.people.iter().map(|p| (p.id, p)).collect();
        // Resolve a retained chain once, even if many supporters point into it. None marks
        // a path in progress (or a cycle); a cycle cannot establish a different identity.
        let mut targets = BTreeMap::new();
        let mut path = Vec::new();
        let mut canonical = |claim: &Claim| {
            if claim.speaker_unsure {
                return None;
            }
            let first = SpeakerId::parse(claim.speaker.as_deref()?)?;
            let mut id = first;
            path.clear();
            while let Some(next) = index.get(&id).and_then(|p| p.merged_into) {
                if let Some(&known) = targets.get(&id) {
                    if let Some(root) = known {
                        id = root;
                        break;
                    }
                    return Some(first);
                }
                targets.insert(id, None);
                path.push(id);
                id = next;
            }
            for &child in &path {
                targets.insert(child, Some(id));
            }
            Some(id)
        };
        let main = canonical(&self.position.main);
        let mut seen = BTreeSet::new();
        let mut displays = Vec::new();
        for id in main
            .into_iter()
            .chain(self.position.also.iter().filter_map(|c| canonical(c)))
        {
            if seen.insert(id) {
                let name = index.get(&id).map_or("", |p| p.name.trim());
                displays.push(if name.is_empty() {
                    Label::Numbered { number: id.0 }
                } else {
                    Label::Name { value: name }
                });
            }
        }
        if main.is_none()
            && let Some(who) = self.position.who.as_deref().map(str::trim).filter(|s| !s.is_empty())
            && !displays
                .iter()
                .any(|d| matches!(d, Label::Name { value } if *value == who))
        {
            displays.insert(0, Label::Who { value: who });
        }
        AttributionView { displays }
    }
}

/// `{kind: "display" | "edit", input}`. Invalid envelopes are refused at the boundary;
/// rejected edits instead return the hub's structured failure, never a partially edited list.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > crate::REPLAY_LIMIT {
        return Err(INVALID);
    }
    let request: Request = record(json).ok_or(INVALID)?;
    let raw = request.input.get();
    match request.kind {
        Kind::Display => {
            let input: Attribution = record(raw).ok_or(INVALID)?;
            serde_json::to_string(&input.view()).map_err(|_| INVALID)
        }
        Kind::Edit => edit::preview(raw),
    }
}
