//! Preserve literal keys (including serde_json's raw-value marker) and parse each number
//! as a Swift Double. Enabling `float_roundtrip` would change every transport decoder in
//! the library. Raw slices keep this precision choice local to the display projection.

use std::collections::BTreeSet;
use std::fmt;

use serde::de::{Error, MapAccess, Visitor};
use serde::{Deserialize, Deserializer};
use serde_json::{Map, Number, Value, value::RawValue};
use unicode_normalization::UnicodeNormalization;

pub(super) fn decode<'de, D: Deserializer<'de>>(d: D) -> Result<Value, D::Error> {
    let raw = Box::<RawValue>::deserialize(d)?;
    parse(raw.get(), 0).map_err(D::Error::custom)
}

fn parse(raw: &str, depth: usize) -> Result<Value, &'static str> {
    // Each RawValue starts its own deserializer. Carry the nesting limit across those calls.
    if depth >= 128 {
        return Err("tool input nested too deeply");
    }
    match raw.as_bytes().first() {
        Some(b'{') => serde_json::Deserializer::from_str(raw)
            .deserialize_map(Object(depth + 1))
            .map_err(|_| "invalid tool object"),
        Some(b'[') => {
            let items: Vec<&RawValue> = serde_json::from_str(raw).map_err(|_| "invalid tool array")?;
            items
                .into_iter()
                .map(|v| parse(v.get(), depth + 1))
                .collect::<Result<_, _>>()
                .map(Value::Array)
        }
        Some(b'-' | b'0'..=b'9') => {
            let n = raw.parse::<f64>().map_err(|_| "invalid number")?;
            if n == 0.0
                && raw
                    .split(['e', 'E'])
                    .next()
                    .is_some_and(|m| m.bytes().any(|b| matches!(b, b'1'..=b'9')))
            {
                return Err("number underflows Double");
            }
            Number::from_f64(n).map(Value::Number).ok_or("non-finite number")
        }
        _ => serde_json::from_str(raw).map_err(|_| "invalid scalar"),
    }
}

struct Object(usize);

impl<'de> Visitor<'de> for Object {
    type Value = Value;

    fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("a tool object")
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Value, A::Error> {
        let mut fields = Map::new();
        let mut normalized = BTreeSet::new();
        while let Some((key, raw)) = map.next_entry::<String, &RawValue>()? {
            // JSONDecoder keeps the first occurrence, including canonically equivalent spellings.
            if normalized.insert(key.nfc().collect::<String>()) {
                fields.insert(key, parse(raw.get(), self.0).map_err(A::Error::custom)?);
            }
        }
        Ok(Value::Object(fields))
    }
}
