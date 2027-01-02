//! One helper or client message. Parameter sets and samples are opaque bytes;
//! the replay neither negotiates a codec nor interprets a video bitstream.

use crate::frame_replay::{self, ExtraFields, Octets, Reader, Wire};
use crate::projection_input::{Record, Text, record};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;

pub const MAX_BYTES: usize = frame_replay::envelope_limit(VideoMessage::MAX_FRAME);

// Keep the wire spelling of finite measurements. Reading through serde_json's
// default f64 decoder can change the last bit of a scale or timing value.
#[derive(Serialize)]
#[serde(transparent)]
struct Measurement(Box<RawValue>);

impl<'de> Deserialize<'de> for Measurement {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let raw = Box::<RawValue>::deserialize(d)?;
        if !raw.get().parse::<f64>().is_ok_and(f64::is_finite) {
            return Err(serde::de::Error::custom("expected a finite number"));
        }
        Ok(Self(raw))
    }
}

// Decode only known fields and omit absent options when sending to older peers.
#[derive(Deserialize, Serialize)]
struct Greeting {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    version: i64,
    codec: String,
    display: i64,
    width: i64,
    height: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    rect: Option<Vec<i64>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    features: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    points: Option<Vec<i64>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pixels: Option<Vec<i64>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    encoder: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    fallback: Option<String>,
}

#[derive(Deserialize, Serialize)]
struct HeartbeatBody {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    last: i64,
}

#[derive(Deserialize, Serialize)]
struct PausedBody {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    reason: String,
}

#[derive(Deserialize, Serialize)]
struct ResumedBody {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
}

#[derive(Deserialize, Serialize)]
struct FrameTiming {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    kbps: i64,
    fps: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    capture_ms: Option<Measurement>,
    #[serde(skip_serializing_if = "Option::is_none")]
    encode_ms: Option<Measurement>,
    #[serde(skip_serializing_if = "Option::is_none")]
    network_ms: Option<Measurement>,
    #[serde(skip_serializing_if = "Option::is_none")]
    target_kbps: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    skipped: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    blocked_ms: Option<Measurement>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pending: Option<i64>,
}

#[derive(Deserialize, Serialize)]
struct EncodingBody {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    width: i64,
    height: i64,
    fps: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    scale: Option<Measurement>,
    min_kbps: i64,
    max_kbps: i64,
}

#[derive(Deserialize, Serialize)]
struct PathHint {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    kind: String,
    via: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    min_rtt_ms: Option<Measurement>,
}

#[derive(Deserialize, Serialize)]
struct StartBody {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    max_size: i64,
    fps: i64,
    max_kbps: i64,
    codecs: Vec<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    display: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    scale: Option<Measurement>,
    #[serde(skip_serializing_if = "Option::is_none")]
    min_kbps: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    target_kbps: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    path: Option<Record<PathHint>>,
}

#[derive(Deserialize, Serialize)]
struct UpdateBody {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    #[serde(skip_serializing_if = "Option::is_none")]
    display: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    max_size: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    fps: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    max_kbps: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    codecs: Option<Vec<String>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    paused: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    scale: Option<Measurement>,
    #[serde(skip_serializing_if = "Option::is_none")]
    min_kbps: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    target_kbps: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    path: Option<Record<PathHint>>,
}

#[derive(Deserialize, Serialize)]
#[serde(tag = "type", rename_all = "snake_case", deny_unknown_fields)]
enum VideoMessage<'a> {
    Hello(Greeting),
    Format {
        parameter_sets_hex: Vec<Octets<'a>>,
    },
    Frame {
        number: u32,
        capture_micros: u64,
        flags: u8,
        sample_hex: Octets<'a>,
    },
    Heartbeat(HeartbeatBody),
    Paused(PausedBody),
    Resumed(ResumedBody),
    Timing(FrameTiming),
    Encoding(EncodingBody),
    Start(StartBody),
    Report {
        last_frame: u32,
        capture_micros: u64,
        arrival_micros: u64,
        bytes_since_last: u32,
        flags: u8,
    },
    Keyframe {},
    Update(UpdateBody),
    Unknown {
        code: u8,
        body_hex: Octets<'a>,
    },
}

impl<'a> Wire<'a> for VideoMessage<'a> {
    const MAX_FRAME: usize = 4 << 20;

    fn message(raw: &str) -> Option<Self> {
        // Internally tagged enums buffer fields before decoding the variant,
        // which would round measurements before we have a chance to read them.
        #[derive(Deserialize)]
        struct Tag<'a> {
            #[serde(borrow, rename = "type")]
            kind: Text<'a>,
        }
        // Read JSON variants from the original object. Its outer tag is the
        // only field that is not part of the wire body. Nested paths have no tag.
        let only_tag = |extra: &ExtraFields| extra.len() == 1 && extra.contains_key("type");
        let valid_path = |path: &Option<Record<PathHint>>| path.as_ref().is_none_or(|p| p.extra.is_empty());
        match record::<Tag<'_>>(raw)?.kind.0.as_ref() {
            "hello" => record::<Greeting>(raw).filter(|m| only_tag(&m.extra)).map(Self::Hello),
            "heartbeat" => record::<HeartbeatBody>(raw)
                .filter(|m| only_tag(&m.extra))
                .map(Self::Heartbeat),
            "paused" => record::<PausedBody>(raw)
                .filter(|m| only_tag(&m.extra))
                .map(Self::Paused),
            "resumed" => record::<ResumedBody>(raw)
                .filter(|m| only_tag(&m.extra))
                .map(Self::Resumed),
            "timing" => record::<FrameTiming>(raw)
                .filter(|m| only_tag(&m.extra))
                .map(Self::Timing),
            "encoding" => record::<EncodingBody>(raw)
                .filter(|m| only_tag(&m.extra))
                .map(Self::Encoding),
            "start" => record::<StartBody>(raw)
                .filter(|m| only_tag(&m.extra) && valid_path(&m.path))
                .map(Self::Start),
            "update" => record::<UpdateBody>(raw)
                .filter(|m| only_tag(&m.extra) && valid_path(&m.path))
                .map(Self::Update),
            _ => record(raw),
        }
    }

    fn read(code: u8, body: &mut Reader<'a>) -> Option<Self> {
        Some(match code {
            1 => Self::Hello(body.object()?),
            2 => {
                let count = body.byte()?;
                let mut parameter_sets_hex = Vec::with_capacity(count.into());
                for _ in 0..count {
                    parameter_sets_hex.push(body.short_blob()?);
                }
                Self::Format { parameter_sets_hex }
            }
            3 => Self::Frame {
                number: body.u32()?,
                capture_micros: body.u64()?,
                flags: body.byte()?,
                sample_hex: body.rest(),
            },
            4 => Self::Heartbeat(body.object()?),
            5 => Self::Paused(body.object()?),
            6 => Self::Resumed(body.object()?),
            7 => Self::Timing(body.object()?),
            8 => Self::Encoding(body.object()?),
            16 => Self::Start(body.object()?),
            17 => Self::Report {
                last_frame: body.u32()?,
                capture_micros: body.u64()?,
                arrival_micros: body.u64()?,
                bytes_since_last: body.u32()?,
                flags: body.byte()?,
            },
            18 => Self::Keyframe {},
            19 => Self::Update(body.object()?),
            _ => Self::Unknown {
                code,
                body_hex: body.rest(),
            },
        })
    }

    fn output_capacity(&self) -> usize {
        match self {
            Self::Frame { sample_hex, .. } => 112 + 2 * sample_hex.0.len(),
            Self::Unknown { body_hex, .. } => 48 + 2 * body_hex.0.len(),
            Self::Format { parameter_sets_hex } => {
                40 + parameter_sets_hex.iter().map(|set| 3 + 2 * set.0.len()).sum::<usize>()
            }
            _ => 128,
        }
    }

    fn write(&self, out: &mut Vec<u8>) -> Option<u8> {
        fn json(out: &mut Vec<u8>, code: u8, body: &impl Serialize) -> Option<u8> {
            serde_json::to_writer(out, body).ok()?;
            Some(code)
        }
        match self {
            Self::Hello(body) => json(out, 1, body),
            Self::Format { parameter_sets_hex } => {
                out.push(u8::try_from(parameter_sets_hex.len()).ok()?);
                for set in parameter_sets_hex {
                    out.extend(u16::try_from(set.0.len()).ok()?.to_be_bytes());
                    out.extend_from_slice(&set.0);
                }
                Some(2)
            }
            Self::Frame {
                number,
                capture_micros,
                flags,
                sample_hex,
            } => {
                out.extend(number.to_be_bytes());
                out.extend(capture_micros.to_be_bytes());
                out.push(*flags);
                out.extend_from_slice(&sample_hex.0);
                Some(3)
            }
            Self::Heartbeat(body) => json(out, 4, body),
            Self::Paused(body) => json(out, 5, body),
            Self::Resumed(body) => json(out, 6, body),
            Self::Timing(body) => json(out, 7, body),
            Self::Encoding(body) => json(out, 8, body),
            Self::Start(body) => json(out, 16, body),
            Self::Report {
                last_frame,
                capture_micros,
                arrival_micros,
                bytes_since_last,
                flags,
            } => {
                out.extend(last_frame.to_be_bytes());
                out.extend(capture_micros.to_be_bytes());
                out.extend(arrival_micros.to_be_bytes());
                out.extend(bytes_since_last.to_be_bytes());
                out.push(*flags);
                Some(17)
            }
            Self::Keyframe {} => Some(18),
            Self::Update(body) => json(out, 19, body),
            Self::Unknown {
                code: 1..=8 | 16..=19, ..
            } => None,
            Self::Unknown { code, body_hex } => {
                out.extend_from_slice(&body_hex.0);
                Some(*code)
            }
        }
    }
}

/// `{frame_hex}` decodes one complete frame; `{encode: message}` builds one.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    frame_replay::Operation::parse(json, MAX_BYTES)
        .and_then(|op| op.project::<VideoMessage>())
        .ok_or("screen_video: invalid message")
}
