//! Serde's derived struct decoder also accepts positional arrays. A projection record must be
//! a JSON object, including when the array would have exactly the right number of fields.

use std::{fmt, marker::PhantomData, ops::Deref};

use serde::de::{MapAccess, Visitor, value::MapAccessDeserializer};
use serde::{Deserialize, Deserializer};

use crate::ids_wire::{MachineID, SessionID};

/// A snapshot key. Session IDs are opaque and can contain slashes; only the machine separates the pair.
#[derive(Debug, Deserialize, Eq, Hash, Ord, PartialEq, PartialOrd)]
pub(super) struct SessionKey {
    pub machine_id: MachineID,
    pub session_id: SessionID,
}

impl SessionKey {
    pub(super) fn valid(&self) -> bool {
        !self.machine_id.as_str().trim().is_empty()
            && !self.machine_id.as_str().contains('/')
            && !self.session_id.as_str().trim().is_empty()
    }
}

/// Match Go's encoding/json escaping for exact wire metadata and session identity comparisons.
#[cfg(any(feature = "chat-search", feature = "session-search"))]
pub(crate) fn escape_json(json: String) -> String {
    if !json.contains(['<', '>', '&', '\u{2028}', '\u{2029}']) {
        return json;
    }
    json.replace('<', "\\u003c")
        .replace('>', "\\u003e")
        .replace('&', "\\u0026")
        .replace('\u{2028}', "\\u2028")
        .replace('\u{2029}', "\\u2029")
}

/// Parse the wire instant once, before either filtering or sorting a snapshot.
#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd)]
#[serde(try_from = "String")]
pub(super) struct Time(pub i128);

impl TryFrom<String> for Time {
    type Error = &'static str;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        crate::state::utc_timestamp(&value)
            .map(Self)
            .ok_or("invalid RFC 3339 timestamp")
    }
}

#[derive(Debug)]
pub(super) struct Record<T>(T);

impl<T> Deref for Record<T> {
    type Target = T;

    fn deref(&self) -> &T {
        &self.0
    }
}

impl<'de, T: Deserialize<'de>> Deserialize<'de> for Record<T> {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        struct Fields<T>(PhantomData<T>);

        impl<'de, T: Deserialize<'de>> Visitor<'de> for Fields<T> {
            type Value = Record<T>;

            fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
                f.write_str("a projection object")
            }

            fn visit_map<A: MapAccess<'de>>(self, map: A) -> Result<Self::Value, A::Error> {
                T::deserialize(MapAccessDeserializer::new(map)).map(Record)
            }
        }

        deserializer.deserialize_map(Fields(PhantomData))
    }
}
