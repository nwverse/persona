//! Raw tool result helpers shared by offline transcript replays.

use serde::de::{Deserializer, MapAccess, Visitor};
use serde_json::value::RawValue;

// StripToolResultTimestampHeaders matches a spelling, not a date: lowercase t/z are not wrappers.
pub(crate) fn body(raw: &str) -> &str {
    if !raw.starts_with("Created At: ") {
        return raw;
    }
    let header = pattern!(concat!(
        r"^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\n",
        r"Completed At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+"
    ));
    let Some(pair) = header.find(raw) else { return raw };
    let rest = &raw[pair.end()..];
    rest.strip_prefix("Output:\n")
        .or_else(|| rest.strip_prefix("Output:\r\n"))
        .unwrap_or(rest)
}

// Keep the original tokens: a nested object must never decode as a boolean through serde_json's
// private RawValue marker. Opaque metadata (even numbers outside f64) needs no conversion.
pub(crate) fn fields<'de>(text: &'de str, read: impl FnMut(&'de RawValue, &'de RawValue) -> Option<()>) -> bool {
    struct Read<F>(F);
    impl<'de, F: FnMut(&'de RawValue, &'de RawValue) -> Option<()>> Visitor<'de> for Read<F> {
        type Value = bool;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("a receipt object")
        }

        fn visit_map<A: MapAccess<'de>>(mut self, mut map: A) -> Result<bool, A::Error> {
            while let Some((key, value)) = map.next_entry::<&RawValue, &RawValue>()? {
                if (self.0)(key, value).is_none() {
                    return Ok(false);
                }
            }
            Ok(true)
        }
    }
    let mut decoder = serde_json::Deserializer::from_str(text);
    decoder.deserialize_map(Read(read)).unwrap_or(false) && decoder.end().is_ok()
}
