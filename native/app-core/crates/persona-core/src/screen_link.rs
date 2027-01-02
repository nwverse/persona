//! Replay the shared link framing vocabulary. Channels and route descriptions
//! are data only: this codec never chooses a route, attaches or sends anything.

use crate::frame_replay::{self, ExtraFields, Octets, Reader, Wire};
use crate::projection_input::{Record, record};
use serde::{Deserialize, Serialize};

pub const MAX_BYTES: usize = frame_replay::envelope_limit(LinkMessage::MAX_FRAME);

// Match the node's omitempty fields, including explicit zero values.
fn no_number(n: &Option<i64>) -> bool {
    n.is_none_or(|n| n == 0)
}

fn no_text(s: &Option<String>) -> bool {
    s.as_ref().is_none_or(String::is_empty)
}

#[derive(Deserialize, Serialize)]
struct RouteCandidate {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    kind: String,
    addr: String,
    #[serde(skip_serializing_if = "no_number")]
    prefix: Option<i64>,
}

#[derive(Deserialize, Serialize)]
struct LinkPaths {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    version: i64,
    token: String,
    #[serde(skip_serializing_if = "no_text")]
    cert: Option<String>,
    #[serde(skip_serializing_if = "no_number")]
    port: Option<i64>,
    candidates: Vec<Record<RouteCandidate>>,
    #[serde(skip_serializing_if = "no_text")]
    unavailable: Option<String>,
    #[serde(skip_serializing_if = "no_number")]
    udp: Option<i64>,
}

#[derive(Deserialize, Serialize)]
struct AttachBody {
    #[serde(flatten, skip_serializing)]
    extra: ExtraFields,
    token: String,
}

#[derive(Deserialize, Serialize)]
#[serde(tag = "type", rename_all = "snake_case", deny_unknown_fields)]
enum LinkMessage<'a> {
    Data {
        channel: u8,
        offset: u64,
        bytes_hex: Octets<'a>,
    },
    Ack {
        channel: u8,
        offset: u64,
    },
    Paths {
        paths: Record<LinkPaths>,
    },
    Attach(AttachBody),
    Attached {},
    Ping {
        value: u64,
    },
    Pong {
        value: u64,
        retransmitted: u32,
        sent: u32,
    },
    Use {
        entries: Vec<(u8, u64)>,
    },
    Resumed {
        entries: Vec<(u8, u64)>,
    },
    Close {
        channel: u8,
        offset: u64,
    },
    Reset {
        channel: u8,
        offset: u64,
    },
    CloseAck {
        channel: u8,
        offset: u64,
    },
    Unknown {
        code: u8,
        // The fixture projection only exposes the code. Preserve the opaque
        // payload in memory and require it explicitly on standalone encoding.
        #[serde(skip_serializing)]
        body_hex: Octets<'a>,
    },
}

// A use/resume record is ordered on the wire but indexes each nonzero channel
// at most once. Refuse ambiguous lists on both sides of the boundary.
fn valid_channels(entries: &[(u8, u64)]) -> bool {
    let mut seen = [false; 256];
    entries
        .iter()
        .all(|&(channel, _)| channel != 0 && !std::mem::replace(&mut seen[channel as usize], true))
}

fn append_offset(out: &mut Vec<u8>, channel: u8, offset: u64) {
    out.push(channel);
    out.extend(offset.to_be_bytes());
}

impl<'a> Wire<'a> for LinkMessage<'a> {
    const MAX_FRAME: usize = 1 << 20;

    fn message(raw: &str) -> Option<Self> {
        let message = record(raw)?;
        let valid = match &message {
            Self::Paths { paths } => paths.extra.is_empty() && paths.candidates.iter().all(|c| c.extra.is_empty()),
            Self::Attach(body) => body.extra.is_empty(),
            _ => true, // Binary variants deny unknown fields during deserialization.
        };
        valid.then_some(message)
    }

    fn read(code: u8, body: &mut Reader<'a>) -> Option<Self> {
        Some(match code {
            1 => Self::Data {
                channel: body.byte()?,
                offset: body.u64()?,
                bytes_hex: body.rest(),
            },
            2 => Self::Ack {
                channel: body.byte()?,
                offset: body.u64()?,
            },
            3 => Self::Paths { paths: body.object()? },
            4 => Self::Attach(body.object()?),
            5 => Self::Attached {},
            6 => Self::Ping { value: body.u64()? },
            7 => Self::Pong {
                value: body.u64()?,
                retransmitted: body.u32()?,
                sent: body.u32()?,
            },
            8 | 9 => {
                if !body.remaining().is_multiple_of(9) || body.remaining() / 9 > 255 {
                    return None;
                }
                let mut entries = Vec::with_capacity(body.remaining() / 9);
                while body.remaining() != 0 {
                    entries.push((body.byte()?, body.u64()?));
                }
                if !valid_channels(&entries) {
                    return None;
                }
                if code == 8 {
                    Self::Use { entries }
                } else {
                    Self::Resumed { entries }
                }
            }
            10 => Self::Close {
                channel: body.byte()?,
                offset: body.u64()?,
            },
            11 => Self::Reset {
                channel: body.byte()?,
                offset: body.u64()?,
            },
            14 => Self::CloseAck {
                channel: body.byte()?,
                offset: body.u64()?,
            },
            _ => Self::Unknown {
                code,
                body_hex: body.rest(),
            },
        })
    }

    fn output_capacity(&self) -> usize {
        match self {
            Self::Data { bytes_hex, .. } => 80 + 2 * bytes_hex.0.len(),
            Self::Use { entries } | Self::Resumed { entries } => 32 + 28 * entries.len(),
            Self::Paths { .. } => 256,
            _ => 96,
        }
    }

    fn write(&self, out: &mut Vec<u8>) -> Option<u8> {
        Some(match self {
            Self::Data {
                channel,
                offset,
                bytes_hex,
            } => {
                append_offset(out, *channel, *offset);
                out.extend_from_slice(&bytes_hex.0);
                1
            }
            Self::Ack { channel, offset } => {
                append_offset(out, *channel, *offset);
                2
            }
            Self::Paths { paths } => {
                serde_json::to_writer(out, paths).ok()?;
                3
            }
            Self::Attach(body) => {
                serde_json::to_writer(out, body).ok()?;
                4
            }
            Self::Attached {} => 5,
            Self::Ping { value } => {
                out.extend(value.to_be_bytes());
                6
            }
            Self::Pong {
                value,
                retransmitted,
                sent,
            } => {
                out.extend(value.to_be_bytes());
                out.extend(retransmitted.to_be_bytes());
                out.extend(sent.to_be_bytes());
                7
            }
            Self::Use { entries } | Self::Resumed { entries } => {
                if !valid_channels(entries) {
                    return None;
                }
                out.reserve(entries.len() * 9);
                for &(channel, offset) in entries {
                    append_offset(out, channel, offset);
                }
                if matches!(self, Self::Use { .. }) { 8 } else { 9 }
            }
            Self::Close { channel, offset } => {
                append_offset(out, *channel, *offset);
                10
            }
            Self::Reset { channel, offset } => {
                append_offset(out, *channel, *offset);
                11
            }
            Self::CloseAck { channel, offset } => {
                append_offset(out, *channel, *offset);
                14
            }
            Self::Unknown { code: 1..=11 | 14, .. } => return None,
            Self::Unknown { code, body_hex } => {
                out.extend_from_slice(&body_hex.0);
                *code
            }
        })
    }
}

/// `{frame_hex}` decodes one complete frame; `{encode: message}` builds one.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    frame_replay::Operation::parse(json, MAX_BYTES)
        .and_then(|op| op.project::<LinkMessage>())
        .ok_or("screen_link: invalid message")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn decoding_keeps_skipped_bytes_for_lossless_binary_reencoding() {
        for count in 0..=255u8 {
            let mut frame = (1 + u32::from(count)).to_be_bytes().to_vec();
            frame.push(200);
            frame.extend(0..count);
            let decoded = LinkMessage::decode(&frame).unwrap();
            assert_eq!(
                serde_json::to_string(&decoded).unwrap(),
                r#"{"type":"unknown","code":200}"#
            );
            assert_eq!(decoded.encode().unwrap(), frame);
        }
    }
}
