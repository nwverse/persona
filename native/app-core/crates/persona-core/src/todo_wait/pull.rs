//! A status is useful only for the same pull request and for the half-open observation window.

use super::{MINUTE, Projection, Reason, Row, Time, optional_word, word};
use crate::todo::normalized_pr;
use serde::{Deserialize, Serialize};

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum State {
    Open,
    Merged,
    Closed,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Review {
    ChangesRequested,
    #[serde(alias = "required", rename = "review_required")]
    Required,
    #[serde(other)]
    Other,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Checks {
    #[serde(alias = "failure")]
    Failing,
    Pending,
    #[serde(other)]
    Other,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum Blocker {
    Conflicts,
    ChangesRequested,
    ReviewRequired,
    ChecksFailing,
    ChecksPending,
}

#[derive(Deserialize)]
pub(super) struct Pull {
    url: String,
    #[serde(default)]
    title: String,
    #[serde(deserialize_with = "word")]
    state: State,
    #[serde(default)]
    draft: bool,
    checked_at: Time,
    #[serde(default)]
    conflicts: bool,
    #[serde(default, deserialize_with = "optional_word")]
    review: Option<Review>,
    #[serde(default, deserialize_with = "optional_word")]
    checks: Option<Checks>,
}

impl Row {
    pub(super) fn open_pull(&self, now: Time) -> Option<&Pull> {
        let current = normalized_pr(&self.pr_url);
        let fresh = |pr: &Pull| {
            pr.state == State::Open
                && !pr.draft
                && pr.checked_at != super::GO_ZERO
                && (0..15 * MINUTE).contains(&(now.0 - pr.checked_at.0))
        };
        self.pr_status
            .as_deref()
            .filter(|p| !current.is_empty() && current == normalized_pr(&p.url) && fresh(p))
            .or_else(|| {
                self.other_prs
                    .iter()
                    .map(|p| &**p)
                    .find(|p| current != normalized_pr(&p.url) && fresh(p))
            })
    }
}

impl Pull {
    pub(super) fn project(&self) -> Projection<'_> {
        let mut out = Projection::new(Reason::PrMerge);
        let d = &mut out.details;
        d.url = self.url.trim().into();
        let title = self.title.trim();
        d.waiting_on = label(&d.url).unwrap_or_else(|| title.into());
        if d.waiting_on != title {
            d.reason = title;
        }
        if self.conflicts {
            d.pr_blockers.push(Blocker::Conflicts);
        }
        match self.review {
            Some(Review::ChangesRequested) => d.pr_blockers.push(Blocker::ChangesRequested),
            Some(Review::Required) => d.pr_blockers.push(Blocker::ReviewRequired),
            _ => (),
        }
        match self.checks {
            Some(Checks::Failing) => d.pr_blockers.push(Blocker::ChecksFailing),
            Some(Checks::Pending) => d.pr_blockers.push(Blocker::ChecksPending),
            _ => (),
        }
        out
    }
}

pub(super) fn label(url: &str) -> Option<String> {
    let clean = url.trim().split(['#', '?']).next()?;
    let (_, path) = clean.split_once("://")?.1.split_once('/')?;
    let mut parts = path.trim_matches('/').rsplit('/');
    let n = parts.next()?.parse::<i64>().ok().filter(|&n| n > 0)?;
    let prefix = match parts.next()? {
        "pull" => "PR #",
        "merge_requests" if parts.next()? == "-" => "MR !",
        _ => return None,
    };
    parts.nth(1).map(|_| format!("{prefix}{n}"))
}

pub(super) fn http_url(raw: &str) -> bool {
    let Some((scheme, rest)) = raw.split_once("://") else {
        return false;
    };
    let host = rest.split(['/', '?', '#']).next().unwrap_or_default();
    (scheme.eq_ignore_ascii_case("https") || scheme.eq_ignore_ascii_case("http"))
        && !host.is_empty()
        && !host.contains(['@', '\\'])
        && !raw.contains(char::is_whitespace)
}
