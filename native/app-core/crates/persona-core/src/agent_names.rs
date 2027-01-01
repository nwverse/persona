//! Product names for coding agents. A session without a kind is the original default agent;
//! a historical usage row without a kind was never attributed to an agent.

#![forbid(unsafe_code)]

use std::borrow::Cow;

use serde::Deserialize;

use crate::projection_input::{Record, web_whitespace, word};

/// Display vocabulary, not launcher identity. Preserve the reported spelling of an unknown kind.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum AgentKind<'a> {
    Claude,
    Codex,
    TraeX,
    TraeCli,
    Trae,
    OpenCode,
    Pi,
    Omp,
    Gemini,
    Cursor,
    Unknown(&'a str),
}

impl<'a> AgentKind<'a> {
    fn known(id: &str, reported: &'a str) -> Self {
        match id {
            "claude" => Self::Claude,
            "codex" => Self::Codex,
            "traex" => Self::TraeX,
            "traecli" => Self::TraeCli,
            "trae" => Self::Trae,
            "opencode" => Self::OpenCode,
            "pi" => Self::Pi,
            "omp" => Self::Omp,
            "gemini" => Self::Gemini,
            "cursor" => Self::Cursor,
            _ => Self::Unknown(reported),
        }
    }

    /// Web `agentName` without live descriptors. Only aliases, not arbitrary IDs, fold separators.
    pub fn parse(raw: &'a str) -> Self {
        let reported = raw.trim_matches(web_whitespace);
        let lower = lowercase(reported);
        match compact(&lower, web_whitespace).as_ref() {
            "claudecode" => Self::Claude,
            "codexcli" => Self::Codex,
            "geminicli" => Self::Gemini,
            "cursoragent" => Self::Cursor,
            "piweb" => Self::Pi,
            "traex" => Self::TraeX,
            "traecli" => Self::TraeCli,
            _ if reported.is_empty() => Self::Claude,
            _ => Self::known(&lower, reported),
        }
    }

    pub fn name(self) -> &'a str {
        match self {
            Self::Claude => "Claude Code",
            Self::Codex => "Codex",
            Self::TraeX | Self::TraeCli => "TRAE CLI",
            Self::Trae => "TRAE",
            Self::OpenCode => "opencode",
            Self::Pi => "pi",
            Self::Omp => "Oh My Pi",
            Self::Gemini => "Gemini CLI",
            Self::Cursor => "Cursor",
            Self::Unknown(raw) => raw,
        }
    }
}

// Most stored IDs are already lowercase and unseparated. Keep whole-string
// Unicode casing and each reader's own whitespace rules for the other spellings.
fn lowercase(raw: &str) -> Cow<'_, str> {
    if raw.bytes().all(|b| b.is_ascii() && !b.is_ascii_uppercase()) {
        Cow::Borrowed(raw)
    } else {
        Cow::Owned(raw.to_lowercase())
    }
}

fn compact(id: &str, whitespace: impl Fn(char) -> bool) -> Cow<'_, str> {
    let separator = |c| matches!(c, '.' | '-' | '_') || whitespace(c);
    let Some(first) = id.find(separator) else {
        return Cow::Borrowed(id);
    };
    let mut compact = String::with_capacity(id.len());
    compact.push_str(&id[..first]);
    compact.extend(id[first..].chars().filter(|&c| !separator(c)));
    Cow::Owned(compact)
}

/// The two usage readers keep the original ID on fallback, including whitespace. Limit both
/// to the shared product catalog: an app's additional local artwork is not a shared name.
#[derive(Clone, Copy, Default, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Reader {
    #[default]
    Session,
    AppleUsage,
    AndroidUsage,
}

impl Reader {
    pub fn name(self, raw: &str) -> Option<&str> {
        use AgentKind::*;
        let kind = match self {
            Self::Session => AgentKind::parse(raw),
            _ if raw.is_empty() => return None,
            Self::AndroidUsage => match lowercase(raw).as_ref() {
                "trae-cli" | "trae_cli" => TraeCli,
                // UsageCalendarData passes these two lower-case product names through verbatim.
                "opencode" | "pi" => return Some(raw),
                id => AgentKind::known(id, raw),
            },
            Self::AppleUsage => {
                let lower = lowercase(raw);
                let product = lower.split('·').find(|part| !part.is_empty()).unwrap_or(&lower);
                match compact(
                    product.trim_matches(|c: char| c.is_whitespace() || c == '\u{200b}'),
                    char::is_whitespace,
                )
                .as_ref()
                {
                    "claudecode" => Claude,
                    "codexcli" | "openai" => Codex,
                    "geminicli" => Gemini,
                    "cursoragent" => Cursor,
                    "piweb" => Pi,
                    "traeagent" => TraeCli,
                    "trae" if lower.trim_matches(|c: char| c.is_whitespace() || c == '\u{200b}') != "trae" => TraeCli,
                    "omp" if lower != "omp" => Unknown(raw),
                    id => AgentKind::known(id, raw),
                }
            }
        };
        Some(kind.name())
    }

    pub fn names(self, kinds: &[String]) -> Vec<Option<&str>> {
        kinds.iter().map(|kind| self.name(kind)).collect()
    }
}

fn nonblank(text: Option<&str>) -> Option<&str> {
    text.map(|s| s.trim_matches(web_whitespace)).filter(|s| !s.is_empty())
}

/// A descriptor's display name wins. A runtime label is only a fallback for unknown agents.
pub fn session_name<'a>(kind: &'a str, label: Option<&'a str>, display_name: Option<&'a str>) -> &'a str {
    nonblank(display_name).unwrap_or_else(|| match AgentKind::parse(kind) {
        AgentKind::Unknown(raw) => nonblank(label).unwrap_or(raw),
        known => known.name(),
    })
}

#[derive(Deserialize)]
#[serde(transparent)]
struct Kind<'a>(#[serde(borrow)] Cow<'a, str>);

#[derive(Deserialize)]
#[serde(untagged, deny_unknown_fields)]
enum Request<'a> {
    Single {
        #[serde(default, deserialize_with = "word")]
        reader: Reader,
        #[serde(borrow)]
        kind: Cow<'a, str>,
        label: Option<String>,
        display_name: Option<String>,
    },
    Batch {
        #[serde(default, deserialize_with = "word")]
        reader: Reader,
        #[serde(borrow)]
        kinds: Vec<Kind<'a>>,
    },
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "agent_names: invalid input";
    let request: Record<Request<'_>> = serde_json::from_str(json).map_err(|_| INVALID)?;
    match &*request {
        Request::Single {
            reader: Reader::Session,
            kind,
            label,
            display_name,
        } => serde_json::to_string(session_name(kind, label.as_deref(), display_name.as_deref())),
        Request::Single {
            reader,
            kind,
            label: None,
            display_name: None,
        } => serde_json::to_string(&reader.name(kind)),
        Request::Single { .. } => return Err(INVALID),
        Request::Batch { reader, kinds } => {
            let names: Vec<_> = kinds.iter().map(|k| reader.name(&k.0)).collect();
            serde_json::to_string(&names)
        }
    }
    .map_err(|_| "agent_names: invalid result")
}
