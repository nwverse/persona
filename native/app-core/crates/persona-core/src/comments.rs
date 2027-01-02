//! Leading message blocks shared by the composer and the sent-message reader. No
//! Markdown rendering, local draft identities, attachment storage or link handling.

#![forbid(unsafe_code)]

mod read;
mod write;

use crate::projection_input::{Record, optional_record, record, replay_request, web_whitespace};
use serde::{Deserialize, Serialize};
use std::borrow::Cow;

const INVALID: &str = "comments: invalid input";

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Write,
    Read,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Draft<'a> {
    #[serde(borrow)]
    comments: Vec<Record<Comment<'a>>>,
    #[serde(borrow)]
    text: Cow<'a, str>,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Message<'a> {
    #[serde(borrow)]
    message: Cow<'a, str>,
}

#[derive(Serialize)]
struct Split<'a> {
    quote: Option<String>,
    comments: Vec<Comment<'static>>,
    rest: &'a str,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Comment<'a> {
    #[serde(borrow)]
    quoted: Cow<'a, str>,
    #[serde(borrow)]
    note: Cow<'a, str>,
    #[serde(
        default,
        deserialize_with = "optional_record",
        skip_serializing_if = "Option::is_none"
    )]
    code: Option<Code>,
    #[serde(
        default,
        deserialize_with = "optional_record",
        skip_serializing_if = "Option::is_none"
    )]
    element: Option<Element>,
}

fn zero(n: &i64) -> bool {
    *n == 0
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Code {
    file: String,
    from: u64,
    to: u64,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    old: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    diff: Option<Diff>,
    #[serde(skip_serializing_if = "Option::is_none")]
    lang: Option<String>,
    #[serde(default, skip_serializing_if = "zero")]
    omitted: i64,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Element {
    url: String,
    selector: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    component: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    source: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    text: Option<String>,
    #[serde(default, skip_serializing_if = "zero")]
    omitted: i64,
}

#[derive(Deserialize)]
#[serde(from = "String")]
enum Diff {
    Staged,
    Unstaged,
    Uncommitted,
    Commit(String),
    BranchSince(String),
    Since(String),
    Turn(String),
    Session(String),
    Unknown,
}

impl From<String> for Diff {
    fn from(raw: String) -> Self {
        fn hash(s: &str) -> bool {
            !s.is_empty() && s.bytes().all(|c| c.is_ascii_digit() || (b'a'..=b'f').contains(&c))
        }
        fn checkpoint(s: &str) -> bool {
            hash(s)
                || s.split_once("..")
                    .is_some_and(|(base, end)| (base.is_empty() || hash(base)) && (end == "live" || hash(end)))
        }
        let value = trim(&raw);
        match value {
            "staged" => Self::Staged,
            "unstaged" => Self::Unstaged,
            "uncommitted" => Self::Uncommitted,
            _ => match value.rsplit_once(' ') {
                Some(("commit", sha)) if hash(sha) => Self::Commit(sha[..sha.len().min(8)].into()),
                Some(("branch since", base)) if hash(base) => Self::BranchSince(base.into()),
                Some(("since", base)) if hash(base) => Self::Since(base.into()),
                Some(("turn", range)) if checkpoint(range) => Self::Turn(range.into()),
                Some(("session", range)) if checkpoint(range) => Self::Session(range.into()),
                _ => Self::Unknown,
            },
        }
    }
}

impl Diff {
    fn label(&self) -> Option<String> {
        Some(match self {
            Self::Staged => "staged".into(),
            Self::Unstaged => "unstaged".into(),
            Self::Uncommitted => "uncommitted".into(),
            Self::Commit(sha) => format!("commit {sha}"),
            Self::BranchSince(base) => format!("branch since {base}"),
            Self::Since(base) => format!("since {base}"),
            Self::Turn(range) => format!("turn {range}"),
            Self::Session(range) => format!("session {range}"),
            Self::Unknown => return None,
        })
    }
}

impl Serialize for Diff {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        self.label().serialize(serializer)
    }
}

fn trim(text: &str) -> &str {
    text.trim_matches(web_whitespace)
}

/// An ordinary message with no leading block returns JSON `null`, not a failed call.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let (operation, raw) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Write => {
            let message = write::message(record(raw).ok_or(INVALID)?)?;
            let mut bytes = Vec::with_capacity(16 + message.message.len() + message.message.len() / 4);
            serde_json::to_writer(&mut bytes, &message).map_err(|_| INVALID)?;
            return String::from_utf8(bytes).map_err(|_| INVALID);
        }
        Operation::Read => {
            let message: Message = record(raw).ok_or(INVALID)?;
            serde_json::to_string(&read::split(&message.message))
        }
    }
    .map_err(|_| INVALID)
}
