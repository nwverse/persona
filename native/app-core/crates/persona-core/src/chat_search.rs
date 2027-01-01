//! Searchable fields of one hub item and the narrower assistant index (`spec/fixtures/chat-search`).
//! No query, transcript loading, ranking, snippet offsets, IO or clock. The hub supplies injected lines.

#![forbid(unsafe_code)]

use crate::projection_input::Record;
use serde::{Deserialize, Serialize};

// The patterns are fixed protocol rules, never supplied by the caller. Compile each once.
macro_rules! pattern {
    ($pattern:expr) => {{
        static RE: std::sync::LazyLock<regex_lite::Regex> =
            std::sync::LazyLock::new(|| regex_lite::Regex::new($pattern).expect("chat search pattern"));
        &*RE
    }};
}

mod assistant;
mod injected;
mod plain;
mod tool;
mod user;

/// The item itself, not the enclosing fixture case. Ignore unrelated hub fields for rolling upgrades.
#[derive(Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Message>);

#[derive(Deserialize)]
struct Message {
    id: String,
    #[serde(rename = "seq")]
    _seq: i64,
    kind: String,
    role: String,
    text: Option<String>,
    from: Option<String>,
    client_msg_id: Option<String>,
    #[serde(default)]
    withdrawn: bool,
    injected: Option<Record<Injected>>,
    source: Option<Record<Source>>,
    tool_name: Option<String>,
    #[serde(default, deserialize_with = "tool::strings")]
    tool_input: String,
    task: Option<Record<Task>>,
    visualization: Option<Record<Visualization>>,
}

#[derive(Deserialize)]
struct Injected {
    kind: String,
    // Older records may identify an injection without carrying a display line. Never use raw text.
    #[serde(default)]
    line: String,
    detail: Option<String>,
}

#[derive(Deserialize)]
struct Source {
    #[serde(default)]
    kind: String,
}

#[derive(Deserialize)]
struct Task {
    #[serde(default)]
    title: String,
    detail: Option<String>,
    status: Option<String>,
}

#[derive(Deserialize)]
struct Visualization {
    title: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Group {
    Text,
    Quoted,
    Thinking,
    ToolName,
    ToolInput,
    ToolOutput,
    Event,
}

#[derive(Debug, Default, PartialEq, Eq, Serialize)]
pub struct Projection {
    pub fields: Vec<(Group, String)>,
    pub index: Option<String>,
}

impl Projection {
    fn add(&mut self, group: Group, text: &str) {
        if !text.trim().is_empty() {
            self.fields.push((group, text.to_owned()));
        }
    }

    fn add_owned(&mut self, group: Group, text: String) {
        if !text.trim().is_empty() {
            self.fields.push((group, text));
        }
    }

    fn keep(&mut self, text: String) {
        if !text.trim().is_empty() {
            self.index = Some(text);
        }
    }
}

fn lines(parts: &[&str]) -> String {
    let mut parts = parts.iter().copied().filter(|s| !s.trim().is_empty());
    let Some(first) = parts.next() else {
        return String::new();
    };
    let mut out = String::with_capacity(first.len() + parts.clone().map(|s| s.len() + 1).sum::<usize>());
    out.push_str(first);
    for part in parts {
        out.push('\n');
        out.push_str(part);
    }
    out
}

/// Search chat matches the ordered fields, including disclosures. Only the owner's words and
/// assistant replies contribute to the separate index. A valid non-searchable item is not an error.
pub fn project(input: &Input) -> Result<Projection, &'static str> {
    let item = &input.0;
    if item.id.trim().is_empty() || item.kind.trim().is_empty() || item.role.trim().is_empty() {
        return Err("invalid chat item");
    }
    if item.injected.as_ref().is_some_and(|i| i.kind.trim().is_empty()) {
        return Err("invalid message provenance");
    }
    let mut out = Projection::default();
    let text = item.text.as_deref().unwrap_or_default();
    match item.kind.as_str() {
        "text" if item.role == "user" => {
            if let Some(injected) = &item.injected {
                out.add_owned(
                    Group::Event,
                    lines(&[&injected.line, injected.detail.as_deref().unwrap_or_default()]),
                );
            } else {
                user::project(item, text, &mut out);
            }
        }
        "text" => {
            let (visible, reply) = assistant::card_text(text);
            out.add(Group::Text, &visible);
            if item.role == "assistant" {
                out.keep(plain::search_plain(&reply)?);
            }
        }
        "thinking" => out.add(Group::Thinking, text),
        "tool_use" => {
            out.add(Group::ToolInput, text);
            out.add(Group::ToolName, item.tool_name.as_deref().unwrap_or_default());
            out.add(Group::ToolInput, &item.tool_input);
        }
        "tool_result" => out.add(Group::ToolOutput, text),
        "notice" | "recap" => out.add(Group::Event, text),
        "visualization" => {
            if let Some(title) = item.visualization.as_ref().and_then(|v| v.title.as_deref()) {
                out.add(Group::Event, title);
            }
        }
        _ => return Ok(out),
    }
    if let Some(task) = &item.task {
        out.add_owned(
            Group::Event,
            lines(&[
                &task.title,
                task.detail.as_deref().unwrap_or_default(),
                task.status.as_deref().unwrap_or_default(),
            ]),
        );
    }
    // Withdrawn items stay in transcript history and IndexText, but Android has no visible row.
    if item.withdrawn {
        out.fields.clear();
    }
    Ok(out)
}
