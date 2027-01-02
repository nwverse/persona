//! Read-only projection of onboardpreset.Preview. The manager alone owns the feature gate and commits.

use std::borrow::Cow;

use serde::de::{SeqAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};

use crate::projection_input::{Record, encode_sized, escape_json, replay_record, word};

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Scenario {
    Daily,
    Development,
    MultiMachine,
    ReadOnly,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq, Serialize)]
enum Preference {
    #[serde(rename = "assistant.task_workspace_preference")]
    Workspace,
    #[serde(rename = "assistant.auto_supervision_mode")]
    Supervision,
    #[serde(rename = "assistant.autopull_idle_directions")]
    Autopull,
    #[serde(other)]
    Other,
}

#[derive(Deserialize, Default)]
#[serde(rename_all = "snake_case")]
enum ValueKind {
    Text,
    Boolean,
    #[default]
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct StoredValue<'a> {
    #[serde(default, deserialize_with = "word")]
    kind: ValueKind,
    #[serde(default, borrow)]
    text: Cow<'a, str>,
    #[serde(default)]
    boolean: bool,
}

#[derive(Clone, Copy, Eq, PartialEq, Serialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
enum Value<'a> {
    Text { text: &'a str },
    Boolean { boolean: bool },
}

impl StoredValue<'_> {
    // The old preview wire omits false. Unlike conditional apply, it cannot request an unset.
    fn read(&self) -> Option<Value<'_>> {
        match self.kind {
            ValueKind::Text if !self.text.is_empty() && !self.boolean => Some(Value::Text { text: &self.text }),
            ValueKind::Boolean if self.text.is_empty() => Some(Value::Boolean { boolean: self.boolean }),
            _ => None,
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Setting<'a> {
    #[serde(deserialize_with = "word")]
    key: Preference,
    #[serde(borrow)]
    value: Record<StoredValue<'a>>,
}

impl Setting<'_> {
    // Stored values need a known representation, but an override must also belong to its key.
    fn requested(&self) -> Option<Value<'_>> {
        let value = self.value.read()?;
        match (self.key, value) {
            (
                Preference::Workspace,
                Value::Text {
                    text: "prefer-existing" | "prefer-new",
                },
            )
            | (
                Preference::Supervision,
                Value::Text {
                    text: "all" | "outcomes" | "off",
                },
            )
            | (Preference::Autopull, Value::Boolean { .. }) => Some(value),
            _ => None,
        }
    }
}

impl Preference {
    fn slot(self) -> Option<usize> {
        match self {
            Self::Workspace => Some(0),
            Self::Supervision => Some(1),
            Self::Autopull => Some(2),
            Self::Other => None,
        }
    }
}

// Stored snapshots are last-write-wins. Overrides reject duplicates and unknown
// keys, but only after the feature gate. Decode even displaced or invalid entries.
#[derive(Default)]
struct Settings<'a> {
    slots: [Option<Record<Setting<'a>>>; 3],
    invalid_override: bool,
}

impl<'de: 'a, 'a> Deserialize<'de> for Settings<'a> {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        struct Entries;
        impl<'de> Visitor<'de> for Entries {
            type Value = Settings<'de>;

            fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                f.write_str("an array of preference records")
            }

            fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Self::Value, A::Error> {
                let mut result = Settings::default();
                while let Some(entry) = seq.next_element::<Record<Setting<'de>>>()? {
                    if let Some(index) = entry.key.slot() {
                        result.invalid_override |= result.slots[index].replace(entry).is_some();
                    } else {
                        result.invalid_override = true;
                    }
                }
                Ok(result)
            }
        }
        d.deserialize_seq(Entries)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot<'a> {
    #[serde(deserialize_with = "word")]
    preset: Scenario,
    #[serde(default)]
    enabled: bool,
    #[serde(default, borrow)]
    before: Settings<'a>,
    #[serde(default, borrow)]
    request_changes: Settings<'a>,
}

#[derive(Serialize)]
struct Difference<'a> {
    key: Preference,
    #[serde(skip_serializing_if = "Option::is_none")]
    before: Option<Value<'a>>,
    after: Value<'a>,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Refusal {
    Invalid,
    Unavailable,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Preview<'a> {
    Changes(Vec<Difference<'a>>),
    Error(Refusal),
}

impl Snapshot<'_> {
    fn preview(&self) -> Preview<'_> {
        use Preview::Error;
        use Refusal::{Invalid, Unavailable};
        if !self.enabled {
            return Error(Unavailable);
        }
        let (workspace, supervision) = match self.preset {
            Scenario::Daily => ("prefer-existing", "outcomes"),
            Scenario::Development => ("prefer-new", "outcomes"),
            Scenario::MultiMachine => ("prefer-new", "all"),
            Scenario::ReadOnly => ("prefer-existing", "off"),
            Scenario::Unknown => return Error(Invalid),
        };
        // The catalog fixes both the allowlist and the diff order, independent of either input order.
        let mut settings = [
            (Preference::Workspace, Value::Text { text: workspace }),
            (Preference::Supervision, Value::Text { text: supervision }),
            (Preference::Autopull, Value::Boolean { boolean: false }),
        ];
        if self.request_changes.invalid_override {
            return Error(Invalid);
        }
        for (slot, (_, after)) in self.request_changes.slots.iter().zip(&mut settings) {
            if let Some(change) = slot {
                let Some(value) = change.requested() else {
                    return Error(Invalid);
                };
                *after = value;
            }
        }
        let mut changes = Vec::new();
        for (slot, (key, after)) in self.before.slots.iter().zip(settings) {
            let before = match slot {
                None => None,
                Some(stored) => match stored.value.read() {
                    None => return Error(Unavailable),
                    Some(value) if value == after => continue,
                    value => value,
                },
            };
            changes.push(Difference { key, before, after });
        }
        Preview::Changes(changes)
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "onboard_presets: invalid input";
    let snapshot: Snapshot<'_> = replay_record(json).ok_or(INVALID)?;
    let preview = snapshot.preview();
    let size = match &preview {
        Preview::Error(_) => 24,
        Preview::Changes(changes) => {
            14 + changes
                .iter()
                .map(|change| {
                    110 + match change.before {
                        Some(Value::Text { text }) => 37 + text.len(),
                        Some(Value::Boolean { .. }) => 44,
                        None => 0,
                    }
                })
                .sum::<usize>()
        }
    };
    encode_sized(&preview, size).map(escape_json).ok_or(INVALID)
}
