//! Offline display quality projections. The caller supplies every measurement and instant.
//! A timeline owns its state for one request; no transport, device or runtime handle is involved.

pub mod ladder;
pub mod policy;
pub mod signals;

use crate::projection_input::record;
use serde::{Deserialize, Deserializer, Serialize, de};
use serde_json::value::RawValue;

fn project<'a, I: Deserialize<'a>, O: Serialize>(
    json: &'a str,
    invalid: &'static str,
    run: impl FnOnce(I) -> O,
) -> Result<String, &'static str> {
    if json.len() > crate::REPLAY_LIMIT {
        return Err(invalid);
    }
    let input = record(json).ok_or(invalid)?;
    serde_json::to_string(&run(input)).map_err(|_| invalid)
}

// A one-bit change at a hold time, a queue threshold or an RTT boundary can change every
// subsequent decision. Parse the original decimal without changing other domains' decoders.
fn finite<E: de::Error>(raw: &RawValue) -> Result<f64, E> {
    raw.get()
        .parse::<f64>()
        .ok()
        .filter(|n| n.is_finite())
        .ok_or_else(|| E::custom("expected a finite number"))
}

fn number<'de, D: Deserializer<'de>>(d: D) -> Result<f64, D::Error> {
    finite(<&RawValue>::deserialize(d)?)
}

fn optional_number<'de, D: Deserializer<'de>>(d: D) -> Result<Option<f64>, D::Error> {
    Option::<&RawValue>::deserialize(d)?.map(finite).transpose()
}
