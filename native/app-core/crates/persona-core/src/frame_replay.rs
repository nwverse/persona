//! One length-prefixed message at a time. No stream, session, or transport state.

use crate::projection_input::{Text, record};
use serde::{Deserialize, Deserializer, Serialize, Serializer, de::DeserializeOwned};
use serde_json::value::RawValue;
use std::{borrow::Cow, fmt};

// Incoming messages may have future fields. Retain only their names so the
// local encoder can reject typos without a second list of allowed fields.
pub(super) type ExtraFields = std::collections::BTreeMap<String, serde::de::IgnoredAny>;

/// Hex is a property of the host JSON envelope, never of a binary field on the wire.
/// Reading a wire message borrows blobs from the decoded frame for the duration of serialization.
pub(super) struct Octets<'a>(pub Cow<'a, [u8]>);

const DIGITS: &[u8; 16] = b"0123456789abcdef";
const NIBBLE: [u8; 256] = {
    let mut table = [u8::MAX; 256];
    let mut i = 0;
    while i < DIGITS.len() {
        table[DIGITS[i] as usize] = i as u8;
        table[DIGITS[i].to_ascii_uppercase() as usize] = i as u8;
        i += 1;
    }
    table
};

fn hex(byte: u8) -> [u8; 2] {
    [DIGITS[usize::from(byte >> 4)], DIGITS[usize::from(byte & 15)]]
}

impl fmt::Display for Octets<'_> {
    fn fmt(&self, out: &mut fmt::Formatter<'_>) -> fmt::Result {
        // Feed serde_json bounded pieces of a single string, not a second payload-sized String.
        let mut buf = [0; 512];
        for chunk in self.0.chunks(buf.len() / 2) {
            for (&byte, pair) in chunk.iter().zip(buf.as_chunks_mut::<2>().0) {
                *pair = hex(byte);
            }
            out.write_str(std::str::from_utf8(&buf[..2 * chunk.len()]).map_err(|_| fmt::Error)?)?;
        }
        Ok(())
    }
}

impl Serialize for Octets<'_> {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.collect_str(self)
    }
}

impl<'de> Deserialize<'de> for Octets<'_> {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let Text(text) = Text::deserialize(d)?;
        let (pairs, rest) = text.as_bytes().as_chunks::<2>();
        if !rest.is_empty() {
            return Err(serde::de::Error::custom("incomplete byte"));
        }
        let mut bytes = Vec::with_capacity(pairs.len());
        for &[hi, lo] in pairs {
            let (hi, lo) = (NIBBLE[hi as usize], NIBBLE[lo as usize]);
            if hi | lo == u8::MAX {
                return Err(serde::de::Error::custom("invalid hex"));
            }
            bytes.push((hi << 4) | lo);
        }
        Ok(Self(Cow::Owned(bytes)))
    }
}

pub(super) struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn array<const N: usize>(&mut self) -> Option<[u8; N]> {
        let (bytes, rest) = self.0.split_first_chunk()?;
        self.0 = rest;
        Some(*bytes)
    }

    pub fn byte(&mut self) -> Option<u8> {
        Some(self.array::<1>()?[0])
    }

    pub fn u32(&mut self) -> Option<u32> {
        Some(u32::from_be_bytes(self.array()?))
    }

    pub fn u64(&mut self) -> Option<u64> {
        Some(u64::from_be_bytes(self.array()?))
    }

    pub fn remaining(&self) -> usize {
        self.0.len()
    }

    pub fn short_blob(&mut self) -> Option<Octets<'a>> {
        let len = usize::from(u16::from_be_bytes(self.array()?));
        let (bytes, rest) = self.0.split_at_checked(len)?;
        self.0 = rest;
        Some(Octets(Cow::Borrowed(bytes)))
    }

    pub fn rest(&mut self) -> Octets<'a> {
        Octets(Cow::Borrowed(std::mem::take(&mut self.0)))
    }

    pub fn object<T: Deserialize<'a>>(&mut self) -> Option<T> {
        record(std::str::from_utf8(std::mem::take(&mut self.0)).ok()?)
    }
}

pub(super) trait Wire<'a>: Serialize + DeserializeOwned {
    const MAX_FRAME: usize;
    fn message(raw: &str) -> Option<Self> {
        record(raw)
    }
    fn read(code: u8, body: &mut Reader<'a>) -> Option<Self>;
    /// Only size for payloads that are actually echoed. An opaque link body is not one.
    fn output_capacity(&self) -> usize;
    /// Append the body after the reserved header and return the type byte.
    fn write(&self, frame: &mut Vec<u8>) -> Option<u8>;

    fn decode(frame: &'a [u8]) -> Option<Self> {
        let mut reader = Reader(frame);
        let length = reader.u32()? as usize;
        if !(1..=Self::MAX_FRAME).contains(&length) || length != reader.remaining() {
            return None;
        }
        let message = Self::read(reader.byte()?, &mut reader)?;
        (reader.remaining() == 0).then_some(message)
    }

    fn encode(&self) -> Option<Vec<u8>> {
        // The header and all fixed-width control records fit in 32 bytes.
        let mut frame = Vec::with_capacity(32);
        frame.resize(5, 0);
        let code = self.write(&mut frame)?;
        let length = frame.len() - 4;
        if length > Self::MAX_FRAME {
            return None;
        }
        frame[..4].copy_from_slice(&u32::try_from(length).ok()?.to_be_bytes());
        frame[4] = code;
        Some(frame)
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum Operation<'a> {
    FrameHex(Octets<'static>),
    Encode(#[serde(borrow)] &'a RawValue),
}

/// The JSON envelope has room for the hex frame or message, including field names
/// and up to 255 parameter-set separators. The wire limit is checked independently.
pub(super) const fn envelope_limit(max_frame: usize) -> usize {
    2 * max_frame + 4096
}

impl<'a> Operation<'a> {
    pub fn parse(json: &'a str, limit: usize) -> Option<Self> {
        if json.len() > limit {
            return None;
        }
        serde_json::from_str(json).ok()
    }

    pub fn project<'frame, M: Wire<'frame>>(&'frame self) -> Option<String> {
        match self {
            Self::FrameHex(frame) => {
                let message = M::decode(&frame.0)?;
                let mut out = Vec::with_capacity(message.output_capacity());
                serde_json::to_writer(&mut out, &message).ok()?;
                String::from_utf8(out).ok()
            }
            Self::Encode(raw) => {
                let frame = M::message(raw.get())?.encode()?;
                // Only the fixed lowercase hex alphabet goes between these quotes.
                let mut out = Vec::with_capacity(16 + 2 * frame.len());
                out.extend_from_slice(br#"{"frame_hex":""#);
                for byte in frame {
                    out.extend(hex(byte));
                }
                out.extend_from_slice(br#""}"#);
                String::from_utf8(out).ok()
            }
        }
    }
}
