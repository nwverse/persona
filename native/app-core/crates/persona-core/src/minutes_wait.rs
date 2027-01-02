//! Read-only pending-result progress. Replay publication and display separately: a client must
//! never infer that a pass started from a retained end time or an earlier progress value.

#![forbid(unsafe_code)]

use crate::projection_input::{Record, word};
use serde::de::{DeserializeOwned, Error};
use serde::{Deserialize, Deserializer, Serialize, Serializer};
use serde_json::value::RawValue;

const INVALID: &str = "minutes_wait: invalid input";

#[derive(Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum MinutesState {
    Pending,
    Ready,
    Failed,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Default, Deserialize, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Mode {
    #[serde(rename = "")]
    Undecided,
    Device,
    // Only the retained {hub} shorthand implies this mode. A partial client view never does.
    #[default]
    Hub,
    #[serde(untagged)]
    Unknown(String),
}

#[derive(Clone, Default, Deserialize, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Phase {
    #[default]
    #[serde(rename = "")]
    Unspecified,
    Live,
    Finishing,
    Final,
    Failed,
    // The hub passes newer nonempty states through. Only Finishing can publish progress.
    #[serde(untagged)]
    Unknown(String),
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request<'a> {
    hub: Option<Record<Retained>>,
    #[serde(borrow)]
    transcription: Option<&'a RawValue>,
    #[serde(default, deserialize_with = "hint")]
    minutes_state: Option<MinutesState>,
    has_minutes: Option<bool>,
}

#[derive(Deserialize)]
struct Retained {
    #[serde(default, deserialize_with = "word")]
    mode: Mode,
    #[serde(default, deserialize_with = "word")]
    state: Phase,
    #[serde(default)]
    pass_started: bool,
    #[serde(default, deserialize_with = "retained_seconds")]
    final_done: f64,
    #[serde(default, deserialize_with = "retained_seconds")]
    end: f64,
}

// The retained numbers are typed, unlike the optional hints on the client. Use the same
// binary64 conversion in both places: 119.99999999999999 must not round up to 120 seconds.
fn retained_seconds<'de, D: Deserializer<'de>>(d: D) -> Result<f64, D::Error> {
    seconds(d)?.ok_or_else(|| D::Error::custom("expected finite seconds"))
}

// Like the display readers' strict string comparison, a non-string cannot match a known state.
fn hint<'de, D: Deserializer<'de>, T: DeserializeOwned>(d: D) -> Result<Option<T>, D::Error> {
    let raw = <&RawValue>::deserialize(d)?.get();
    if !raw.starts_with('"') {
        return Ok(None);
    }
    // RawValue already validated the complete string. Decode escapes (including surrogate
    // pairs) through serde_json, but do not tokenize ordinary tags a second time.
    if raw.as_bytes().contains(&b'\\') {
        serde_json::from_str(raw).map(Some).map_err(D::Error::custom)
    } else {
        T::deserialize(serde::de::value::BorrowedStrDeserializer::new(&raw[1..raw.len() - 1])).map(Some)
    }
}

// Numeric strings, booleans and non-finite seconds are absent hints, not a failed snapshot.
fn seconds<'de, D: Deserializer<'de>>(d: D) -> Result<Option<f64>, D::Error> {
    Ok(<&RawValue>::deserialize(d)?
        .get()
        .parse::<f64>()
        .ok()
        .filter(|n| n.is_finite()))
}

#[derive(Deserialize, Serialize)]
struct Transcription {
    #[serde(default, deserialize_with = "hint")]
    mode: Option<Mode>,
    #[serde(default, deserialize_with = "hint", skip_serializing_if = "Option::is_none")]
    state: Option<Phase>,
    #[serde(default, deserialize_with = "seconds", skip_serializing_if = "Option::is_none")]
    final_done: Option<f64>,
    #[serde(default, deserialize_with = "seconds", skip_serializing_if = "Option::is_none")]
    end: Option<f64>,
}

impl Retained {
    // Only the four fields involved in the wait line, as in the hub fixture reader.
    fn published(&self) -> Option<Transcription> {
        if self.mode == Mode::Undecided {
            return None;
        }
        let hub = self.mode == Mode::Hub;
        let show = hub && self.state == Phase::Finishing && self.pass_started && self.end > 0.0;
        Some(Transcription {
            mode: Some(self.mode.clone()),
            state: hub.then(|| match &self.state {
                Phase::Unspecified => Phase::Live,
                state => state.clone(),
            }),
            final_done: show.then(|| self.final_done.clamp(0.0, self.end)),
            end: show.then_some(self.end),
        })
    }
}

#[derive(Serialize)]
#[serde(tag = "line", rename_all = "snake_case")]
enum Line {
    None,
    Writing,
    Checking {
        #[serde(flatten)]
        progress: Option<Progress>,
    },
}

#[derive(Serialize)]
struct Progress {
    done_minutes: WholeMinutes,
    total_minutes: WholeMinutes,
}

// Keep the integer JSON spelling at ordinary durations without saturating a larger finite
// display hint at the machine integer limit. The display readers use binary64 throughout.
struct WholeMinutes(f64);

impl Serialize for WholeMinutes {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        if self.0 < u64::MAX as f64 {
            serializer.serialize_u64(self.0 as u64)
        } else {
            serializer.serialize_f64(self.0)
        }
    }
}

impl Transcription {
    fn progress(&self) -> Option<Progress> {
        let (done, end) = (self.final_done?, self.end?);
        if done < 0.0 || end <= 0.0 {
            return None;
        }
        let total = (end / 60.0).round().max(1.0);
        Some(Progress {
            done_minutes: WholeMinutes((done / 60.0).floor().min(total)),
            total_minutes: WholeMinutes(total),
        })
    }
}

impl Request<'_> {
    fn line(&self, has_minutes: bool) -> Result<Line, &'static str> {
        if self.minutes_state != Some(MinutesState::Pending) || has_minutes {
            return Ok(Line::None);
        }
        let Some(raw) = self.transcription.filter(|raw| raw.get().starts_with('{')) else {
            return Ok(Line::Writing);
        };
        let tr: Record<Transcription> = serde_json::from_str(raw.get()).map_err(|_| INVALID)?;
        Ok(if tr.mode == Some(Mode::Hub) && tr.state == Some(Phase::Finishing) {
            Line::Checking {
                progress: tr.progress(),
            }
        } else {
            Line::Writing
        })
    }
}

/// `{hub}` returns the published progress fields. `{minutes_state?, has_minutes, transcription?}`
/// returns the line from the supplied view. Never mix the two sources.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let request: Record<Request<'_>> = serde_json::from_str(json).map_err(|_| INVALID)?;
    match (&request.hub, request.has_minutes) {
        (Some(hub), None) if request.transcription.is_none() && request.minutes_state.is_none() => {
            serde_json::to_string(&hub.published())
        }
        (None, Some(shown)) => serde_json::to_string(&request.line(shown)?),
        _ => return Err(INVALID),
    }
    .map_err(|_| "minutes_wait: invalid result")
}
