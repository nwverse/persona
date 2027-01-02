//! The fixed-size pixel scroll codec. Stream framing, gestures and delivery belong to the host.

#![forbid(unsafe_code)]

use crate::projection_input::Record;
use serde::{Deserialize, Serialize};
use std::fmt::Write;

const SIZE: usize = 16;
const TYPE: u8 = 200;
const VERSION: u8 = 1;

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
#[repr(u8)]
pub enum ScrollKind {
    Hello = 0,
    Scroll = 1,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
#[repr(u8)]
pub enum ScrollPhase {
    None = 0,
    Began = 1,
    Changed = 2,
    Ended = 4,
    Cancelled = 8,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
#[repr(u8)]
pub enum Momentum {
    None = 0,
    Begin = 1,
    Continue = 2,
    End = 3,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Refusal {
    Length,
    Type,
    Version,
    Kind,
    Phase,
    Momentum,
    Delta,
}

#[derive(Clone, Copy, Debug, PartialEq)]
pub struct PixelScroll {
    pub kind: ScrollKind,
    pub phase: ScrollPhase,
    pub momentum: Momentum,
    pub dy: f32,
    pub dx: f32,
}

impl PixelScroll {
    fn checked(kind: u8, phase: u8, momentum: u8, dy: f32, dx: f32) -> Result<Self, Refusal> {
        let kind = match kind {
            0 => ScrollKind::Hello,
            1 => ScrollKind::Scroll,
            _ => return Err(Refusal::Kind),
        };
        let phase = match phase {
            0 => ScrollPhase::None,
            1 => ScrollPhase::Began,
            2 => ScrollPhase::Changed,
            4 => ScrollPhase::Ended,
            8 => ScrollPhase::Cancelled,
            _ => return Err(Refusal::Phase),
        };
        let momentum = match momentum {
            0 => Momentum::None,
            1 => Momentum::Begin,
            2 => Momentum::Continue,
            3 => Momentum::End,
            _ => return Err(Refusal::Momentum),
        };
        Self {
            kind,
            phase,
            momentum,
            dy,
            dx,
        }
        .finite()
    }

    fn finite(self) -> Result<Self, Refusal> {
        (self.dy.is_finite() && self.dx.is_finite())
            .then_some(self)
            .ok_or(Refusal::Delta)
    }

    /// Check in node order. The reserved bytes have no meaning and are never copied into a new record.
    pub fn decode(bytes: &[u8]) -> Result<Self, Refusal> {
        let b: &[u8; SIZE] = bytes.try_into().map_err(|_| Refusal::Length)?;
        if b[0] != TYPE {
            return Err(Refusal::Type);
        }
        if b[1] != VERSION {
            return Err(Refusal::Version);
        }
        let dy = f32::from_be_bytes([b[8], b[9], b[10], b[11]]);
        let dx = f32::from_be_bytes([b[12], b[13], b[14], b[15]]);
        Self::checked(b[2], b[3], b[4], dy, dx)
    }

    pub fn encode(self) -> Result<[u8; SIZE], Refusal> {
        self.finite()?;
        let mut bytes = [0; SIZE];
        bytes[..5].copy_from_slice(&[TYPE, VERSION, self.kind as u8, self.phase as u8, self.momentum as u8]);
        bytes[8..12].copy_from_slice(&self.dy.to_be_bytes());
        bytes[12..].copy_from_slice(&self.dx.to_be_bytes());
        Ok(bytes)
    }
}

#[derive(Deserialize)]
#[serde(tag = "operation", rename_all = "lowercase", deny_unknown_fields)]
enum Request {
    Decode {
        hex: String,
    },
    Encode {
        kind: u8,
        phase: u8,
        momentum: u8,
        dy: f32,
        dx: f32,
    },
}

fn canonical(record: PixelScroll) -> Result<String, Refusal> {
    let mut hex = String::with_capacity(SIZE * 2);
    for b in record.encode()? {
        write!(hex, "{b:02x}").expect("writing to a String");
    }
    Ok(hex)
}

/// A bad record is a successful diagnostic. An invalid request (including malformed hex) fails the bridge.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "screen_input: invalid request";
    let request: Record<Request> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let result = match *request {
        Request::Decode { ref hex } => {
            if !hex.len().is_multiple_of(2) || !hex.bytes().all(|b| b.is_ascii_hexdigit()) {
                return Err(INVALID);
            }
            if hex.len() != 2 * SIZE {
                Err(Refusal::Length)
            } else {
                let mut bytes = [0; SIZE];
                for (i, byte) in bytes.iter_mut().enumerate() {
                    *byte = u8::from_str_radix(&hex[2 * i..2 * i + 2], 16).map_err(|_| INVALID)?;
                }
                PixelScroll::decode(&bytes).and_then(|r| {
                    Ok(
                        serde_json::json!({"kind":r.kind as u8, "phase":r.phase as u8, "momentum":r.momentum as u8,
                        "dy":r.dy, "dx":r.dx, "hex":canonical(r)?}),
                    )
                })
            }
        }
        Request::Encode {
            kind,
            phase,
            momentum,
            dy,
            dx,
        } => PixelScroll::checked(kind, phase, momentum, dy, dx)
            .and_then(canonical)
            .map(serde_json::Value::String),
    };
    Ok(result
        .unwrap_or_else(|error| serde_json::json!({"error":error}))
        .to_string())
}
