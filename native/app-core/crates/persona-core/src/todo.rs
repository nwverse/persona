//! Facts shared by Assistant entries, plan cards and To-do lists. Placement differs between them.

use serde::Deserialize;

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

/// Union by shared keys, with iterative path compression so long chains cannot exhaust the stack.
/// Only rows on the same side of a partition may be joined. A missing side excludes a row.
pub(crate) fn components<S: Eq + std::hash::Hash + Copy>(
    keys: &[Vec<String>],
    include_plan: bool,
    mut side: impl FnMut(usize) -> Option<S>,
) -> Vec<usize> {
    fn root(parent: &mut [usize], mut i: usize) -> usize {
        while parent[i] != i {
            parent[i] = parent[parent[i]];
            i = parent[i];
        }
        i
    }
    let mut parent: Vec<_> = (0..keys.len()).collect();
    let mut owner = std::collections::HashMap::new();
    for (i, row) in keys.iter().enumerate() {
        let Some(side) = side(i) else { continue };
        for key in row {
            if !include_plan && key.starts_with("plan:") {
                continue;
            }
            let other = *owner.entry((side, key)).or_insert(i);
            let current = root(&mut parent, i);
            parent[current] = root(&mut parent, other);
        }
    }
    for i in 0..parent.len() {
        parent[i] = root(&mut parent, i);
    }
    parent
}

pub(crate) fn normalized_pr(url: &str) -> String {
    pr_key(url.trim())
}

fn pr_key(url: &str) -> String {
    url.split(['#', '?'])
        .next()
        .unwrap_or_default()
        .trim_end_matches('/')
        .to_lowercase()
}

/// Work identity crosses plans. Only pass a plan when relating siblings, never to cover an unrelated
/// failed start with an active task. The issue boundary is ASCII; title length counts Unicode scalars.
pub(crate) fn related_keys(title: &str, pr_url: Option<&str>, plan_id: Option<&str>) -> Vec<String> {
    related_keys_with(title, pr_url, plan_id, char::is_whitespace)
}

// Feed retries use ECMAScript whitespace; other projections retain their existing scalar rules.
pub(crate) fn related_keys_with(
    title: &str,
    pr_url: Option<&str>,
    plan_id: Option<&str>,
    whitespace: impl Fn(char) -> bool + Copy,
) -> Vec<String> {
    let mut keys = Vec::new();
    if let Some(url) = pr_url
        .map(|url| pr_key(url.trim_matches(whitespace)))
        .filter(|s| !s.is_empty())
    {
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
    if let Some(key) = work_title_key(title, whitespace) {
        keys.push(key);
    }
    if let Some(plan) = plan_id.filter(|p| !p.is_empty()) {
        keys.push(format!("plan:{plan}"));
    }
    keys
}

pub(crate) fn work_title_key(title: &str, whitespace: impl Fn(char) -> bool) -> Option<String> {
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
            !whitespace(c)
                && !unicode_general_category::get_general_category(c)
                    .abbreviation()
                    .starts_with(['P', 'S'])
        }));
    }
    key[PREFIX.len()..].chars().nth(5).map(|_| key)
}
