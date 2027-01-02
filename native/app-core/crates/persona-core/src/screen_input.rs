//! The fixed-size pixel scroll codec. Stream framing, gestures and delivery belong to the host.

#![forbid(unsafe_code)]

use crate::projection_input::Record;
use serde::{Deserialize, Serialize};
use std::borrow::Cow;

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
enum Request<'a> {
    Decode {
        #[serde(borrow)]
        hex: Cow<'a, str>,
    },
    Encode {
        kind: u8,
        phase: u8,
        momentum: u8,
        dy: f32,
        dx: f32,
    },
}

fn canonical(record: PixelScroll) -> Result<[u8; SIZE * 2], Refusal> {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut hex = [0; SIZE * 2];
    for (pair, byte) in hex.as_chunks_mut::<2>().0.iter_mut().zip(record.encode()?) {
        pair[0] = HEX[usize::from(byte >> 4)];
        pair[1] = HEX[usize::from(byte & 15)];
    }
    Ok(hex)
}

// Preserve the sorted field order and the exact f32-to-f64 widening of the JSON value reader.
#[derive(Serialize)]
struct Decoded<'a> {
    dx: f64,
    dy: f64,
    hex: &'a str,
    kind: u8,
    momentum: u8,
    phase: u8,
}

#[derive(Serialize)]
struct Diagnostic {
    error: Refusal,
}

/// A bad record is a successful diagnostic. An invalid request (including malformed hex) fails the bridge.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "screen_input: invalid request";
    let request: Record<Request> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let result = match *request {
        Request::Decode { ref hex } => {
            if hex.len() != 2 * SIZE {
                if !hex.len().is_multiple_of(2) || !hex.bytes().all(|b| b.is_ascii_hexdigit()) {
                    return Err(INVALID);
                }
                Err(Refusal::Length)
            } else {
                let mut bytes = [0; SIZE];
                for (byte, pair) in bytes.iter_mut().zip(hex.as_bytes().as_chunks::<2>().0) {
                    let digit = |b: u8| (b as char).to_digit(16).map(|d| d as u8).ok_or(INVALID);
                    *byte = digit(pair[0])? << 4 | digit(pair[1])?;
                }
                PixelScroll::decode(&bytes)
            }
        }
        Request::Encode {
            kind,
            phase,
            momentum,
            dy,
            dx,
        } => PixelScroll::checked(kind, phase, momentum, dy, dx),
    };
    let (r, hex) = match result.and_then(|r| Ok((r, canonical(r)?))) {
        Ok(pair) => pair,
        Err(error) => return serde_json::to_string(&Diagnostic { error }).map_err(|_| INVALID),
    };
    let hex = std::str::from_utf8(&hex).map_err(|_| INVALID)?;
    if matches!(*request, Request::Encode { .. }) {
        return serde_json::to_string(hex).map_err(|_| INVALID);
    }
    serde_json::to_string(&Decoded {
        dx: f64::from(r.dx),
        dy: f64::from(r.dy),
        hex,
        kind: r.kind as u8,
        momentum: r.momentum as u8,
        phase: r.phase as u8,
    })
    .map_err(|_| INVALID)
}
