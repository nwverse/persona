//! Shared decoding for projection records and embedded hub metadata. Serde's derived struct decoder
//! also accepts positional arrays; projection records must be JSON objects.

use std::{fmt, marker::PhantomData, ops::Deref};

use serde::de::{DeserializeOwned, IntoDeserializer, MapAccess, Visitor, value::MapAccessDeserializer};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::Value;

// Fixed protocol expressions only, compiled once. Never accept a caller's pattern.
#[cfg(any(
    feature = "chat-search",
    feature = "chat-replay",
    feature = "lookup-background-presets",
    feature = "halfclose-handoff-plan"
))]
macro_rules! pattern {
    ($pattern:expr) => {{
        static RE: std::sync::LazyLock<regex_lite::Regex> =
            std::sync::LazyLock::new(|| regex_lite::Regex::new($pattern).expect("chat pattern"));
        &*RE
    }};
}

#[cfg(any(feature = "lookup-background-presets", feature = "halfclose-handoff-plan"))]
pub(super) mod receipt;

/// Embedded messages use Go struct decoding, not the item's own wire decoder. Validate every
/// occurrence in wire order, including mixed-case keys. A map would discard a previous type
/// error or sort aliases. The last non-null scalar wins, and trailing data invalidates the record.
pub(super) fn embedded_fields(raw: &str, mut visit: impl FnMut(&str, &Value) -> Option<()>) -> Option<()> {
    embedded_values(raw, |name, value| visit(&name, &value))
}

// Keep the same validation and folding when a reader needs to retain the decoded fields.
pub(super) fn embedded_values(raw: &str, visit: impl FnMut(String, Value) -> Option<()>) -> Option<()> {
    struct Fields<F>(F);
    impl<'de, F: FnMut(String, Value) -> Option<()>> Visitor<'de> for Fields<F> {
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
                if (self.0)(name, value).is_none() {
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
    pub relay_id: String,
    pub reaction_id: String,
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
            "relay_id" => source.relay_id = value.as_str()?.to_owned(),
            "owner_subscribed" => source.owner_subscribed = value.as_bool()?,
            "owner_quoted" => source.owner_quoted = value.as_bool()?,
            "title" => source.title = Some(value.as_str()?.to_owned()),
            "reaction_id" => source.reaction_id = value.as_str()?.to_owned(),
            "turn_model" | "conversation_id" | "push" | "schedule_run_id" | "task_result_turn_id" | "origin" => {
                value.as_str()?;
            }
            _ => (),
        }
        Some(())
    })?;
    (!owner && !source.kind.is_empty()).then_some(source)
}

/// Match the ASCII word boundary in the hub's source and relay attribute patterns.
pub(super) fn attribute_tails<'a>(attrs: &'a str, prefix: &'static str) -> impl Iterator<Item = &'a str> {
    attrs.match_indices(prefix).filter_map(move |(i, _)| {
        let word = |b: u8| b.is_ascii_alphanumeric() || b == b'_';
        (i == 0 || !word(attrs.as_bytes()[i - 1])).then_some(&attrs[i + prefix.len()..])
    })
}

/// A title alone is not provenance. Match both lines of prompts.ParseRelaySource, including
/// identical sender and reply IDs. This parser is shared with builds without the search feature.
pub(super) fn is_relay(attrs: &str, body: &str) -> bool {
    // i18n-ignore: persisted protocol text from server/internal/prompts/assistant/relay.md.
    if !attrs.contains(r#"kind="context""#)
        || !attribute_tails(attrs, "title=\"来自对话「")
            .any(|s| s.lines().next().is_some_and(|line| line.contains("」\"")))
    {
        return false;
    }
    fn digits(s: &str) -> bool {
        !s.is_empty() && s.bytes().all(|c| c.is_ascii_digit())
    }
    // i18n-ignore: match only complete historical machine-generated relay envelopes.
    let Some((product, rest)) = body
        .strip_prefix("这条消息不是用户本人发的，是 ")
        .and_then(|s| s.split_once(" 的另一段对话（"))
    else {
        return false;
    };
    let Some((sender, rest)) = rest.split_once("）用 ") else {
        return false;
    };
    let Some((tool, rest)) = rest.split_once(" 发来的，第 ") else {
        return false;
    };
    let Some((hop, rest)) = rest.split_once(" 跳（最多 ") else {
        return false;
    };
    let Some((max, rest)) = rest.split_once(" 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 ")
    else {
        return false;
    };
    let Some(reply) = rest.strip_suffix("；只是确认收到就不要回，免得两段对话来回发。") else {
        return false;
    };
    !sender.is_empty()
        && sender == reply
        && !sender.contains(['（', '）', '；', ' ', '\t', '\n', '\r', '\x0c'])
        && tool.as_bytes().first().is_some_and(u8::is_ascii_lowercase)
        && tool
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_')
        && digits(hop)
        && digits(max)
        && crate::compat::relay_products().iter().any(|p| p == product)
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
pub(crate) fn escape_json(json: String) -> String {
    let mut matches = json.match_indices(['<', '>', '&', '\u{2028}', '\u{2029}']).peekable();
    if matches.peek().is_none() {
        return json;
    }
    let mut escaped = String::with_capacity(json.len() + 16);
    let mut start = 0;
    for (pos, c) in matches {
        escaped.push_str(&json[start..pos]);
        escaped.push_str(match c {
            "<" => "\\u003c",
            ">" => "\\u003e",
            "&" => "\\u0026",
            "\u{2028}" => "\\u2028",
            _ => "\\u2029",
        });
        start = pos + c.len();
    }
    escaped.push_str(&json[start..]);
    escaped
}

// ECMAScript trim and /\s+/ include the byte-order mark but not NEXT LINE.
pub(super) fn web_whitespace(c: char) -> bool {
    c == '\u{feff}' || (c != '\u{85}' && c.is_whitespace())
}

/// Borrow plain strings even inside Option or Vec. Escapes still decode before matching.
#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub(super) struct Text<'a>(#[serde(borrow)] pub std::borrow::Cow<'a, str>);

// Parse the original decimal once. A one-ULP shift at an interval or box edge changes the branch.
pub(super) fn finite_number<'de, D: Deserializer<'de>>(d: D) -> Result<f64, D::Error> {
    <&serde_json::value::RawValue>::deserialize(d)?
        .get()
        .parse::<f64>()
        .ok()
        .filter(|n| n.is_finite())
        .ok_or_else(|| serde::de::Error::custom("expected a finite number"))
}

/// Parse the wire instant once, before either filtering or sorting a snapshot.
#[derive(Clone, Copy, Debug, Eq, Ord, PartialEq, PartialOrd)]
pub(super) struct Time(pub i128);

impl<'de> Deserialize<'de> for Time {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        crate::state::utc_timestamp(&Text::deserialize(d)?.0)
            .map(Self)
            .ok_or_else(|| serde::de::Error::custom("invalid RFC 3339 timestamp"))
    }
}

impl Serialize for Time {
    fn serialize<S: serde::Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        let utc =
            crate::turns::timestamp_text(self.0).ok_or_else(|| serde::ser::Error::custom("UTC year out of range"))?;
        s.serialize_str(&utc)
    }
}

/// The Go fixture readers use time.Time. Accept its single-digit hour and
/// comma fraction, but require uppercase T/Z. Also return the local spelling
/// so the session summary keeps its offset without using a time zone database.
#[cfg(feature = "snapshot-replay")]
pub(super) fn go_timestamp(raw: &str) -> Option<(Time, String)> {
    if raw.as_bytes().get(10) != Some(&b'T') || raw.ends_with('z') {
        return None;
    }
    let mut text = std::borrow::Cow::Borrowed(raw);
    if text.as_bytes().get(12) == Some(&b':') {
        text.to_mut().insert(11, '0');
    }
    if text.as_bytes().get(19) == Some(&b',') {
        text.to_mut().replace_range(19..20, ".");
    }
    let at = Time(crate::state::utc_timestamp(&text)?);
    let zone = if text.ends_with('Z') {
        "Z"
    } else {
        &text[text.len() - 6..]
    };
    let zone = if matches!(zone, "+00:00" | "-00:00") { "Z" } else { zone };
    let mut canonical = String::with_capacity(text.len().min(35));
    canonical.push_str(&text[..19]);
    if text.as_bytes()[19] == b'.' {
        let digits = text[20..].split(['Z', '+', '-']).next()?;
        let fraction = digits[..digits.len().min(9)].trim_end_matches('0');
        if !fraction.is_empty() {
            canonical.push('.');
            canonical.push_str(fraction);
        }
    }
    canonical.push_str(zone);
    Some((at, canonical))
}

// Go decodes explicit null as the field's zero value on these fresh records.
// Non-null values still have to match the field type, including numeric fields.
#[cfg(feature = "snapshot-replay")]
pub(super) fn nullable<'de, T: Deserialize<'de> + Default, D: Deserializer<'de>>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

/// Unit variants also accept externally tagged objects. A projection tag must be a string.
pub(super) fn word<'de, D: Deserializer<'de>, T: DeserializeOwned>(d: D) -> Result<T, D::Error> {
    let text = Text::deserialize(d)?;
    // A tag may itself use an untagged fallback. It can borrow this decoded text until
    // the owned result is ready, even when reading through a buffered serde record.
    T::deserialize(serde::de::value::BorrowedStrDeserializer::new(&text.0))
}

/// As for `word`, an explicit null is allowed but {"variant":null} is not.
/// Use `serde(default)` on the field only if omission is also valid.
pub(super) fn optional_word<'de, D: Deserializer<'de>, T: DeserializeOwned>(d: D) -> Result<Option<T>, D::Error> {
    Option::<Text>::deserialize(d)?
        .map(|s| T::deserialize(s.0.as_ref().into_deserializer()))
        .transpose()
}

/// `serde(default)` permits an omitted key; a present key must have the declared shape, never null.
pub(super) fn present<'de, D: Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<Option<T>, D::Error> {
    T::deserialize(d).map(Some)
}

/// Keep a future kind verbatim for display. It is never evidence of a known card action.
#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum CardKind {
    Question,
    Elicitation,
    Plan,
    Permission,
    Screen,
    #[serde(untagged)]
    Unknown(String),
}

impl<'de> Deserialize<'de> for CardKind {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let Text(raw) = Text::deserialize(d)?;
        Ok(match raw.as_ref() {
            "question" => Self::Question,
            "elicitation" => Self::Elicitation,
            "plan" => Self::Plan,
            "permission" => Self::Permission,
            "screen" => Self::Screen,
            _ => Self::Unknown(raw.into_owned()),
        })
    }
}

// Match proto.AnswerDelivery.AfterAttempt: an unknown delivery is uncertain, never a fresh request.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "snake_case")]
enum AnswerDelivery {
    #[serde(rename = "")]
    Open,
    Queued,
    Unconfirmed,
    InputDraft,
    DialogOpen,
    CodexAnswerGone,
    #[serde(other)]
    Unknown,
}

/// Both fleet surfaces discard display copies before attributing cards to their asking session.
#[derive(Debug, Deserialize)]
pub(super) struct CardDelivery {
    mirror_of: Option<crate::ids_wire::InteractionID>,
    #[serde(default)]
    question_source_unavailable: bool,
    #[serde(default, deserialize_with = "optional_word")]
    answer_delivery: Option<AnswerDelivery>,
}

impl CardDelivery {
    pub(super) fn display_copy(&self) -> bool {
        self.mirror_of.as_ref().is_some_and(|id| !id.as_str().is_empty())
            || self.question_source_unavailable
            || matches!(
                self.answer_delivery,
                Some(AnswerDelivery::Queued | AnswerDelivery::Unconfirmed | AnswerDelivery::Unknown)
            )
    }
}

/// Off-thread, single-operation replays. Keep the original input until the selected
/// reader can reject duplicate fields and distinguish objects from positional arrays.
pub const REPLAY_LIMIT: usize = 512 * 1024;

// Bound the initial reservation, not the response. Serde can grow it for escaping or expanded output.
#[cfg(any(feature = "meeting-echo", feature = "status-replay", feature = "snapshot-replay"))]
pub(super) fn encode_sized(value: &impl Serialize, estimate: usize) -> Option<String> {
    let mut bytes = Vec::with_capacity(estimate.min(REPLAY_LIMIT));
    serde_json::to_writer(&mut bytes, value).ok()?;
    String::from_utf8(bytes).ok()
}

pub(super) fn replay_request<O: DeserializeOwned>(json: &str) -> Option<(O, &str)> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields, bound(deserialize = "O: DeserializeOwned"))]
    struct Request<'a, O> {
        #[serde(deserialize_with = "word")]
        operation: O,
        #[serde(borrow)]
        input: &'a serde_json::value::RawValue,
    }
    let request: Request<'_, O> = replay_record(json)?;
    Some((request.operation, request.input.get()))
}

pub(super) fn replay_record<'a, T: Deserialize<'a>>(json: &'a str) -> Option<T> {
    if json.len() > REPLAY_LIMIT {
        return None;
    }
    record(json)
}

pub(super) fn record<'a, T: Deserialize<'a>>(json: &'a str) -> Option<T> {
    let Record(value) = serde_json::from_str(json).ok()?;
    Some(value)
}

pub(super) fn optional_record<'de, D: Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<Option<T>, D::Error> {
    Option::<Record<T>>::deserialize(d).map(|record| record.map(|Record(value)| value))
}

#[derive(Debug, Serialize)]
#[serde(transparent)]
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
