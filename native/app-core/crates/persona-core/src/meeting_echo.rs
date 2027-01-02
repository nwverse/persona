//! Match a transcript line against individual playback spans. Times are caller-supplied seconds.

use std::borrow::Cow;

use serde::de::{DeserializeSeed, Error, MapAccess, SeqAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use unicode_normalization::UnicodeNormalization;

use crate::go_unicode::{digit, letter};
use crate::projection_input::{Record, encode_sized, finite_number, replay_record};

const MARGIN: f64 = 0.5;
const CONTAINMENT: f64 = 0.6;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Line<'a> {
    #[serde(deserialize_with = "finite_number")]
    start: f64,
    #[serde(deserialize_with = "finite_number")]
    end: f64,
    #[serde(borrow)]
    text: Cow<'a, str>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Span<'a> {
    #[serde(deserialize_with = "finite_number")]
    start: f64,
    #[serde(deserialize_with = "finite_number")]
    end: f64,
    #[serde(default, borrow)]
    text: Cow<'a, str>,
}

#[derive(Deserialize)]
#[serde(field_identifier, rename_all = "lowercase")]
enum Field {
    Line,
    Spans,
}

struct Query(bool);

impl<'de> Deserialize<'de> for Query {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        struct Input;
        impl<'de> Visitor<'de> for Input {
            type Value = Query;

            fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                f.write_str("one line and a list of playback spans")
            }

            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Query, A::Error> {
                // Stream the common line-first form. If spans arrive first, retain them until
                // the line is available. Both forms require exactly one of each field.
                let echo = match map.next_key::<Field>()? {
                    Some(Field::Line) => {
                        let line = map.next_value::<Record<Line<'de>>>()?;
                        if !matches!(map.next_key()?, Some(Field::Spans)) {
                            return Err(A::Error::missing_field("spans"));
                        }
                        map.next_value_seed(Matcher::new(&line))?
                    }
                    Some(Field::Spans) => {
                        let spans = map.next_value::<Vec<Record<Span<'de>>>>()?;
                        if !matches!(map.next_key()?, Some(Field::Line)) {
                            return Err(A::Error::missing_field("line"));
                        }
                        let line = map.next_value::<Record<Line<'de>>>()?;
                        let mut matcher = Matcher::new(&line);
                        spans.iter().any(|span| matcher.matches(span))
                    }
                    None => return Err(A::Error::missing_field("line")),
                };
                if map.next_key::<Field>()?.is_some() {
                    return Err(A::Error::custom("duplicate echo field"));
                }
                Ok(Query(echo))
            }
        }
        d.deserialize_map(Input)
    }
}

impl Span<'_> {
    fn overlaps(&self, line: &Line<'_>) -> bool {
        let last = if line.end <= line.start { line.start } else { line.end };
        last >= self.start - MARGIN && line.start <= self.end + MARGIN
    }

    fn holds(&self, line: &Line<'_>) -> bool {
        let length = line.end - line.start;
        if length <= 0.0 {
            return line.start >= self.start && line.start <= self.end;
        }
        let inside = line.end.min(self.end) - line.start.max(self.start);
        inside / length >= 0.5
    }
}

// The locked normalizer uses Unicode 18. These new decompositions and nonzero combining
// classes are unassigned starters in Go's Unicode 17. Preserve the boundary before NFKC:
// simply dropping them could compose a following accent with the wrong letter.
fn starter(c: char) -> char {
    match c as u32 {
        0x0558
        | 0x058b..=0x058c
        | 0x05c8..=0x05c9
        | 0x1ade..=0x1adf
        | 0x1aec..=0x1af0
        | 0x209d..=0x209f
        | 0x107bb..=0x107bf
        | 0x10ecb..=0x10ecf
        | 0x10ef0..=0x10ef9
        | 0x1b123..=0x1b126
        | 0x1d127..=0x1d128
        | 0x1d250..=0x1d252
        | 0x1d25b..=0x1d25c
        | 0x1d25f
        | 0x1d280..=0x1d281
        | 0x1d6a6
        | 0x1df95
        | 0x1dfcd..=0x1dfff => '\u{fffd}',
        _ => c,
    }
}

fn normalized(text: &str) -> impl Iterator<Item = char> {
    // Only take the ASCII path for a whole string: a following combining mark
    // can change the preceding ASCII letter. ASCII needs no stream break or NFKC.
    let (plain, unicode) = if text.is_ascii() { (text, "") } else { ("", text) };
    let ascii = plain
        .bytes()
        .filter(u8::is_ascii_alphanumeric)
        .map(|b| char::from(b.to_ascii_lowercase()));
    let other = unicode
        .chars()
        .map(starter)
        .stream_safe() // Go's x/text inserts a boundary after 30 consecutive non-starters.
        .nfkc()
        .flat_map(char::to_lowercase)
        .filter(|&c| letter(c) || digit(c));
    ascii.chain(other)
}

enum Words {
    Empty,
    Single(char),
    Pairs(Vec<([char; 2], usize)>),
}

impl Words {
    fn of(text: &str) -> Self {
        let mut chars = normalized(text);
        let Some(mut prev) = chars.next() else {
            return Self::Empty;
        };
        let Some(second) = chars.next() else {
            return Self::Single(prev);
        };
        let mut pairs = Vec::with_capacity(text.len().saturating_sub(1).min(64));
        pairs.push(([prev, second], 0));
        prev = second;
        for c in chars {
            pairs.push(([prev, c], 0));
            prev = c;
        }
        pairs.sort_unstable_by_key(|p| p.0);
        pairs.dedup_by_key(|p| p.0);
        Self::Pairs(pairs)
    }

    fn matches(&mut self, spoken: &str, span: usize) -> bool {
        match self {
            Self::Empty => false,
            Self::Single(c) => normalized(spoken).any(|s| s == *c),
            Self::Pairs(mine) => {
                let mut chars = normalized(spoken);
                let Some(mut prev) = chars.next() else {
                    return false;
                };
                // Mark the pair with this one-based span number. Count it once here and again
                // in a later span, without allocating or clearing a line-sized set for each span.
                let mut found = 0;
                for c in chars {
                    if let Ok(i) = mine.binary_search_by_key(&[prev, c], |p| p.0)
                        && mine[i].1 != span
                    {
                        mine[i].1 = span;
                        found += 1;
                    }
                    prev = c;
                }
                found as f64 / mine.len() as f64 >= CONTAINMENT
            }
        }
    }
}

struct Matcher<'a> {
    line: &'a Line<'a>,
    words: Option<Words>,
    span: usize,
}

impl<'a> Matcher<'a> {
    fn new(line: &'a Line<'a>) -> Self {
        Self {
            line,
            words: None,
            span: 0,
        }
    }

    fn matches(&mut self, span: &Span<'_>) -> bool {
        if span.text.is_empty() {
            return span.holds(self.line);
        }
        if !span.overlaps(self.line) {
            return false;
        }
        self.span += 1;
        self.words
            .get_or_insert_with(|| Words::of(&self.line.text))
            .matches(&span.text, self.span)
    }
}

impl<'de> DeserializeSeed<'de> for Matcher<'_> {
    type Value = bool;

    fn deserialize<D: Deserializer<'de>>(self, d: D) -> Result<bool, D::Error> {
        d.deserialize_seq(self)
    }
}

impl<'de> Visitor<'de> for Matcher<'_> {
    type Value = bool;

    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("playback spans")
    }

    fn visit_seq<A: SeqAccess<'de>>(mut self, mut seq: A) -> Result<bool, A::Error> {
        let mut echo = false;
        // A match stops further text work, never decoding or validation of later spans.
        while let Some(span) = seq.next_element::<Record<Span<'de>>>()? {
            echo = echo || self.matches(&span);
        }
        Ok(echo)
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "meeting_echo: invalid input";
    #[derive(Serialize)]
    struct Answer {
        echo: bool,
    }
    let Query(echo) = replay_record(json).ok_or(INVALID)?;
    encode_sized(&Answer { echo }, 14).ok_or(INVALID)
}
