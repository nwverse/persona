//! Shared decoding for projection records and embedded hub metadata. Serde's derived struct decoder
//! also accepts positional arrays; projection records must be JSON objects.

use std::{fmt, marker::PhantomData, ops::Deref};

use serde::de::{MapAccess, Visitor, value::MapAccessDeserializer};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::Value;

/// Embedded messages use Go struct decoding, not the item's own wire decoder. Validate every
/// occurrence in wire order, including mixed-case keys. A map would discard a previous type
/// error or sort aliases. The last non-null scalar wins, and trailing data invalidates the record.
pub(super) fn embedded_fields(raw: &str, visit: impl FnMut(&str, &Value) -> Option<()>) -> Option<()> {
    struct Fields<F>(F);
    impl<'de, F: FnMut(&str, &Value) -> Option<()>> Visitor<'de> for Fields<F> {
        type Value = Option<()>;

        fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
            f.write_str("a message metadata object")
        }

        fn visit_map<M: MapAccess<'de>>(mut self, mut map: M) -> Result<Self::Value, M::Error> {
            while let Some((mut name, value)) = map.next_entry::<String, Value>()? {
                // Only long s and the Kelvin sign have non-ASCII simple folds to ASCII.
                if !name.is_ascii() {
                    name = name.replace('ſ', "s").replace('K', "k");
                }
                name.make_ascii_lowercase();
                if (self.0)(&name, &value).is_none() {
                    return Ok(None);
                }
            }
            Ok(Some(()))
        }
    }
    let mut decoder = serde_json::Deserializer::from_str(raw);
    decoder.deserialize_map(Fields(visit)).ok()??;
    decoder.end().ok()
}

#[derive(Default)]
pub(super) struct MessageSource {
    pub kind: String,
    pub title: Option<String>,
    pub owner_quoted: bool,
    pub owner_subscribed: bool,
    pub bound: bool,
}

/// Only the first leading source record counts. A malformed record or the owner's sentinel
/// must never turn quoted text into proof of an automated delivery.
pub(super) fn message_source(body: &str) -> Option<MessageSource> {
    let mut source = MessageSource::default();
    let mut owner = false;
    embedded_fields(body, |key, value| {
        if value.is_null() {
            return Some(());
        }
        match key {
            "kind" => source.kind = value.as_str()?.to_owned(),
            "author" => owner = value.as_str()? == "user",
            "relay_id" => source.bound = !value.as_str()?.is_empty(),
            "owner_subscribed" => source.owner_subscribed = value.as_bool()?,
            "owner_quoted" => source.owner_quoted = value.as_bool()?,
            "title" => source.title = Some(value.as_str()?.to_owned()),
            "turn_model"
            | "conversation_id"
            | "push"
            | "schedule_run_id"
            | "reaction_id"
            | "task_result_turn_id"
            | "origin" => {
                value.as_str()?;
            }
            _ => (),
        }
        Some(())
    })?;
    (!owner && !source.kind.is_empty()).then_some(source)
}

/// Like the hub, require a canonical, single-line JSON record. Extra keys, duplicate keys,
/// whitespace, raw XML characters, wrong key order and missing fields all stay ordinary prose.
pub(super) fn canonical_marker<T: serde::de::DeserializeOwned + Serialize>(head: &str, tag: &str) -> Option<T> {
    let raw = head
        .strip_prefix(&format!("<persona-{tag}>"))?
        .strip_suffix(&format!("</persona-{tag}>"))?;
    let meta: T = serde_json::from_str(raw).ok()?;
    (escape_json(serde_json::to_string(&meta).ok()?) == raw).then_some(meta)
}

pub(super) fn title_marker(head: &str, tag: &str) -> bool {
    #[derive(Deserialize, Serialize)]
    struct Title {
        title: String,
    }
    canonical_marker::<Title>(head, tag).is_some()
}

/// Match Go's encoding/json escaping for exact wire metadata and session identity comparisons.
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
