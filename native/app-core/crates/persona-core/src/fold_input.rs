//! One unfolded run. Only the envelope is closed: transcript items and tool arguments can grow.

use std::collections::BTreeMap;

use serde::Deserialize;
use serde_json::Value;

use crate::projection_input::Record;

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Run>);

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Run {
    items: Vec<Record<Item>>,
}

#[derive(Debug, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
enum Item {
    ToolUse(Call),
    ToolResult(ToolResult),
    #[serde(other)]
    Other,
}

#[derive(Debug, Deserialize, PartialEq, Eq, PartialOrd, Ord)]
struct CallId(String);

// A derived, externally tagged enum would accept {"Edit": null} as the tool name, too.
#[derive(Debug, Deserialize)]
#[serde(from = "String")]
pub(super) enum Tool {
    Edit,
    Write,
    MultiEdit,
    WebFetch,
    WebSearch,
    Other,
}

impl From<String> for Tool {
    fn from(name: String) -> Self {
        match name.as_str() {
            "Edit" => Self::Edit,
            "Write" => Self::Write,
            "MultiEdit" => Self::MultiEdit,
            "WebFetch" => Self::WebFetch,
            "WebSearch" => Self::WebSearch,
            _ => Self::Other,
        }
    }
}

#[derive(Debug, Deserialize)]
struct Call {
    tool_use_id: Option<CallId>,
    tool_name: Option<Tool>,
    // proto.Item.ToolInput is raw JSON. Only the tools that read named arguments need an object.
    #[serde(default)]
    tool_input: Value,
}

#[derive(Debug, Deserialize)]
pub(super) struct ToolResult {
    tool_use_id: Option<CallId>,
    is_error: Option<bool>,
    pub text: Option<String>,
    pub full_size: Option<u64>,
}

// The hub checks the last result for an edit but indexes only successful results for web calls.
#[derive(PartialEq)]
pub(super) enum Results {
    Last,
    LastSuccess,
}

impl Input {
    pub(super) fn successful_calls(&self, policy: Results) -> impl Iterator<Item = (&Tool, &Value, &ToolResult)> {
        let mut results = BTreeMap::new();
        for item in &self.0.items {
            if let Item::ToolResult(result) = &**item
                && let Some(id) = &result.tool_use_id
                && !id.0.is_empty()
                && (policy == Results::Last || result.is_error != Some(true))
            {
                results.insert(id, result);
            }
        }
        self.0.items.iter().filter_map(move |item| {
            let Item::ToolUse(call) = &**item else { return None };
            let result = *results.get(call.tool_use_id.as_ref()?)?;
            (result.is_error != Some(true)).then_some((call.tool_name.as_ref()?, &call.tool_input, result))
        })
    }
}
