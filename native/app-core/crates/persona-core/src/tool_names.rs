//! One tool call, off the UI thread. The request is closed, but a tool's input can be any JSON.
//! This is the shared `tool-names` contract, not a verb table, a renderer or a tool dispatcher.

#![forbid(unsafe_code)]

mod arguments;
mod names;
mod payload;
mod subject;

use serde::de::IntoDeserializer;
use serde::{Deserialize, Deserializer};
use serde_json::Value;

use crate::projection_input::Record;
pub use arguments::Argument;
use names::{humanize, mcp_label, server_name, table_name};

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Operation>);

// Decode the payload directly from the source. An internally tagged enum would buffer
// its fields and round the numbers before we could read their original spelling.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    #[serde(deserialize_with = "check")]
    check: Check,
    #[serde(deserialize_with = "payload::decode")]
    input: Value,
    #[serde(default, deserialize_with = "present")]
    tool: Option<String>,
    #[serde(default, deserialize_with = "present")]
    skipping: Option<Vec<String>>,
}

// Missing optional keys are fine. Explicit nulls and non-string operation tags are not.
fn present<'de, D: Deserializer<'de>, T: Deserialize<'de>>(d: D) -> Result<Option<T>, D::Error> {
    T::deserialize(d).map(Some)
}

fn check<'de, D: Deserializer<'de>>(d: D) -> Result<Check, D::Error> {
    Check::deserialize(String::deserialize(d)?.into_deserializer())
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Check {
    Humanize,
    ServerName,
    TableName,
    McpLabel,
    Subject,
    ToolSubject,
    CommandLine,
    Arguments,
}

#[derive(Debug, Deserialize)]
#[serde(try_from = "Request")]
enum Operation {
    Humanize(String),
    ServerName(String),
    TableName(String),
    McpLabel(String),
    Subject(Value),
    ToolSubject { tool: String, input: Value },
    CommandLine { tool: String, input: Value },
    Arguments { input: Value, skipping: Vec<String> },
}

impl TryFrom<Request> for Operation {
    type Error = &'static str;

    fn try_from(
        Request {
            check,
            input,
            tool,
            skipping,
        }: Request,
    ) -> Result<Self, Self::Error> {
        let name = |value| match value {
            Value::String(s) => Ok(s),
            _ => Err("expected a name"),
        };
        if tool.is_some() != matches!(check, Check::ToolSubject | Check::CommandLine)
            || skipping.is_some() && !matches!(check, Check::Arguments)
        {
            return Err("invalid tool or skipping fields");
        }
        Ok(match check {
            Check::Humanize => Self::Humanize(name(input)?),
            Check::ServerName => Self::ServerName(name(input)?),
            Check::TableName => Self::TableName(name(input)?),
            Check::McpLabel => Self::McpLabel(name(input)?),
            Check::Subject => Self::Subject(input),
            Check::ToolSubject => Self::ToolSubject {
                tool: tool.ok_or("missing tool")?,
                input,
            },
            Check::CommandLine => Self::CommandLine {
                tool: tool.ok_or("missing tool")?,
                input,
            },
            Check::Arguments => Self::Arguments {
                input,
                skipping: skipping.unwrap_or_default(),
            },
        })
    }
}

/// The client owns localization. Keep generated counts and delays distinct from verbatim tool text.
#[derive(Debug, PartialEq, Eq)]
pub enum Projection {
    Absent,
    Text(String),
    Arguments(Vec<Argument>),
    Findings(usize),
    WakeupSeconds(u64),
    Plan,
    PlanStep { step: usize, total: usize, current: String },
}

pub fn project(input: &Input) -> Projection {
    use Projection::{Absent, Text};
    match &*input.0 {
        Operation::Humanize(input) => Text(humanize(input)),
        Operation::ServerName(input) => Text(server_name(input)),
        Operation::TableName(input) => Text(table_name(input).to_owned()),
        Operation::McpLabel(input) => mcp_label(input).map_or(Absent, Text),
        Operation::Subject(input) => Text(arguments::subject(input)),
        Operation::ToolSubject { tool, input } => subject::row(table_name(tool), input),
        Operation::CommandLine { tool, input } => subject::command_line(table_name(tool), input).map_or(Absent, Text),
        Operation::Arguments { input, skipping } => Projection::Arguments(arguments::rows(input, skipping)),
    }
}

/// The English reference representation is only for native parity replay, not production UI copy.
/// An absent label or command encodes as `null`, distinct from an empty subject and from invalid input.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let request = serde_json::from_str(json).map_err(|_| "tool_names: invalid request")?;
    let text = match project(&request) {
        Projection::Absent => return Ok("null".into()),
        Projection::Arguments(rows) => return serde_json::to_string(&rows).map_err(|_| "tool_names: invalid rows"),
        Projection::Text(text) => text,
        Projection::Findings(count) => format!("{count} findings"),
        Projection::WakeupSeconds(s) => match s {
            0..60 => format!("{s} s"),
            60..3600 if s.is_multiple_of(60) => format!("{} min", s / 60),
            60..3600 => format!("{}m {}s", s / 60, s % 60),
            _ => format!("{} hr {} min", s / 3600, s % 3600 / 60),
        },
        Projection::Plan => "Plan".into(),
        Projection::PlanStep { step, total, current } => format!("Step {step} of {total} · {current}"),
    };
    serde_json::to_string(&text).map_err(|_| "tool_names: invalid text")
}
