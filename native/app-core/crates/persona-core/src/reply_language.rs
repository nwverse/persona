//! Offline replay of the node's `textlang.Of` and the clients' language-family comparison.
//! This does not replace `text_lang` on received items or make a missing server hint authoritative.

#![forbid(unsafe_code)]

mod prose;
mod script;

use std::borrow::Cow;

use serde::{Deserialize, Serialize};

use crate::projection_input::Record;

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
pub enum ReplyLang {
    #[serde(rename = "zh")]
    Chinese,
    #[serde(rename = "ja")]
    Japanese,
    #[serde(rename = "en")]
    English,
    /// A successful non-answer is JSON null, never an empty failure buffer.
    #[serde(untagged)]
    Unknown,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum UiLocale {
    Chinese,
    Japanese,
    English,
    Unknown,
}

impl From<&str> for UiLocale {
    fn from(tag: &str) -> Self {
        // Web and Apple compare the first BCP-47 subtag, so zh-Hant and zh-Hans are one family.
        let family = tag.split_once('-').map_or(tag, |(family, _)| family);
        if family.eq_ignore_ascii_case("zh") {
            Self::Chinese
        } else if family.eq_ignore_ascii_case("ja") {
            Self::Japanese
        } else if family.eq_ignore_ascii_case("en") {
            Self::English
        } else {
            Self::Unknown
        }
    }
}

impl From<&str> for ReplyLang {
    fn from(tag: &str) -> Self {
        match UiLocale::from(tag) {
            UiLocale::Chinese => Self::Chinese,
            UiLocale::Japanese => Self::Japanese,
            UiLocale::English => Self::English,
            UiLocale::Unknown => Self::Unknown,
        }
    }
}

impl ReplyLang {
    pub fn offers_translation(self, target: UiLocale) -> bool {
        match self {
            Self::Chinese => target != UiLocale::Chinese,
            Self::Japanese => target != UiLocale::Japanese,
            Self::English => target != UiLocale::English,
            Self::Unknown => true,
        }
    }
}

const ENGLISH: &[&str] = &[
    "the", "and", "or", "but", "if", "is", "are", "were", "be", "been", "i", "you", "he", "she", "it", "we", "they",
    "them", "my", "your", "his", "her", "its", "our", "their", "this", "that", "these", "those", "to", "of", "at",
    "for", "with", "from", "by", "not", "does", "did", "have", "has", "had", "can", "could", "would", "should", "may",
    "might", "must", "what", "which", "who", "when", "where", "why", "how", "there", "all", "some", "any", "more",
    "than", "then", "just", "also", "only", "about", "into", "out", "please", "thanks", "thank", "hi", "hello", "yes",
];

#[derive(Default, Debug)]
struct Counts {
    han: usize,
    kana: usize,
    latin: usize,
    english: usize,
    others: usize,
}

impl Counts {
    fn read(prose: &str) -> Self {
        let mut counts = Self::default();
        let mut start = None;
        // Digits, underscores and apostrophes continue a Latin word but never start one.
        for (i, c) in prose.char_indices().chain([(prose.len(), '\n')]) {
            if script::han(c) {
                counts.han += 1;
            } else if script::kana(c) {
                counts.kana += 1;
            } else if script::latin(c) {
                start.get_or_insert(i);
                continue;
            } else if matches!(c, '_' | '\'' | '’') || script::digit(c) {
                continue;
            } else if script::letter(c) {
                counts.others += 1;
            }
            if let Some(begin) = start.take() {
                counts.latin += 1;
                // Go uses simple lowercase (one scalar even for U+0130), then drops a contraction's tail.
                let stem: String = prose[begin..i]
                    .chars()
                    .take_while(|&c| c != '\'' && c != '’')
                    .map(|c| c.to_lowercase().next().unwrap())
                    .collect();
                if ENGLISH.contains(&stem.as_str()) {
                    counts.english += 1;
                }
            }
        }
        counts
    }

    fn language(&self) -> ReplyLang {
        let cjk = self.han + self.kana;
        if cjk >= 6 && cjk >= 2 * (self.latin + self.others) {
            if self.kana * 5 >= cjk {
                return ReplyLang::Japanese;
            }
            if self.kana * 10 < cjk {
                return ReplyLang::Chinese;
            }
        } else if self.latin >= 4
            && self.latin >= 2 * (cjk + self.others)
            && self.english >= 2
            && self.english * 5 >= self.latin
        {
            return ReplyLang::English;
        }
        ReplyLang::Unknown
    }
}

/// `transcript.Unclipped` removes the last note only on marked items, before the UTF-8 sample cut.
pub fn detect(mut text: &str, full_size: u64) -> ReplyLang {
    const NOTE: &str = "\n…（已截断"; // i18n-ignore: the node's clipNoteStart marker
    if full_size > 0
        && let Some((body, _)) = text.rsplit_once(NOTE)
    {
        text = body;
    }
    let sample = &text[..text.floor_char_boundary(8 * 1024)];
    Counts::read(&prose::extract(sample)).language()
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input<'a> {
    #[serde(borrow)]
    text: Cow<'a, str>,
    #[serde(default)]
    full_size: u64,
}

/// Return the complete fixture result. An old or inconclusive marker keeps every offer.
pub fn project_json(input: &str) -> Result<String, &'static str> {
    let input: Record<Input<'_>> = serde_json::from_str(input).map_err(|_| "reply_language: invalid request")?;
    // The node stores this byte count as a signed Go int. Negative values and values
    // above the signed 64-bit range are malformed, rather than evidence of clipping.
    if input.full_size > i64::MAX as u64 {
        return Err("reply_language: invalid full_size");
    }
    let lang = detect(&input.text, input.full_size);
    let offer = ["zh-Hans", "en", "ja"].map(|tag| (tag, lang.offers_translation(UiLocale::from(tag))));
    let offer = std::collections::BTreeMap::from(offer);
    Ok(serde_json::json!({"lang": lang, "offer": offer}).to_string())
}
