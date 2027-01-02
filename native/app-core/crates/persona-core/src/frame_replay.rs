//! One length-prefixed message at a time. No stream, session, or transport state.

use crate::projection_input::{Text, record};
use serde::{Deserialize, Deserializer, Serialize, Serializer, de::DeserializeOwned};
use serde_json::value::RawValue;

// Incoming messages may have future fields. Retain only their names so the
// local encoder can reject typos without a second list of allowed fields.
pub(super) type ExtraFields = std::collections::BTreeMap<String, serde::de::IgnoredAny>;

/// Hex is a property of the host JSON envelope, never of a binary field on the wire.
pub(super) struct Octets(pub Vec<u8>);

impl Serialize for Octets {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        const HEX: &[u8] = b"0123456789abcdef";
        let mut s = String::with_capacity(2 * self.0.len());
        for &byte in &self.0 {
            s.push(char::from(HEX[usize::from(byte >> 4)]));
            s.push(char::from(HEX[usize::from(byte & 15)]));
        }
        serializer.serialize_str(&s)
    }
}

impl<'de> Deserialize<'de> for Octets {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let Text(text) = Text::deserialize(d)?;
        let (pairs, rest) = text.as_bytes().as_chunks::<2>();
        let digit = |n| {
            char::from(n)
                .to_digit(16)
                .ok_or_else(|| serde::de::Error::custom("invalid hex"))
        };
        if !rest.is_empty() {
            return Err(serde::de::Error::custom("incomplete byte"));
        }
        let mut bytes = Vec::with_capacity(pairs.len());
        for &[hi, lo] in pairs {
            bytes.push(((digit(hi)? << 4) | digit(lo)?) as u8);
        }
        Ok(Self(bytes))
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

    pub fn short_blob(&mut self) -> Option<Octets> {
        let len = usize::from(u16::from_be_bytes(self.array()?));
        let (bytes, rest) = self.0.split_at_checked(len)?;
        self.0 = rest;
        Some(Octets(bytes.to_vec()))
    }

    pub fn rest(&mut self) -> Octets {
        Octets(std::mem::take(&mut self.0).to_vec())
    }

    pub fn object<T: Deserialize<'a>>(&mut self) -> Option<T> {
        record(std::str::from_utf8(std::mem::take(&mut self.0)).ok()?)
    }
}

pub(super) trait Wire: Serialize + DeserializeOwned {
    const MAX_FRAME: usize;
    fn message(raw: &str) -> Option<Self> {
        record(raw)
    }
    fn read(code: u8, body: &mut Reader<'_>) -> Option<Self>;
    /// Append the body after the reserved header and return the type byte.
    fn write(&self, frame: &mut Vec<u8>) -> Option<u8>;

    fn decode(frame: &[u8]) -> Option<Self> {
        let mut reader = Reader(frame);
        let length = reader.u32()? as usize;
        if !(1..=Self::MAX_FRAME).contains(&length) || length != reader.remaining() {
            return None;
        }
        let message = Self::read(reader.byte()?, &mut reader)?;
        (reader.remaining() == 0).then_some(message)
    }

    fn encode(&self) -> Option<Vec<u8>> {
        let mut frame = vec![0; 5];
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

#[derive(Deserialize, Serialize)]
#[serde(rename_all = "snake_case")]
enum Operation<'a> {
    FrameHex(Octets),
    Encode(#[serde(borrow)] &'a RawValue),
}

/// The JSON envelope has room for the hex frame or message, including field names
/// and up to 255 parameter-set separators. The wire limit is checked independently.
pub(super) const fn envelope_limit(max_frame: usize) -> usize {
    2 * max_frame + 4096
}

pub(super) fn project<M: Wire>(json: &str) -> Option<String> {
    if json.len() > envelope_limit(M::MAX_FRAME) {
        return None;
    }
    match serde_json::from_str(json).ok()? {
        Operation::FrameHex(frame) => serde_json::to_string(&M::decode(&frame.0)?).ok(),
        Operation::Encode(raw) => {
            let message = M::message(raw.get())?;
            serde_json::to_string(&Operation::FrameHex(Octets(message.encode()?))).ok()
        }
    }
}
