//! Quoted JSON and the decoded UTF-8 bytes used for ordering and prefix cuts.

use super::Encoding;
use serde::Deserializer;
use std::borrow::Cow;
use std::fmt::Write;

pub(super) struct JsonText<'a> {
    pub decoded: Cow<'a, str>,
    pub quoted: Cow<'a, str>,
}

impl Encoding {
    pub(super) fn quote(self, s: &str) -> String {
        let quoted = serde_json::to_string(s).expect("JSON string");
        if self == Self::Go && (quoted.contains('\u{2028}') || quoted.contains('\u{2029}')) {
            quoted.replace('\u{2028}', "\\u2028").replace('\u{2029}', "\\u2029")
        } else {
            quoted
        }
    }

    pub(super) fn text(self, decoded: String) -> JsonText<'static> {
        JsonText {
            quoted: self.quote(&decoded).into(),
            decoded: decoded.into(),
        }
    }

    pub(super) fn read_text(self, token: &str) -> Option<JsonText<'_>> {
        // RawValue already validated the token. Without escapes, the interior is the
        // decoded UTF-8 and the original quotes are canonical except for Go separators.
        let inner = &token[1..token.len() - 1];
        if !inner.contains('\\') {
            let quoted = if self == Self::Go && (inner.contains('\u{2028}') || inner.contains('\u{2029}')) {
                Cow::Owned(self.quote(inner))
            } else {
                Cow::Borrowed(token)
            };
            return Some(JsonText {
                decoded: Cow::Borrowed(inner),
                quoted,
            });
        }
        if let Ok(s) = serde_json::from_str(token) {
            return Some(self.text(s));
        }
        // serde's byte reader preserves unpaired UTF-16 escapes as three-byte WTF-8.
        // Both UTF-8 readers see one replacement character; JSON.stringify preserves
        // the original escape on an uncut value, whereas Go emits the replacement.
        let bytes = serde_json::Deserializer::from_str(token)
            .deserialize_bytes(RawBytes)
            .ok()?;
        let mut rest = bytes.as_slice();
        let mut decoded = String::new();
        let mut quoted = String::from("\"");
        while !rest.is_empty() {
            let (valid, tail) = match std::str::from_utf8(rest) {
                Ok(s) => (s, &[][..]),
                Err(error) => {
                    let (prefix, tail) = rest.split_at(error.valid_up_to());
                    (std::str::from_utf8(prefix).ok()?, tail)
                }
            };
            decoded.push_str(valid);
            let escaped = self.quote(valid);
            quoted.push_str(&escaped[1..escaped.len() - 1]);
            if tail.is_empty() {
                break;
            }
            let [0xed, high @ 0xa0..=0xbf, low @ 0x80..=0xbf, suffix @ ..] = tail else {
                return None;
            };
            decoded.push(char::REPLACEMENT_CHARACTER);
            if self == Self::Sdk {
                let unit = 0xd000 | (u16::from(high & 63) << 6) | u16::from(low & 63);
                write!(quoted, "\\u{unit:04x}").ok()?;
            } else {
                quoted.push(char::REPLACEMENT_CHARACTER);
            }
            rest = suffix;
        }
        quoted.push('"');
        Some(JsonText {
            decoded: decoded.into(),
            quoted: quoted.into(),
        })
    }
}

struct RawBytes;

impl serde::de::Visitor<'_> for RawBytes {
    type Value = Vec<u8>;

    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("a JSON string")
    }

    fn visit_bytes<E>(self, bytes: &[u8]) -> Result<Vec<u8>, E> {
        Ok(bytes.to_owned())
    }
}
