//! Offline provider-link conversion for host parity. Never follows an endpoint, looks
//! up a key, or persists a draft. Errors crossing a binding are always constant strings.

#![forbid(unsafe_code)]

mod codec;
mod draft;
mod encode;
mod validate;

use serde::{Deserialize, Serialize};

use crate::projection_input::{record, replay_request, web_whitespace};

const INVALID: &str = "provider_import_link: invalid input";
const MAX_LINK: usize = 32 * 1024;
const MAX_JSON: usize = 24 * 1024;
const MAX_KEY: usize = 4096;
const MAX_URL: usize = 2048;
const MAX_MODELS: usize = 256;
const MAX_ID: usize = 256;
const MAX_NAME: usize = 60;

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Encode,
    Links,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Paste<'a> {
    #[serde(borrow)]
    text: std::borrow::Cow<'a, str>,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq, Serialize)]
enum Protocol {
    #[serde(rename = "anthropic-messages")]
    Messages,
    #[serde(rename = "openai-responses")]
    Responses,
    #[serde(rename = "openai-chat")]
    Chat,
    #[serde(rename = "google-generative-ai")]
    Google,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
enum Effort {
    Minimal,
    Low,
    Medium,
    High,
    Xhigh,
    Max,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
enum LinkKind {
    Custom,
    Builtin,
    Preset,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
enum ProviderKind {
    Launcher,
    Api,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "lowercase")]
enum Api {
    Messages,
    Responses,
    Chat,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Default, Deserialize, Eq, PartialEq, Serialize)]
enum Method {
    #[default]
    #[serde(rename = "apiKey")]
    ApiKey,
    #[serde(rename = "none")]
    None,
    #[serde(rename = "oauth")]
    OAuth,
}

#[derive(Clone, Copy, Serialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum NoteCode {
    Unrecognized,
    LinkInvalid,
    LinkTooLong,
    LinkVersion,
    LinkField,
    CindyKind,
    CindyAuth,
    CindyEndpoint,
    CindyRequestPath,
    HeaderUnreadable,
    NoKey,
    KeyShell,
    UrlShell,
}

#[derive(Serialize, PartialEq)]
struct Note {
    code: NoteCode,
    #[serde(skip_serializing_if = "String::is_empty")]
    name: String,
}

impl Note {
    fn new(code: NoteCode) -> Self {
        Self {
            code,
            name: String::new(),
        }
    }

    fn named(code: NoteCode, name: impl Into<String>) -> Self {
        Self {
            code,
            name: name.into(),
        }
    }

    fn invalid(path: impl Into<String>) -> Self {
        Self::named(NoteCode::LinkInvalid, path)
    }
}

fn trim(text: &str) -> &str {
    text.trim_matches(web_whitespace)
}

fn units(text: &str) -> usize {
    text.encode_utf16().count()
}

/// A non-shareable provider returns a null payload. A refused paste returns notes
/// and no draft. Neither is a malformed replay request (the binding error sentinel).
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let (operation, input) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Encode => encode::project(input),
        Operation::Links => {
            let paste: Paste = record(input).ok_or(INVALID)?;
            let text = paste.text.strip_prefix('\u{feff}').unwrap_or(&paste.text).trim();
            let parsed = codec::payload(text).and_then(|obj| validate::check(&obj).map(draft::convert));
            serde_json::to_string(&parsed.unwrap_or_else(draft::Import::refused)).map_err(|_| INVALID)
        }
    }
}
