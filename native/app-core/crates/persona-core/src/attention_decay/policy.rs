//! Policy input is a snapshot, not permission to deliver. A real downgrade still needs a
//! successful restoration check and durable audit on the server before delivery can change.

use super::{INVALID, NoticeKind, Source, Tally, present};
use crate::projection_input::{Record, word};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;

const MIN_RESOLVED: i64 = 4;
const IGNORE_THRESHOLD: f64 = 0.8;

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "lowercase")]
enum Mode {
    Suggest,
    Apply,
}

#[derive(Clone, Copy, Deserialize, Serialize)]
#[serde(rename_all = "lowercase")]
enum Delivery {
    Held,
    Silent,
}

#[derive(Default, Serialize)]
#[serde(rename_all = "lowercase")]
enum Action {
    #[default]
    None,
    Suggest,
    Held,
    Silent,
}

#[derive(Default, Deserialize)]
enum Level {
    #[default]
    #[serde(rename = "")]
    Unspecified,
    P0,
    P1,
    P2,
    #[serde(rename = "urgent")]
    Urgent,
    #[serde(other)]
    Unknown,
}

// Absent, null and empty words fall through. Unknown words matter only when selected:
// an explicit mode in the switch can override them and a disabled policy is inert.
type Choice<T> = Option<Result<T, &'static str>>;

fn choice<'de, D: Deserializer<'de>, T: serde::de::DeserializeOwned>(d: D) -> Result<Choice<T>, D::Error> {
    Ok(Option::<String>::deserialize(d)?
        .filter(|s| !s.is_empty())
        .map(|s| T::deserialize(serde_json::Value::String(s)).map_err(|_| INVALID)))
}

#[derive(Deserialize)]
struct NestedPolicy {
    #[serde(default, deserialize_with = "present")]
    attention_decay_apply: Option<Box<RawValue>>,
    #[serde(default, deserialize_with = "choice")]
    attention_decay_mode: Choice<Mode>,
    #[serde(default, deserialize_with = "choice")]
    attention_decay_delivery: Choice<Delivery>,
}

#[derive(Deserialize)]
struct PolicyConfig {
    assistant: Option<Record<NestedPolicy>>,
    #[serde(rename = "assistant.attention_decay_apply")]
    apply: Option<Box<RawValue>>,
    #[serde(rename = "assistant.attention_decay_mode", default, deserialize_with = "choice")]
    mode: Choice<Mode>,
    #[serde(rename = "assistant.attention_decay_delivery", default, deserialize_with = "choice")]
    delivery: Choice<Delivery>,
}

impl PolicyConfig {
    fn settings(&self) -> Result<Option<(Mode, Delivery)>, &'static str> {
        let nested = self.assistant.as_deref();
        let switch = nested
            .and_then(|a| a.attention_decay_apply.as_deref())
            .or(self.apply.as_deref());
        let mode = match switch.map(RawValue::get) {
            None | Some("null" | "false") => return Ok(None),
            Some("true") => nested
                .and_then(|a| a.attention_decay_mode)
                .or(self.mode)
                .transpose()?
                .unwrap_or(Mode::Suggest),
            Some(raw) if raw.starts_with('"') => serde_json::from_str(raw).map_err(|_| INVALID)?,
            _ => return Err(INVALID),
        };
        let delivery = nested
            .and_then(|a| a.attention_decay_delivery)
            .or(self.delivery)
            .transpose()?
            .unwrap_or(Delivery::Held);
        Ok(Some((mode, delivery)))
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Notice {
    #[serde(deserialize_with = "word")]
    source_key: Source,
    #[serde(deserialize_with = "word")]
    kind: NoticeKind,
    #[serde(default, deserialize_with = "word")]
    level: Level,
    #[serde(default)]
    system: bool,
    #[serde(default)]
    urgent: bool,
}

impl Notice {
    fn eligible(&self) -> bool {
        !self.system
            && !self.urgent
            && matches!(self.level, Level::P1 | Level::Unspecified)
            && self.source_key != Source::Unknown
            && self.kind != NoticeKind::Unknown
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Evaluation<'a> {
    config: Record<PolicyConfig>,
    notice: Record<Notice>,
    #[serde(borrow)]
    stats: &'a RawValue,
    #[serde(default)]
    restored: bool,
}

#[derive(Serialize)]
struct Advice {
    source_key: Source,
    kind: NoticeKind,
    resolved: i64,
    ignore_rate: f64,
    recommended_action: Delivery,
}

#[derive(Default, Serialize)]
pub(super) struct Decision {
    action: Action,
    suggestion: Option<Advice>,
    reads: u8,
    restore_reads: u8,
    audit_writes: u8,
}

impl Tally {
    fn above_threshold(&self, rate: f64) -> Option<i64> {
        if self.acted < 0 || self.dismissed < 0 || self.timeout < 0 || !(IGNORE_THRESHOLD..=1.0).contains(&rate) {
            return None;
        }
        let resolved = self.acted.checked_add(self.dismissed)?.checked_add(self.timeout)?;
        (resolved >= MIN_RESOLVED).then_some(resolved)
    }
}

pub(super) fn evaluate(input: &Evaluation) -> Result<Decision, &'static str> {
    let mut decision = Decision::default();
    let Some((mode, delivery)) = input.config.settings()? else {
        return Ok(decision);
    };
    let notice = &input.notice;
    if !notice.eligible() {
        return Ok(decision);
    }
    decision.reads = 1;
    let stats: Vec<Record<Tally>> = serde_json::from_str(input.stats.get()).map_err(|_| INVALID)?;
    for row in stats {
        if row.source_key != notice.source_key || row.kind != notice.kind {
            continue;
        }
        let Some(rate) = row.ignore_rate else { continue };
        // The first matching non-null rate decides, even when it fails the threshold.
        let Some(resolved) = row.above_threshold(rate) else {
            break;
        };
        match mode {
            Mode::Suggest => {
                decision.action = Action::Suggest;
                decision.suggestion = Some(Advice {
                    source_key: row.source_key,
                    kind: row.kind,
                    resolved,
                    ignore_rate: rate,
                    recommended_action: delivery,
                });
            }
            Mode::Apply => {
                decision.restore_reads = 1;
                if !input.restored {
                    decision.audit_writes = 1;
                    decision.action = match delivery {
                        Delivery::Held => Action::Held,
                        Delivery::Silent => Action::Silent,
                    };
                }
            }
        }
        break;
    }
    Ok(decision)
}
