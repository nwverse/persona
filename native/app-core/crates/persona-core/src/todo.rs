//! Facts shared by the Assistant entries and To-do list projections. Placement differs between the two.

use serde::Deserialize;

use crate::ids_wire::{MachineID, SessionID};

#[derive(Debug, Deserialize, Eq, Hash, Ord, PartialEq, PartialOrd)]
pub(crate) struct SessionKey {
    pub machine_id: MachineID,
    pub session_id: SessionID,
}

impl SessionKey {
    pub(crate) fn valid(&self) -> bool {
        !self.machine_id.as_str().trim().is_empty()
            && !self.machine_id.as_str().contains('/')
            && !self.session_id.as_str().trim().is_empty()
    }
}

#[derive(Clone, Copy, Debug, Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
pub(crate) enum ReviewState {
    PendingReview,
    NeedsUser,
    Accepted,
    Cancelled,
    Parked,
    UserCheck,
    #[default]
    #[serde(other)]
    Unknown,
}

pub(crate) fn normalized_pr(url: &str) -> String {
    url.trim()
        .split(['#', '?'])
        .next()
        .unwrap_or_default()
        .trim_end_matches('/')
        .to_lowercase()
}

/// Work identity crosses plans. Only pass a plan when relating siblings, never to cover an unrelated
/// failed start with an active task. The issue boundary is ASCII; title length counts Unicode scalars.
pub(crate) fn related_keys(title: &str, pr_url: Option<&str>, plan_id: Option<&str>) -> Vec<String> {
    let mut keys = Vec::new();
    if let Some(url) = pr_url.map(normalized_pr).filter(|s| !s.is_empty()) {
        keys.push(format!("pr:{url}"));
    }
    if let Some(issue) = title.split('#').skip(1).find_map(|part| {
        let n = part.bytes().take_while(u8::is_ascii_digit).count();
        ((2..=7).contains(&n)
            && !part
                .as_bytes()
                .get(n)
                .is_some_and(|c| c.is_ascii_alphanumeric() || *c == b'_'))
        .then_some(&part[..n])
    }) {
        keys.push(format!("issue:{issue}"));
    }
    const PREFIX: &str = "title:";
    let mut key = String::with_capacity(PREFIX.len() + title.len());
    key.push_str(PREFIX);
    if title.is_ascii() {
        // ASCII punctuation covers both Unicode P and S here. Keep char whitespace (including VT)
        // and retain other controls, just as on the Unicode path.
        key.extend(
            title
                .chars()
                .filter(|c| !c.is_whitespace() && !c.is_ascii_punctuation())
                .map(|c| c.to_ascii_lowercase()),
        );
    } else {
        // Whole-string lowercasing matters for contextual forms such as final sigma.
        key.extend(title.to_lowercase().chars().filter(|&c| {
            !c.is_whitespace()
                && !unicode_general_category::get_general_category(c)
                    .abbreviation()
                    .starts_with(['P', 'S'])
        }));
    }
    if key[PREFIX.len()..].chars().nth(5).is_some() {
        keys.push(key);
    }
    if let Some(plan) = plan_id.filter(|p| !p.is_empty()) {
        keys.push(format!("plan:{plan}"));
    }
    keys
}
