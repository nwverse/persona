//! Received messages in one direction of an already negotiated persona-port-halfclose.1 stream.
//! The host supplies complete messages, not WebSocket fragments or transport EOFs.

use crate::projection_input::{Record, replay_request, word};
use serde::{Deserialize, Serialize};

pub const CONTROL_MAX_BYTES: usize = 256;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Control {
    t: String,
}

/// Check bytes before decoding. A map or a Value would silently collapse duplicate keys;
/// a bare derived struct would also accept the positional array ["eof"].
pub fn is_write_eof(payload: &[u8]) -> bool {
    payload.len() <= CONTROL_MAX_BYTES
        && serde_json::from_slice::<Record<Control>>(payload).is_ok_and(|frame| frame.t == "eof")
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Operation {
    Control,
    Sequence,
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Kind {
    Binary,
    Text,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Frame {
    #[serde(deserialize_with = "word")]
    kind: Kind,
    payload: String,
}

#[derive(Default, Serialize)]
struct Received {
    abort: bool,
    eof_delivered: bool,
    data: String,
}

fn receive(frames: &[Record<Frame>]) -> Received {
    let mut received = Received::default();
    for frame in frames {
        match frame.kind {
            Kind::Binary if !received.eof_delivered => received.data.push_str(&frame.payload),
            Kind::Text if !received.eof_delivered && is_write_eof(frame.payload.as_bytes()) => {
                received.eof_delivered = true;
            }
            // Every frame after EOF is a violation, even an empty binary message. Keep only
            // data already forwarded and the single write-EOF already delivered.
            _ => {
                received.abort = true;
                break;
            }
        }
    }
    received
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "port_halfclose: invalid input";
    let (operation, input) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Control => {
            let text: String = serde_json::from_str(input).map_err(|_| INVALID)?;
            Ok(serde_json::json!({"valid": is_write_eof(text.as_bytes())}).to_string())
        }
        Operation::Sequence => {
            let frames: Vec<Record<Frame>> = serde_json::from_str(input).map_err(|_| INVALID)?;
            serde_json::to_string(&receive(&frames)).map_err(|_| INVALID)
        }
    }
}
