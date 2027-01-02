//! Read-only estimate from a session's supplied expiry and catalog rates. No model lookup or timer.

#![forbid(unsafe_code)]

use crate::projection_input::{Record, Time, word};
use crate::state::utc_timestamp;
use serde::{Deserialize, Serialize};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request<'a> {
    #[serde(borrow)]
    prompt_cache: Record<PromptCacheEstimateInput<'a>>,
    now: Time,
    price: Option<Record<Rates>>,
}

#[derive(Deserialize)]
struct PromptCacheEstimateInput<'a> {
    #[serde(borrow)]
    expires_at: std::borrow::Cow<'a, str>,
    #[serde(deserialize_with = "word")]
    ttl: PromptCacheLifetime,
    rewrite_tokens: u64,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum PromptCacheLifetime {
    FiveMinutes,
    OneHour,
    Unreported,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Rates {
    cache_read: Option<f64>,
    cache_write: Option<f64>,
    cache_write_1h: Option<f64>,
}

#[derive(Serialize)]
struct Estimate {
    expired: bool,
    extra_usd: Option<f64>,
}

impl PromptCacheEstimateInput<'_> {
    fn extra_usd(&self, price: &Rates) -> Option<f64> {
        if self.rewrite_tokens == 0 {
            return None;
        }
        // Both existing modelCost readers require the ordinary write rate even for an hourly write.
        // An unreported lifetime may expire in an hour, but only an explicit hour gets that price.
        let ordinary = price.cache_write?;
        let write = match self.ttl {
            PromptCacheLifetime::OneHour => price.cache_write_1h.unwrap_or(ordinary),
            PromptCacheLifetime::FiveMinutes | PromptCacheLifetime::Unreported | PromptCacheLifetime::Unknown => {
                ordinary
            }
        };
        let tokens = self.rewrite_tokens as f64;
        let extra = tokens * write / 1e6 - tokens * price.cache_read? / 1e6;
        extra.is_finite().then(|| extra.max(0.0))
    }
}

/// Replay `{prompt_cache, now, price?}`. An unreadable expiry never expires. An unavailable
/// amount is JSON null, independently of whether the supplied instant has reached expiry.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let request: Record<Request> = serde_json::from_str(json).map_err(|_| "prompt_cache: invalid input")?;
    let cache = &request.prompt_cache;
    let estimate = Estimate {
        expired: utc_timestamp(&cache.expires_at).is_some_and(|at| request.now.0 >= at),
        extra_usd: request.price.as_deref().and_then(|price| cache.extra_usd(price)),
    };
    serde_json::to_string(&estimate).map_err(|_| "prompt_cache: invalid result")
}
