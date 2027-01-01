//! Read-only preference snapshots. Resolution and drift have deliberately different disabled paths.

#![forbid(unsafe_code)]

use std::collections::BTreeSet;

use serde::{Deserialize, Deserializer, Serialize};

use crate::projection_input::{Record, word};

pub const MAX_PREFERENCES: usize = 64;
const MAX_REQUEST_BYTES: usize = 64 << 10;

#[derive(Clone, Copy, Debug, Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "kebab-case")]
pub enum Policy {
    AccountOnly,
    #[default]
    #[serde(alias = "")]
    DeviceOnly,
    FollowAccount,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Source {
    Account,
    Device,
    Default,
    None,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Reason {
    PrefScopeDisabled,
    AccountOnly,
    AccountOnlyDefault,
    DeviceOnly,
    DeviceOnlyDefault,
    FollowAccount,
    FollowAccountDeviceFallback,
    FollowAccountDefault,
    AccountDeviceConflict,
    NoValue,
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
pub enum Key {
    #[serde(rename = "device.theme")]
    Theme,
    #[serde(rename = "device.language")]
    Language,
    #[serde(rename = "device.text_size")]
    TextSize,
    #[serde(rename = "device.settings_scroll_mode")]
    SettingsScrollMode,
}

#[derive(Clone, Copy, Debug, Default, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Value {
    #[default]
    #[serde(rename = "")]
    Missing,
    System,
    Light,
    Dark,
    En,
    #[serde(rename = "zh-Hans")]
    ZhHans,
    Ja,
    Small,
    Standard,
    Large,
    On,
    Off,
    #[serde(other)]
    Unknown,
}

impl Key {
    fn supports(self, value: Value) -> bool {
        use Value::*;
        value == Missing
            || match self {
                Self::Theme => matches!(value, System | Light | Dark),
                Self::Language => matches!(value, System | En | ZhHans | Ja),
                Self::TextSize => matches!(value, Small | Standard | Large),
                Self::SettingsScrollMode => matches!(value, On | Off),
            }
    }
}

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Preference(Record<Snapshot>);

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    // Keep the original spelling for duplicate detection before validating individual keys.
    #[serde(default)]
    key: String,
    #[serde(default, deserialize_with = "word")]
    policy: Policy,
    #[serde(default, deserialize_with = "word")]
    account_value: Value,
    #[serde(default, deserialize_with = "word")]
    device_value: Value,
    #[serde(default, deserialize_with = "word")]
    default_value: Value,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
pub struct Resolution {
    pub key: Key,
    pub effective_value: Value,
    pub source: Source,
    pub reason: Reason,
}

#[derive(Debug, Eq, PartialEq, Serialize)]
pub struct DriftEntry {
    #[serde(flatten)]
    pub resolution: Resolution,
    pub account_value: Value,
    pub device_value: Value,
}

fn validate_list(preferences: &[Preference]) -> Result<(), &'static str> {
    if preferences.len() > MAX_PREFERENCES {
        return Err("pref_scope: too many preferences");
    }
    // Only four keys can resolve. Check those short lists without a tree, but
    // preserve duplicate-before-value errors and bounded work on longer invalid lists.
    let duplicate = if preferences.len() <= 4 {
        preferences
            .iter()
            .enumerate()
            .any(|(i, p)| preferences[..i].iter().any(|q| q.0.key == p.0.key))
    } else {
        let mut seen = BTreeSet::new();
        preferences.iter().any(|p| !seen.insert(&p.0.key))
    };
    if duplicate {
        return Err("pref_scope: duplicate key");
    }
    Ok(())
}

impl Snapshot {
    fn validated_key(&self) -> Result<Key, &'static str> {
        use serde::de::value::{Error, StrDeserializer};
        let key =
            Key::deserialize(StrDeserializer::<Error>::new(&self.key)).map_err(|_| "pref_scope: unsupported key")?;
        if !key.supports(self.device_value) {
            return Err("pref_scope: invalid device value");
        }
        if !key.supports(self.default_value) {
            return Err("pref_scope: invalid default value");
        }
        Ok(key)
    }

    fn differs(&self) -> bool {
        self.account_value != Value::Missing
            && self.device_value != Value::Missing
            && self.account_value != self.device_value
    }
}

pub fn resolve(enabled: bool, preference: &Preference) -> Result<Resolution, &'static str> {
    let p = &preference.0;
    let key = p.validated_key()?;
    let selected = |effective_value, source, reason| Resolution {
        key,
        effective_value,
        source,
        reason,
    };
    let fallback = |reason| {
        if p.default_value == Value::Missing {
            selected(Value::Missing, Source::None, Reason::NoValue)
        } else {
            selected(p.default_value, Source::Default, reason)
        }
    };
    let device = |reason, default_reason| {
        if p.device_value == Value::Missing {
            fallback(default_reason)
        } else {
            selected(p.device_value, Source::Device, reason)
        }
    };
    if !enabled {
        return Ok(device(Reason::PrefScopeDisabled, Reason::PrefScopeDisabled));
    }
    Ok(match p.policy {
        Policy::Unknown => return Err("pref_scope: invalid policy"),
        _ if !key.supports(p.account_value) => return Err("pref_scope: invalid account value"),
        Policy::AccountOnly if p.account_value == Value::Missing => fallback(Reason::AccountOnlyDefault),
        Policy::AccountOnly => selected(p.account_value, Source::Account, Reason::AccountOnly),
        Policy::DeviceOnly => device(Reason::DeviceOnly, Reason::DeviceOnlyDefault),
        Policy::FollowAccount if p.account_value == Value::Missing => {
            device(Reason::FollowAccountDeviceFallback, Reason::FollowAccountDefault)
        }
        Policy::FollowAccount => {
            let reason = if p.differs() {
                Reason::AccountDeviceConflict
            } else {
                Reason::FollowAccount
            };
            selected(p.account_value, Source::Account, reason)
        }
    })
}

pub fn resolve_all(enabled: bool, preferences: &[Preference]) -> Result<Vec<Resolution>, &'static str> {
    validate_list(preferences)?;
    preferences.iter().map(|p| resolve(enabled, p)).collect()
}

pub fn drift(enabled: bool, preferences: &[Preference]) -> Result<Vec<DriftEntry>, &'static str> {
    let mut entries = Vec::new();
    if !enabled {
        return Ok(entries);
    }
    validate_list(preferences)?;
    for p in preferences {
        // Even an equal pair must be valid. Policies affect selection, not which pairs differ.
        let resolution = resolve(true, p)?;
        if p.0.differs() {
            entries.push(DriftEntry {
                resolution,
                account_value: p.0.account_value,
                device_value: p.0.device_value,
            });
        }
    }
    Ok(entries)
}

#[derive(Default, Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    #[default]
    Resolve,
    ResolveAll,
    Drift,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    #[serde(default, deserialize_with = "word")]
    operation: Operation,
    #[serde(default)]
    enabled: bool,
    #[serde(default, deserialize_with = "present")]
    preference: Option<Preference>,
    #[serde(default, deserialize_with = "present")]
    preferences: Option<Vec<Preference>>,
}

fn present<'de, D: Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<Option<T>, D::Error> {
    T::deserialize(d).map(Some)
}

#[derive(Serialize)]
struct Report<T> {
    items: Vec<T>,
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "pref_scope: invalid request";
    if json.len() > MAX_REQUEST_BYTES {
        return Err("pref_scope: oversized request");
    }
    let request: Record<Request> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let enabled = request.enabled;
    match (&request.operation, &request.preference, &request.preferences) {
        (Operation::Resolve, Some(p), None) => serde_json::to_string(&resolve(enabled, p)?),
        (Operation::ResolveAll, None, Some(p)) => serde_json::to_string(&Report {
            items: resolve_all(enabled, p)?,
        }),
        (Operation::Drift, None, Some(p)) => serde_json::to_string(&Report {
            items: drift(enabled, p)?,
        }),
        _ => return Err(INVALID),
    }
    .map_err(|_| "pref_scope: invalid result")
}
