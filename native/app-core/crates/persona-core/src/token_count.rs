//! Locale-independent token labels. The exact rule and the older binary64 readers agree on
//! `spec/fixtures/token-count`, but differ at some decimal ties and beyond 1,000T.

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};

use crate::projection_input::{Record, word};

#[derive(Clone, Copy, Default, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Rounding {
    /// Three significant digits, rounding halves away from zero even beyond the last unit.
    #[default]
    Decimal,
    /// Replay only: Go, Web, HarmonyOS and Apple divide before multiplying and stop at whole T.
    Binary64,
}

fn unit(n: u64) -> (u64, &'static str) {
    match n {
        1_000_000_000_000.. => (1_000_000_000_000, "T"),
        1_000_000_000.. => (1_000_000_000, "B"),
        1_000_000.. => (1_000_000, "M"),
        _ => (1_000, "K"),
    }
}

impl Rounding {
    pub fn count(self, tokens: i64) -> String {
        let n = tokens.unsigned_abs();
        if n < 1_000 {
            return tokens.to_string();
        }
        // Even |i64::MIN| plus half the largest step (10^16) fits in u64.
        let rounded = match self {
            Self::Decimal => {
                let step = 10_u64.pow(n.ilog10() - 2);
                (n + step / 2) / step * step
            }
            Self::Binary64 => {
                let (size, _) = unit(n);
                let x = n as f64 / size as f64;
                let scale = if x >= 100.0 {
                    1
                } else if x >= 10.0 {
                    10
                } else {
                    100
                };
                (x * scale as f64).round() as u64 * (size / scale)
            }
        };
        // Pick the unit after rounding so 999.5K promotes to 1M, but 1,000T stays in T.
        let (size, suffix) = unit(rounded);
        let sign = if tokens < 0 { "-" } else { "" };
        let whole = rounded / size;
        let fraction = rounded % size / (size / 100);
        match fraction {
            0 => format!("{sign}{whole}{suffix}"),
            f if f.is_multiple_of(10) => format!("{sign}{whole}.{}{suffix}", f / 10),
            f => format!("{sign}{whole}.{f:02}{suffix}"),
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input {
    tokens: i64,
    #[serde(default, deserialize_with = "word")]
    rounding: Rounding,
}

#[derive(Serialize)]
struct Label {
    text: String,
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| "token_count: invalid input")?;
    let text = input.rounding.count(input.tokens);
    serde_json::to_string(&Label { text }).map_err(|_| "token_count: invalid result")
}
