//! Markdown export of an ordered, already loaded transcript. No history fetching,
//! device clipboard policy, file writing, wall clock or implicit locale.

#![forbid(unsafe_code)]

mod tools;

use std::borrow::Cow;
use std::fmt::Write;

use crate::ids_wire::ClientMsgID;
use crate::projection_input::{Record, Text, web_whitespace, word};
use crate::{compat::CONTEXT_TAGS, forward, state::utc_timestamp, turns};
use serde::Deserialize;
use serde_json::value::RawValue;
use tools::{CallId, Tools};

const INVALID: &str = "chat_export: invalid input";
// A single off-thread host frame. A repeated label or tool output can make Markdown
// much larger than a small request. Fail rather than silently drop part of the file.
pub const MAX_BYTES: usize = 16 * 1024 * 1024;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input<'a> {
    #[serde(borrow, deserialize_with = "retained")]
    items: Vec<Record<Message<'a>>>,
    meta: Record<Meta>,
    words: Record<Words>,
    work: bool,
    partial: bool,
    #[serde(deserialize_with = "word")]
    time: TimeFormat,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum TimeFormat {
    Utc,
    Formatted,
}

impl TimeFormat {
    fn display(&self, ts: Option<&str>) -> Option<String> {
        let ts = ts.filter(|s| !s.is_empty())?;
        match self {
            Self::Formatted => Some(ts.to_owned()),
            Self::Utc => {
                let stamp = turns::timestamp_text(utc_timestamp(ts)?)?;
                Some(stamp[..16].replace('T', " "))
            }
        }
    }
}

#[derive(Deserialize)]
struct Meta {
    title: String,
    agent: String,
    computer: Option<String>,
    folder: Option<String>,
    exported: Option<String>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Words {
    you: String,
    persona: String,
    from: String,
    agent: String,
    computer: String,
    folder: String,
    exported: String,
    thinking: String,
    input: String,
    result: String,
    error: String,
    image: String,
    visualization: String,
    cut: String,
    cut_unknown: String,
    partial: String,
    partial_unknown: Option<String>,
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum Role {
    User,
    System,
    Assistant,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Text,
    Image,
    Notice,
    Visualization,
    Thinking,
    ToolUse,
    ToolResult,
    Fold,
    Recap,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, Eq, Hash, PartialEq)]
struct ItemId(String);

#[derive(Deserialize)]
struct Message<'a> {
    id: ItemId,
    #[serde(deserialize_with = "word")]
    role: Role,
    #[serde(deserialize_with = "word")]
    kind: Kind,
    #[serde(borrow)]
    text: Option<Text<'a>>,
    #[serde(borrow)]
    ts: Option<Text<'a>>,
    from: Option<String>,
    client_msg_id: Option<ClientMsgID>,
    injected: Option<Record<Injection>>,
    visualization: Option<Record<Visualization>>,
    full_size: Option<u64>,
    tool_use_id: Option<CallId>,
    tool_name: Option<String>,
    #[serde(borrow)]
    tool_input: Option<&'a RawValue>,
    #[serde(default)]
    is_error: bool,
    #[serde(default)]
    withdrawn: bool,
}

// Filter once, before partial-history timestamps, duplicate-ID checks and tool
// indices. A withdrawn draft is not a sent message or part of a retained result.
fn retained<'de, D: serde::Deserializer<'de>>(d: D) -> Result<Vec<Record<Message<'de>>>, D::Error> {
    let mut items = Vec::<Record<Message>>::deserialize(d)?;
    items.retain(|m| !m.withdrawn);
    Ok(items)
}

#[derive(Deserialize)]
struct Injection {
    line: Option<String>,
    detail: Option<String>,
}

#[derive(Deserialize)]
struct Visualization {
    title: Option<String>,
    path: Option<String>,
}

fn trim(text: &str) -> &str {
    text.trim_matches(web_whitespace)
}

fn one_line(text: &str) -> Cow<'_, str> {
    let text = trim(text);
    if !text.contains("  ") && !text.contains(|c| c != ' ' && web_whitespace(c)) {
        return Cow::Borrowed(text);
    }
    let mut line = String::with_capacity(text.len());
    for word in text.split(web_whitespace).filter(|s| !s.is_empty()) {
        if !line.is_empty() {
            line.push(' ');
        }
        line.push_str(word);
    }
    Cow::Owned(line)
}

// Preserve the original wire text of quotes, including quotes with a checkpoint.
// Only the system recovery blocks in replaceUserContextBlocks are removed.
fn without_recovery(text: &str) -> Cow<'_, str> {
    if !text.contains("-context") {
        return Cow::Borrowed(text);
    }
    // compatibility.ts recognizes ECMAScript whitespace in both ends of a tag.
    // Match from right to left. If an old envelope has more opens than closes,
    // the last unmatched pair supplies the first close at the shallowest depth.
    let tags = pattern!(&format!(r"<(/?)(?:{})([^<>]*)>", CONTEXT_TAGS.join("|")));
    let tokens: Vec<_> = tags
        .captures_iter(text)
        .filter_map(|m| {
            let full = m.get(0)?;
            let attrs = m.get(2)?.as_str();
            if !m[1].is_empty() {
                trim(attrs).is_empty().then_some((full, None))
            } else {
                ((attrs.is_empty() || attrs.starts_with(web_whitespace)) && !attrs.ends_with('/'))
                    .then_some((full, Some(attrs)))
            }
        })
        .collect();
    let mut closes = Vec::new();
    let mut last_pair = None;
    let mut pairs = Vec::new();
    for (tag, attrs) in tokens.into_iter().rev() {
        let Some(attrs) = attrs else {
            closes.push(tag.end());
            continue;
        };
        last_pair = closes.pop().or(last_pair);
        if let Some(end) = last_pair {
            pairs.push((tag.start(), end, attrs));
        }
    }
    let mut previous = 0;
    let mut scanned = 0;
    let mut result = String::new();
    for (start, end, attrs) in pairs.into_iter().rev() {
        if start < scanned {
            continue;
        }
        scanned = end;
        let mut kind = None;
        let mut title = None;
        let mut checkpoint = false;
        let mut url = false;
        for m in pattern!(r#"(\w+)="([^"]*)""#).captures_iter(attrs) {
            match &m[1] {
                "kind" => kind = Some(forward::decode(&m[2])),
                "title" => title = Some(forward::decode(&m[2])),
                "checkpoint" => checkpoint = !trim(&forward::decode(&m[2])).is_empty(),
                "url" => url = true,
                _ => (),
            }
        }
        // i18n-ignore: legacy wire titles, not display strings.
        let legacy = matches!(kind.as_deref(), None | Some("context"))
            && checkpoint
            && !url
            && matches!(
                title.as_deref(),
                None | Some("Compaction recovery" | "压缩恢复块" | "圧縮後の復元")
            );
        if kind.as_deref() == Some("compaction-recovery") || legacy {
            result.push_str(&text[previous..start]);
            previous = scanned;
        }
    }
    if previous == 0 {
        return Cow::Borrowed(text);
    }
    result.push_str(&text[previous..]);
    Cow::Owned(result)
}

impl Message<'_> {
    fn server_cut(&self) -> bool {
        self.full_size.unwrap_or_default() > 0
    }

    fn call(&self) -> Option<&CallId> {
        self.tool_use_id.as_ref().filter(|id| !id.0.is_empty())
    }

    fn text(&self) -> &str {
        self.text.as_ref().map_or("", |s| &s.0)
    }

    fn timestamp(&self) -> Option<&str> {
        self.ts.as_ref().map(|s| s.0.as_ref())
    }

    fn prose(&self, words: &Words) -> Cow<'_, str> {
        let raw = self.text();
        let body = if self.role == Role::User && self.kind == Kind::Text {
            without_recovery(raw)
        } else {
            Cow::Borrowed(raw)
        };
        if let Cow::Borrowed(text) = body
            && !self.server_cut()
        {
            return Cow::Borrowed(trim(text));
        }
        let mut body = trim(&body).to_owned();
        if self.server_cut() {
            if !body.is_empty() {
                body.push_str("\n\n");
            }
            write!(body, "_{}_", words.cut_unknown).unwrap();
        }
        Cow::Owned(body)
    }

    fn user_body(&self, words: &Words) -> Cow<'_, str> {
        if self.kind == Kind::Image {
            return Cow::Owned(format!("_[{}]_", words.image));
        }
        if let Some(injected) = &self.injected {
            let mut parts = [injected.line.as_deref(), injected.detail.as_deref()]
                .into_iter()
                .flatten()
                .map(trim)
                .filter(|s| !s.is_empty());
            let first = parts.next().unwrap_or_default();
            return match parts.next() {
                Some(last) => Cow::Owned(format!("{first}\n\n{last}")),
                None => Cow::Borrowed(first),
            };
        }
        self.prose(words)
    }

    fn visualization(&self, words: &Words) -> String {
        let name = self.visualization.as_ref().and_then(|v| {
            v.title.as_deref().map(trim).filter(|s| !s.is_empty()).or_else(|| {
                v.path
                    .as_deref()?
                    .trim_end_matches(['/', '\\'])
                    .rsplit(['/', '\\'])
                    .next()
            })
        });
        match name {
            Some(s) if !s.is_empty() => format!("_[{}: {s}]_", words.visualization),
            _ => format!("_[{}]_", words.visualization),
        }
    }
}

#[derive(PartialEq, Eq)]
enum Speaker<'a> {
    Agent,
    User { label: Cow<'a, str>, message: &'a str },
}

impl Input<'_> {
    fn header(&self) -> Result<String, &'static str> {
        let (m, w) = (&self.meta, &self.words);
        let mut out = format!("# {}\n\n", one_line(&m.title));
        for (word, value) in [
            (&w.agent, Some(m.agent.as_str())),
            (&w.computer, m.computer.as_deref()),
            (&w.folder, m.folder.as_deref()),
            (&w.exported, m.exported.as_deref()),
        ] {
            if let Some(v) = value.map(trim).filter(|s| !s.is_empty()) {
                writeln!(out, "- {word}: {v}").unwrap();
            }
        }
        out.push('\n');
        if self.partial {
            // Use the first usable instant in retained order, even on omitted work.
            let first = self.items.iter().find_map(|m| self.time.display(m.timestamp()));
            let warning = match first {
                Some(at) => w.partial.replacen("{from}", &at, 1),
                None => w.partial_unknown.clone().ok_or(INVALID)?,
            };
            writeln!(out, "> {warning}\n").unwrap();
        }
        Ok(out)
    }

    fn markdown(&self) -> Result<String, &'static str> {
        let w = &self.words;
        let mut out = self.header()?;
        let mut tools = Tools::new(&self.items, self.work)?;
        let mut block = String::new();
        let mut previous = None;
        for item in &self.items {
            if out.len() > MAX_BYTES {
                return Err(INVALID);
            }
            if matches!(item.kind, Kind::Fold | Kind::Recap) {
                continue;
            }
            let (speaker, body) = if item.role == Role::User
                && (item.kind == Kind::Text || item.kind == Kind::Image && item.call().is_none())
            {
                let body = item.user_body(w);
                if body.is_empty() {
                    continue;
                }
                let label = if item.injected.is_some() {
                    Cow::Borrowed(w.persona.as_str())
                } else if let Some(name) = item.from.as_deref().filter(|s| !s.is_empty()) {
                    Cow::Owned(w.from.replacen("{name}", name, 1))
                } else {
                    Cow::Borrowed(w.you.as_str())
                };
                let message = item
                    .client_msg_id
                    .as_ref()
                    .map_or(item.id.0.as_str(), ClientMsgID::as_str);
                (Speaker::User { label, message }, body)
            } else if item.kind == Kind::Notice || item.role == Role::System {
                let line = trim(item.text());
                if !line.is_empty() {
                    previous = None;
                    writeln!(out, "_{}_\n", pattern!(r"\n+").replace_all(line, " ")).unwrap();
                }
                continue;
            } else {
                let body = match item.kind {
                    Kind::Text => item.prose(w),
                    Kind::Image if item.call().is_none() => Cow::Owned(format!("_[{}]_", w.image)),
                    Kind::Visualization => Cow::Owned(item.visualization(w)),
                    _ if self.work => {
                        tools.block(item, w, &mut block)?;
                        Cow::Borrowed(block.as_str())
                    }
                    _ => continue,
                };
                (Speaker::Agent, body)
            };
            if body.is_empty() {
                continue;
            }
            if previous.as_ref() != Some(&speaker) {
                let label = match &speaker {
                    Speaker::User { label, .. } => label.as_ref(),
                    Speaker::Agent => &self.meta.agent,
                };
                write!(out, "## {label}").unwrap();
                if let Some(at) = self.time.display(item.timestamp()) {
                    write!(out, " · {at}").unwrap();
                }
                out.push_str("\n\n");
                previous = Some(speaker);
            }
            out.push_str(&body);
            out.push_str("\n\n");
        }
        out.truncate(out.trim_end_matches(web_whitespace).len());
        out.push('\n');
        Ok(out)
    }
}

/// A JSON string on success, including the final newline. The host supplies all human words.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > MAX_BYTES {
        return Err(INVALID);
    }
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let output = serde_json::to_string(&input.markdown()?).map_err(|_| "chat_export: invalid result")?;
    (output.len() < MAX_BYTES).then_some(output).ok_or(INVALID)
}
