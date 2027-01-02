//! Normalize a whole batch or report the first problem without partial rows.
//! A Web draft may still be waiting for a provider. A saved link never is.

use std::collections::BTreeSet;

use serde::{Deserialize, Serialize};

use super::Problem::{self, DuplicateLink, Invalid, Limit, LinkRepositoryMismatch as Mismatch};
use super::identity::{Forge, Remote, Root, plain_path};
use crate::projection_input::{Record, web_whitespace, word};

#[derive(Clone, Copy, Deserialize, Serialize, Eq, Ord, PartialEq, PartialOrd)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Issue,
    PullRequest,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Default, Deserialize, Serialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Role {
    #[default]
    #[serde(alias = "")]
    Delivery,
    Reference,
    #[serde(other)]
    Unknown,
}

impl Role {
    fn omitted(&self) -> bool {
        *self != Role::Reference
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Batch {
    provider: String,
    repository_url: String,
    links: Vec<Record<Edit>>,
    #[serde(default)]
    saved: Vec<Record<Saved>>,
}

#[derive(Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Edit {
    #[serde(default)]
    url: String,
    #[serde(default)]
    kind: String,
    #[serde(default)]
    number: String,
    #[serde(default)]
    title: String,
    #[serde(default, deserialize_with = "word")]
    role: Role,
    canonical_url: Option<String>,
}

#[derive(Clone, Deserialize, Serialize)]
struct Saved {
    #[serde(deserialize_with = "word")]
    kind: Kind,
    number: String,
    canonical_url: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    title: String,
    #[serde(default, deserialize_with = "word", skip_serializing_if = "Role::omitted")]
    role: Role,
}

#[derive(Serialize)]
#[serde(untagged)]
enum Preview {
    Saved(Saved),
    Pending { pending: bool, url: String },
}

#[derive(Serialize)]
pub(super) struct Validation {
    valid: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    links: Option<Vec<Preview>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    error: Option<Problem>,
}

const GENERIC: &[(&str, Kind)] = &[
    ("merge_requests", Kind::PullRequest),
    ("pulls", Kind::PullRequest),
    ("pull-requests", Kind::PullRequest),
    ("pull", Kind::PullRequest),
    ("issues", Kind::Issue),
];

pub(super) fn generic_segment(s: &str) -> bool {
    GENERIC.iter().any(|(segment, _)| s.eq_ignore_ascii_case(segment))
}

fn layouts(forge: Forge) -> &'static [(&'static str, Kind)] {
    match forge {
        Forge::Github => &[("issues", Kind::Issue), ("pull", Kind::PullRequest)],
        Forge::Gitlab => &[("-/issues", Kind::Issue), ("-/merge_requests", Kind::PullRequest)],
        Forge::Generic => GENERIC,
        _ => &[],
    }
}

fn number_ok(s: &str) -> bool {
    (1..=20).contains(&s.len()) && !s.starts_with('0') && s.bytes().all(|b| b.is_ascii_digit())
}

fn title_ok(s: &str) -> bool {
    s.len() <= 1024 && !s.chars().any(char::is_control)
}

fn under(root: &Root, url: &str) -> bool {
    url.len() <= 2048
        && url
            .strip_prefix(&root.canonical_url)
            .and_then(|s| s.strip_prefix('/'))
            .is_some_and(|rest| plain_path(rest.strip_suffix('/').unwrap_or(rest), 20))
}

// net/url sets RawPath only when the supplied spelling differs from the
// default escape of the decoded path. An escaped digit fails ownership, but
// a canonical escape for a space reaches (and fails) the decimal check.
fn default_path(raw: &str) -> bool {
    let plain = |b: u8| b.is_ascii_alphanumeric() || b"-._~$&+,/:;=@".contains(&b);
    let mut bytes = raw.bytes();
    while let Some(b) = bytes.next() {
        if b == b'%' {
            let (Some(hi), Some(lo)) = (bytes.next(), bytes.next()) else {
                return false;
            };
            let (Some(a), Some(b)) = ((hi as char).to_digit(16), (lo as char).to_digit(16)) else {
                return false;
            };
            if hi.is_ascii_lowercase() || lo.is_ascii_lowercase() || plain((16 * a + b) as u8) {
                return false;
            }
        } else if !plain(b) {
            return false;
        }
    }
    true
}

// Web's generic forge preview uses URL.pathname, unlike both the built-in
// draft parsers and the manager. Never apply this to a saved/commit check.
fn generic_preview(root: &Root, url: &str) -> Result<Saved, Problem> {
    let url = url.strip_suffix('#').unwrap_or(url);
    if url.contains(['?', '#']) {
        return Err(Mismatch);
    }
    let (origin, path) = url
        .split_once("://")
        .and_then(|(scheme, rest)| {
            let (authority, path) = rest.split_once('/')?;
            Some((format!("{scheme}://{authority}"), path))
        })
        .ok_or(Mismatch)?;
    let mut parts = Vec::new();
    let path = path.to_ascii_lowercase();
    for part in path.split(['/', '\\']) {
        match part {
            "." | "%2e" => (),
            ".." | "%2e." | ".%2e" | "%2e%2e" => {
                parts.pop();
            }
            _ => parts.push(part),
        }
    }
    if matches!(
        path.rsplit(['/', '\\']).next(),
        Some("." | "%2e" | ".." | "%2e." | ".%2e" | "%2e%2e")
    ) {
        return Err(Mismatch); // URL.pathname would end with a slash.
    }
    from_url(root, Forge::Generic, &format!("{origin}/{}", parts.join("/")))
}

fn from_url(root: &Root, forge: Forge, url: &str) -> Result<Saved, Problem> {
    // A bare fragment has no content; even a bare query sets Go's ForceQuery.
    let url = url.strip_suffix('#').unwrap_or(url);
    if url.contains(['?', '#']) {
        return Err(Mismatch);
    }
    let remote = Remote::parse(url, &root.provider).ok_or(Mismatch)?;
    if remote.ssh || remote.root != *root || !default_path(remote.raw_path) {
        return Err(Mismatch);
    }
    let path = remote.raw_path.to_ascii_lowercase();
    let tail = path
        .strip_prefix(&root.path)
        .and_then(|p| p.strip_prefix('/'))
        .ok_or(Mismatch)?;
    for &(segment, kind) in layouts(forge) {
        if let Some(number) = tail.strip_prefix(segment).and_then(|s| s.strip_prefix('/')) {
            if !number_ok(number) {
                return Err(Invalid);
            }
            return Ok(Saved::new(root, segment, kind, number));
        }
    }
    Err(Mismatch)
}

impl Saved {
    fn new(root: &Root, segment: &str, kind: Kind, number: &str) -> Self {
        Self {
            kind,
            number: number.to_owned(),
            canonical_url: format!("{}/{segment}/{number}", root.canonical_url),
            title: String::new(),
            role: Role::Delivery,
        }
    }

    fn belongs_to(&self, root: &Root, forge: Forge) -> bool {
        self.kind != Kind::Unknown
            && number_ok(&self.number)
            && self.role != Role::Unknown
            && title_ok(&self.title)
            && self.title.trim_matches(web_whitespace) == self.title
            && if forge == Forge::Custom {
                under(root, &self.canonical_url)
            } else {
                layouts(forge).iter().any(|&(segment, kind)| {
                    self.kind == kind
                        && self.canonical_url == format!("{}/{segment}/{}", root.canonical_url, self.number)
                })
            }
    }
}

impl Edit {
    fn normalize(&self, root: &Root, forge: Forge, saved: &[Record<Saved>], draft: bool) -> Result<Preview, Problem> {
        let (url, mut title) = if draft {
            (
                self.url.trim_matches(web_whitespace),
                self.title.trim_matches(web_whitespace),
            )
        } else {
            (self.url.as_str(), self.title.trim())
        };
        if forge == Forge::Reference || (!draft && self.role == Role::Unknown) || url.len() > 2048 {
            return Err(Invalid);
        }
        if !title_ok(title) {
            if !draft {
                return Err(Invalid);
            }
            title = "";
        }
        let mut link = if !url.is_empty() {
            if !self.kind.is_empty() || !self.number.is_empty() || self.canonical_url.is_some() {
                return Err(Invalid);
            }
            if forge == Forge::Custom {
                // The manager requires a resolved link before checking its path.
                if draft && !under(root, url) {
                    return Err(Mismatch);
                }
                if let Some(found) = saved.iter().find(|s| s.canonical_url == url) {
                    (**found).clone()
                } else if draft {
                    return Ok(Preview::Pending {
                        pending: true,
                        url: url.to_owned(),
                    });
                } else {
                    return Err(Invalid);
                }
            } else if draft && forge == Forge::Generic {
                generic_preview(root, url)?
            } else {
                from_url(root, forge, url)?
            }
        } else {
            let kind = match self.kind.as_str() {
                "issue" => Kind::Issue,
                "pull_request" => Kind::PullRequest,
                _ => return Err(Invalid),
            };
            if !number_ok(&self.number) {
                return Err(Invalid);
            }
            match forge {
                Forge::Custom | Forge::Generic => {
                    if let Some(canonical) = &self.canonical_url {
                        let stored = Saved {
                            kind,
                            number: self.number.clone(),
                            canonical_url: canonical.clone(),
                            title: self.title.clone(),
                            role: self.role,
                        };
                        if !draft || !stored.belongs_to(root, forge) {
                            return Err(Mismatch);
                        }
                        stored
                    } else {
                        let found = saved
                            .iter()
                            .find(|s| s.kind == kind && s.number == self.number)
                            .ok_or(Invalid)?;
                        (**found).clone()
                    }
                }
                _ => {
                    let &(segment, _) = layouts(forge).iter().find(|(_, k)| *k == kind).ok_or(Invalid)?;
                    Saved::new(root, segment, kind, &self.number)
                }
            }
        };
        if self
            .canonical_url
            .as_ref()
            .is_some_and(|url| *url != link.canonical_url)
        {
            return Err(Mismatch);
        }
        if !title.is_empty() {
            link.title = title.to_owned();
        }
        // cleanRepositoryDraft retains only known roles. The manager rejects an
        // explicit unknown role above instead of treating it as a grant.
        link.role = self.role;
        Ok(Preview::Saved(link))
    }
}

fn normalize(
    root: &Root,
    edits: &[Record<Edit>],
    saved: &[Record<Saved>],
    draft: bool,
) -> Result<Vec<Preview>, Problem> {
    if edits.len() > 50 || saved.len() > 50 {
        return Err(Limit);
    }
    let forge = Forge::parse(&root.provider).ok_or(Invalid)?;
    if !saved.iter().all(|link| link.belongs_to(root, forge)) {
        return Err(Mismatch);
    }
    let mut seen = BTreeSet::new();
    let mut rows = Vec::with_capacity(edits.len());
    for edit in edits {
        let row = edit.normalize(root, forge, saved, draft)?;
        let key = match &row {
            Preview::Saved(link) => (Some(link.kind), link.number.clone()),
            Preview::Pending { url, .. } => (None, url.clone()),
        };
        if !seen.insert(key) {
            return Err(DuplicateLink);
        }
        rows.push(row);
    }
    Ok(rows)
}

pub(super) fn validate(root: &Root, edits: &[Record<Edit>]) -> Result<(), Problem> {
    normalize(root, edits, &[], false).map(drop)
}

impl Batch {
    pub fn check(&self, draft: bool) -> Validation {
        let result = Remote::parse(&self.repository_url, &self.provider)
            .ok_or(Invalid)
            .and_then(|r| normalize(&r.root, &self.links, &self.saved, draft));
        match result {
            Ok(links) => Validation {
                valid: true,
                links: Some(links),
                error: None,
            },
            Err(error) => Validation {
                valid: false,
                links: None,
                error: Some(error),
            },
        }
    }
}
