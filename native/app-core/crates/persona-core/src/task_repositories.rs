//! Offline repository checks. The manager remains authoritative for provider
//! resolution and persistence; a preparation digest never authorizes a checkout.

mod identity;
mod links;
mod snapshot;

use serde::{Deserialize, Serialize};

use crate::projection_input::{record, replay_request, word};
use identity::Remote;

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Identity,
    DraftIdentity,
    Links,
    Draft,
    Alias,
    Layout,
    DraftLayout,
    Ref,
    Snapshot,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Problem {
    Invalid,
    Limit,
    NotFound,
    DuplicateRepo,
    DuplicateAlias,
    DuplicateLink,
    LinkRepositoryMismatch,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Address {
    provider: String,
    repository_url: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Alias {
    alias: String,
}

fn valid_alias(name: &str) -> bool {
    if name.is_empty() {
        return true;
    }
    if name.len() > 64
        || name.ends_with('.')
        || !name
            .bytes()
            .enumerate()
            .all(|(i, b)| b.is_ascii_alphanumeric() || i != 0 && b"._-".contains(&b))
    {
        return false;
    }
    let base = name.split_once('.').map_or(name, |(base, _)| base).to_ascii_uppercase();
    !matches!(
        base.as_bytes(),
        b"CON" | b"PRN" | b"AUX" | b"NUL" | [b'C', b'O', b'M', b'1'..=b'9'] | [b'L', b'P', b'T', b'1'..=b'9']
    )
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Layout {
    Root,
    Container,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Folder {
    #[serde(deserialize_with = "word")]
    layout: Layout,
    alias: String,
    count: i64,
}

impl Folder {
    fn path(&self, draft: bool) -> Option<&str> {
        match self.layout {
            Layout::Root if self.count == 1 => Some("."),
            // Web previews a container name even before a row exists. The
            // manager cannot prepare a checkout in an empty workspace.
            Layout::Container if (draft || self.count > 0) && !self.alias.is_empty() && valid_alias(&self.alias) => {
                Some(&self.alias)
            }
            _ => None,
        }
    }
}

#[derive(Clone, Copy, Default, Deserialize, Serialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum RefKind {
    #[default]
    #[serde(alias = "")]
    Default,
    Branch,
    Tag,
    Commit,
    Ref,
    #[serde(other)]
    Unknown,
}

#[derive(Default, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct SourceRef {
    #[serde(default, deserialize_with = "word")]
    kind: RefKind,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    value: String,
}

impl SourceRef {
    fn normalized(mut self) -> Option<Self> {
        let v = &mut self.value;
        match self.kind {
            RefKind::Default => v.is_empty(),
            RefKind::Commit => {
                v.make_ascii_lowercase();
                matches!(v.len(), 40 | 64) && v.bytes().all(|b| b.is_ascii_hexdigit())
            }
            RefKind::Branch | RefKind::Tag | RefKind::Ref => {
                !v.is_empty()
                    && v.len() <= 1024
                    && v != "@"
                    && !v.starts_with('-')
                    && !v.ends_with('.')
                    && !v.contains("..")
                    && !v.contains("@{")
                    && !v.chars().any(|c| c.is_control() || " ~^:?*[\\".contains(c))
                    && (self.kind != RefKind::Ref || v.starts_with("refs/"))
                    && v.split('/')
                        .all(|part| !part.is_empty() && !part.starts_with('.') && !part.ends_with(".lock"))
            }
            RefKind::Unknown => false,
        }
        .then_some(self)
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "task_repositories: invalid input";
    let (operation, input) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Identity | Operation::DraftIdentity => {
            let address: Address = record(input).ok_or(INVALID)?;
            let remote = if matches!(operation, Operation::DraftIdentity) {
                Remote::web(&address.repository_url, &address.provider)
            } else {
                Remote::parse(&address.repository_url, &address.provider)
            };
            serde_json::to_string(&remote.map(|r| r.root))
        }
        Operation::Links | Operation::Draft => {
            let request: links::Batch = record(input).ok_or(INVALID)?;
            serde_json::to_string(&request.check(matches!(operation, Operation::Draft)))
        }
        Operation::Alias => serde_json::to_string(&valid_alias(&record::<Alias>(input).ok_or(INVALID)?.alias)),
        Operation::Layout | Operation::DraftLayout => {
            let folder: Folder = record(input).ok_or(INVALID)?;
            serde_json::to_string(&folder.path(matches!(operation, Operation::DraftLayout)))
        }
        Operation::Ref => serde_json::to_string(&record::<SourceRef>(input).ok_or(INVALID)?.normalized()),
        Operation::Snapshot => {
            let request: snapshot::Selection = record(input).ok_or(INVALID)?;
            request.project()
        }
    }
    .map_err(|_| INVALID)
}
