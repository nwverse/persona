//! Offline replay of the node's `textlang.Of` and the clients' language-family comparison.
//! This does not replace `text_lang` on received items or make a missing server hint authoritative.

#![forbid(unsafe_code)]

mod prose;
pub(crate) mod script;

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
    word: Word,
}

// Only ASCII stems up to the longest entry can match. A longer or non-ASCII
// stem is still one Latin word. Ignore a contraction's tail until the next break.
const STEM_BYTES: usize = {
    let mut longest = 0;
    let mut i = 0;
    while i < ENGLISH.len() {
        assert!(ENGLISH[i].is_ascii());
        if ENGLISH[i].len() > longest {
            longest = ENGLISH[i].len();
        }
        i += 1;
    }
    longest
};

#[derive(Default, Debug)]
struct Word {
    stem: [u8; STEM_BYTES],
    len: usize,
    contracted: bool,
}

impl Word {
    fn push(&mut self, c: char) {
        if self.contracted {
            return;
        }
        if let Some(byte) = self.stem.get_mut(self.len) {
            // Go uses simple lowercase (one scalar even for U+0130).
            let lower = if c.is_ascii() {
                c.to_ascii_lowercase()
            } else {
                c.to_lowercase().next().unwrap()
            };
            if lower.is_ascii() {
                *byte = lower as u8;
                self.len += 1;
                return;
            }
        }
        self.len = self.stem.len() + 1;
    }
}

impl Counts {
    fn finish_word(&mut self) {
        if self.word.len == 0 {
            return;
        }
        self.latin += 1;
        if let Some(bytes) = self.word.stem.get(..self.word.len)
            && ENGLISH.contains(&std::str::from_utf8(bytes).expect("ASCII stem"))
        {
            self.english += 1;
        }
        self.word.len = 0;
        self.word.contracted = false;
    }

    fn push(&mut self, c: char) {
        match c {
            'a'..='z' | 'A'..='Z' => self.word.push(c),
            '\'' | '’' => self.word.contracted = self.word.len != 0,
            '0'..='9' | '_' => self.continue_word(c),
            _ if c.is_ascii() => self.finish_word(),
            _ if script::han(c) => {
                self.finish_word();
                self.han += 1;
            }
            _ if script::kana(c) => {
                self.finish_word();
                self.kana += 1;
            }
            _ if script::latin(c) => self.word.push(c),
            _ if script::digit(c) => self.continue_word(c),
            _ => {
                self.finish_word();
                self.others += usize::from(script::letter(c));
            }
        }
    }

    // Digits and underscores continue a Latin word but never start one.
    fn continue_word(&mut self, c: char) {
        if self.word.len != 0 {
            self.word.push(c);
        }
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
    prose::count(sample).language()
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
    // Keep the original sorted key order without building two JSON maps.
    #[derive(Serialize)]
    struct Offers {
        en: bool,
        ja: bool,
        #[serde(rename = "zh-Hans")]
        zh: bool,
    }
    #[derive(Serialize)]
    struct ResultRow {
        lang: ReplyLang,
        offer: Offers,
    }
    let lang = detect(&input.text, input.full_size);
    let offer = Offers {
        en: lang.offers_translation(UiLocale::English),
        ja: lang.offers_translation(UiLocale::Japanese),
        zh: lang.offers_translation(UiLocale::Chinese),
    };
    serde_json::to_string(&ResultRow { lang, offer }).map_err(|_| "reply_language: invalid result")
}
