//! Read-only projection of onboardpreset.Preview. The manager alone owns the feature gate and commits.

use serde::{Deserialize, Serialize};

use crate::projection_input::{Record, escape_json, replay_record, word};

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
struct StoredValue {
    #[serde(default, deserialize_with = "word")]
    kind: ValueKind,
    #[serde(default)]
    text: String,
    #[serde(default)]
    boolean: bool,
}

#[derive(Clone, Copy, Eq, PartialEq, Serialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
enum Value<'a> {
    Text { text: &'a str },
    Boolean { boolean: bool },
}

impl StoredValue {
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
struct Setting {
    #[serde(deserialize_with = "word")]
    key: Preference,
    value: Record<StoredValue>,
}

impl Setting {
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

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    #[serde(deserialize_with = "word")]
    preset: Scenario,
    #[serde(default)]
    enabled: bool,
    #[serde(default)]
    before: Vec<Record<Setting>>,
    #[serde(default)]
    request_changes: Vec<Record<Setting>>,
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

impl Snapshot {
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
        let mut overridden = [false; 3];
        for change in &self.request_changes {
            let Some(index) = settings.iter().position(|(key, _)| *key == change.key) else {
                return Error(Invalid);
            };
            let Some(value) = change.requested() else {
                return Error(Invalid);
            };
            if overridden[index] {
                return Error(Invalid);
            }
            overridden[index] = true;
            settings[index].1 = value;
        }
        let mut changes = Vec::new();
        for (key, after) in settings {
            let before = match self.before.iter().rfind(|s| s.key == key) {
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
    let snapshot: Snapshot = replay_record(json).ok_or(INVALID)?;
    serde_json::to_string(&snapshot.preview())
        .map(escape_json)
        .map_err(|_| INVALID)
}
