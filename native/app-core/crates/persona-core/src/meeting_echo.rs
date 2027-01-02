//! Match a transcript line against individual playback spans. Times are caller-supplied seconds.

use std::borrow::Cow;
use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};
use unicode_normalization::UnicodeNormalization;

use crate::go_unicode::{digit, letter};
use crate::projection_input::{Record, finite_number, replay_record};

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
#[serde(deny_unknown_fields)]
struct Query<'a> {
    #[serde(borrow)]
    line: Record<Line<'a>>,
    #[serde(borrow)]
    spans: Vec<Record<Span<'a>>>,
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
    text.chars()
        .map(starter)
        .stream_safe() // Go's x/text inserts a boundary after 30 consecutive non-starters.
        .nfkc()
        .flat_map(char::to_lowercase)
        .filter(|&c| letter(c) || digit(c))
}

enum Words {
    Empty,
    Single(char),
    Pairs(BTreeSet<[char; 2]>),
}

impl Words {
    fn of(text: &str) -> Self {
        let chars: Vec<_> = normalized(text).collect();
        match chars.as_slice() {
            [] => Self::Empty,
            [c] => Self::Single(*c),
            many => Self::Pairs(many.array_windows().copied().collect()),
        }
    }

    fn matches(&self, spoken: &str) -> bool {
        match self {
            Self::Empty => false,
            Self::Single(c) => normalized(spoken).any(|s| s == *c),
            Self::Pairs(mine) => {
                let said: Vec<_> = normalized(spoken).collect();
                let found: BTreeSet<_> = said.array_windows::<2>().filter(|p| mine.contains(*p)).collect();
                found.len() as f64 / mine.len() as f64 >= CONTAINMENT
            }
        }
    }
}

impl Query<'_> {
    fn is_echo(&self) -> bool {
        // Normalize the line at most once, and only if a text-bearing span overlaps it.
        let mut words = None;
        self.spans.iter().any(|span| {
            if span.text.is_empty() {
                span.holds(&self.line)
            } else {
                span.overlaps(&self.line)
                    && words
                        .get_or_insert_with(|| Words::of(&self.line.text))
                        .matches(&span.text)
            }
        })
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "meeting_echo: invalid input";
    #[derive(Serialize)]
    struct Answer {
        echo: bool,
    }
    let query: Query<'_> = replay_record(json).ok_or(INVALID)?;
    serde_json::to_string(&Answer { echo: query.is_echo() }).map_err(|_| INVALID)
}
