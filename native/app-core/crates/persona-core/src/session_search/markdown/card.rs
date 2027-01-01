//! Match the wire's AssistantCardText instead of making arbitrary JSON searchable. A clipped
//! last answer can still have a complete top-level fallback before the cut.

use std::fmt;

use comrak::nodes::NodeCodeBlock;
use serde::de::{Deserializer, MapAccess, Visitor};
use serde_json::value::RawValue;

const MAX_BYTES: usize = 64 << 10;
// i18n-ignore: verbatim search data from sdk/go/wire.AssistantViewFallback, never a UI string.
const UNREADABLE: &str = "〔卡片〕";

pub(super) fn label(block: &NodeCodeBlock) -> Option<String> {
    let language = block.info.split_whitespace().next().unwrap_or("");
    let legacy = language.eq_ignore_ascii_case("persona-card");
    if !legacy && !language.eq_ignore_ascii_case("persona-view") {
        return None;
    }
    let raw = block.literal.as_bytes();
    let mut fields = Fields::default();
    let mut decoder = serde_json::Deserializer::from_slice(&raw[..raw.len().min(MAX_BYTES)]);
    let complete = decoder.deserialize_map(&mut fields).is_ok() && decoder.end().is_ok() && raw.len() <= MAX_BYTES;
    if legacy
        && complete
        && let Some(title) = fields.title
    {
        return Some(title);
    }
    let text = if complete {
        fields.fallback
    } else {
        fields.first_fallback
    };
    Some(text.as_deref().unwrap_or(UNREADABLE).chars().take(2_000).collect())
}

#[derive(Default)]
struct Fields {
    title: Option<String>,
    fallback: Option<String>,
    first_fallback: Option<String>,
}

impl<'de> Visitor<'de> for &mut Fields {
    type Value = ();

    fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("a card object")
    }

    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<(), A::Error> {
        while let Some((key, value)) = map.next_entry::<String, &RawValue>()? {
            let text = || {
                serde_json::from_str::<String>(value.get())
                    .ok()
                    .filter(|s| !s.trim().is_empty())
            };
            match key.as_str() {
                "title" => self.title = text(),
                "fallback" => {
                    self.fallback = text();
                    if self.first_fallback.is_none() {
                        self.first_fallback.clone_from(&self.fallback);
                    }
                }
                _ => (),
            }
        }
        Ok(())
    }
}
