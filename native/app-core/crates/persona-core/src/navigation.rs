//! Read-only `navigation_sidebar_visibility_v2` projection. The host supplies its available
//! catalog, including any module-specific migrations. Saved placements never grant visibility.

#![forbid(unsafe_code)]

use std::collections::{BTreeMap, HashMap, HashSet};

use serde::de::{MapAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;

use crate::projection_input::{Record, web_whitespace};

const EXTENSION_CAP: usize = 3;

#[derive(Debug, Deserialize, Eq, Hash, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(from = "String")]
pub struct PageKey(String);

/// Accept both historical space names and the old mobile extension prefix. Never fold the
/// case or rewrite either component of an extension's opaque key.
pub fn canonical_page_key(raw: &str) -> Option<PageKey> {
    let key = PageKey::from(raw.to_owned());
    (!key.0.is_empty()).then_some(key)
}

impl From<String> for PageKey {
    fn from(raw: String) -> Self {
        let key = raw.trim_matches(web_whitespace);
        Self(match key {
            "knowledge" => "kb".into(),
            "schedules" => "routines".into(),
            "token_usage" | "resources" | "devices" => "machines".into(),
            "review_center" => "review-center".into(),
            "overview" => "home".into(),
            "todo" => "todos".into(),
            _ if let Some(path) = key.strip_prefix("extension:") => {
                if path.contains('/') {
                    format!("p:{path}")
                } else {
                    String::new()
                }
            }
            _ if key.len() == raw.len() => raw,
            _ => key.to_owned(),
        })
    }
}

#[derive(Clone, Debug, Default, Deserialize, Eq, Hash, PartialEq, Serialize)]
#[serde(transparent)]
pub struct GroupId(String);

#[derive(Default, Deserialize, Serialize)]
#[serde(transparent)]
struct Keys(#[serde(deserialize_with = "keys")] Vec<PageKey>);

// The hub may encode a nil list as null. Preserve first occurrence after normalization.
fn keys<'de, D: Deserializer<'de>>(d: D) -> Result<Vec<PageKey>, D::Error> {
    let mut seen = HashSet::new();
    let mut keys = Option::<Vec<PageKey>>::deserialize(d)?.unwrap_or_default();
    keys.retain(|k| !k.0.is_empty() && seen.insert(k.0.clone()));
    Ok(keys)
}

// Read in wire order: first alias wins unless the shared ID itself is present, even if
// its assignment is the empty string (move back to the built-in Pages section).
fn assignments<'de, D: Deserializer<'de>>(d: D) -> Result<BTreeMap<PageKey, GroupId>, D::Error> {
    struct Assignments;
    impl<'de> Visitor<'de> for Assignments {
        type Value = BTreeMap<PageKey, GroupId>;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("page to group assignments")
        }

        fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
            let mut out = BTreeMap::new();
            while let Some((raw, group)) = map.next_entry::<String, GroupId>()? {
                if let Some(key) = canonical_page_key(&raw) {
                    if key.0 == raw {
                        out.insert(key, group);
                    } else {
                        out.entry(key).or_insert(group);
                    }
                }
            }
            Ok(out)
        }
    }
    d.deserialize_map(Assignments)
}

#[derive(Deserialize)]
struct Group {
    id: GroupId,
    title: Option<String>,
}

#[derive(Default, Deserialize, Serialize)]
#[serde(default)]
struct Pages {
    order: Keys,
    shown: Keys,
    hidden: Keys,
    #[serde(skip_serializing_if = "Option::is_none")]
    more: Option<bool>,
    // Group IDs are not page IDs. Normalize only page references and pass whole groups through.
    #[serde(skip_serializing)]
    groups: Vec<Record<Group>>,
    #[serde(deserialize_with = "assignments", skip_serializing_if = "BTreeMap::is_empty")]
    assign: BTreeMap<PageKey, GroupId>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    removed: Vec<GroupId>,
}

#[derive(Deserialize)]
struct Preferences {
    pages: Option<Record<Pages>>,
    #[serde(default)]
    sidebar_enabled: Keys,
    #[serde(default)]
    sidebar_omitted: Keys,
}

#[derive(Deserialize)]
struct Page {
    k: PageKey,
    group: Option<Record<Group>>,
    #[serde(default)]
    top: bool,
}

#[derive(Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Snapshot>);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    catalog: Vec<Record<Page>>,
    record: Record<Preferences>,
}

#[derive(Debug, Serialize)]
pub struct Section<'a> {
    pub id: GroupId,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub title: Option<String>,
    pub pages: Vec<&'a PageKey>,
}

#[derive(Debug, Serialize)]
pub struct Projection<'a> {
    /// Section order, with each group expanded.
    pub shown: Vec<&'a PageKey>,
    pub more: Vec<&'a PageKey>,
    /// Page order before section grouping, not `shown` followed by `more`.
    pub visible_keys: Vec<&'a PageKey>,
    pub sections: Vec<Section<'a>>,
}

// `ordered` in sidebar-pages.ts inserts each new key before its next known neighbor.
// Move the whole run ending at that neighbor instead of repeatedly searching and splicing.
fn ordered<'a>(catalog: &[&'a Page], order: &[PageKey]) -> Vec<&'a Page> {
    let anchors: HashSet<_> = order.iter().collect();
    let mut runs = HashMap::new();
    let mut start = 0;
    for (i, page) in catalog.iter().enumerate() {
        if anchors.contains(&page.k) {
            runs.insert(&page.k, &catalog[start..=i]);
            start = i + 1;
        }
    }
    let mut out = Vec::with_capacity(catalog.len());
    for key in order {
        if let Some(run) = runs.get(key) {
            out.extend_from_slice(run);
        }
    }
    out.extend_from_slice(&catalog[start..]);
    out
}

// Keep even empty user groups. Catalog groups use their first declared title unless renamed.
fn sections<'a>(catalog: &[&Page], prefs: &Pages) -> (Vec<Section<'a>>, HashMap<GroupId, usize>) {
    let removed: HashSet<_> = prefs.removed.iter().collect();
    let mut declared = HashMap::new();
    let mut groups = Vec::new();
    for group in catalog.iter().filter_map(|p| p.group.as_ref()) {
        if !removed.contains(&group.id) && !declared.contains_key(&group.id) {
            declared.insert(&group.id, group.title.as_deref());
            groups.push(group);
        }
    }
    let mut out = Vec::new();
    let mut indices = HashMap::new();
    let mut add = |id: &GroupId, title: Option<&str>| {
        indices.entry(id.clone()).or_insert_with(|| {
            out.push(Section {
                id: id.clone(),
                title: title.filter(|s| !s.is_empty()).map(str::to_owned),
                pages: Vec::new(),
            });
            out.len() - 1
        });
    };
    if !prefs.groups.iter().any(|g| g.id.0.is_empty()) {
        add(&GroupId::default(), None);
    }
    for g in &prefs.groups {
        if g.id.0.is_empty() || g.id.0.starts_with("u:") || declared.contains_key(&g.id) {
            let title = g
                .title
                .as_deref()
                .map(|s| s.trim_matches(web_whitespace))
                .filter(|s| !s.is_empty());
            add(&g.id, title.or_else(|| declared.get(&g.id).copied().flatten()));
        }
    }
    for g in groups {
        add(&g.id, g.title.as_deref());
    }
    (out, indices)
}

pub fn arrange_sidebar(input: &Input) -> Projection<'_> {
    let record = &input.0.record;
    let empty = Pages::default();
    let prefs = record.pages.as_deref().unwrap_or(&empty);
    let mut seen = HashSet::new();
    let catalog: Vec<&Page> = input
        .0
        .catalog
        .iter()
        .map(|p| &**p)
        .filter(|p| !p.k.0.is_empty() && seen.insert(&p.k))
        .collect();
    let (mut sections, groups) = sections(&catalog, prefs);
    let pages = ordered(&catalog, &prefs.order.0);
    let enabled: HashSet<_> = record.sidebar_enabled.0.iter().collect();
    let omitted: HashSet<_> = record.sidebar_omitted.0.iter().collect();
    let hidden: HashSet<_> = prefs.hidden.0.iter().collect();
    let shown: HashSet<_> = prefs.shown.0.iter().collect();
    let moved = |k: &PageKey| prefs.assign.get(k).and_then(|id| groups.get(id)).copied();
    let chosen = |k: &PageKey| shown.contains(k) || moved(k).is_some();
    // Reserve explicit extension placements first. Both passes precede the visibility mask:
    // hiding one page must not silently promote another page out of More.
    let mut extensions = pages
        .iter()
        .filter(|p| p.k.0.starts_with("p:") && !hidden.contains(&p.k) && chosen(&p.k))
        .count();
    let mut visible_keys = Vec::new();
    let mut more = Vec::new();
    for page in pages {
        let key = &page.k;
        let declared = page.group.as_ref().and_then(|g| groups.get(&g.id)).copied();
        let listed = !hidden.contains(key)
            && (chosen(key) || page.top || {
                let automatic = key.0.starts_with("p:") && declared.is_some() && extensions < EXTENSION_CAP;
                extensions += usize::from(automatic);
                automatic
            });
        if !enabled.contains(key) || omitted.contains(key) {
            continue;
        }
        visible_keys.push(key);
        if listed {
            let section = moved(key).or(declared).unwrap_or_else(|| groups[&GroupId::default()]);
            sections[section].pages.push(key);
        } else {
            more.push(key);
        }
    }
    let shown = sections.iter().flat_map(|s| s.pages.iter().copied()).collect();
    Projection {
        shown,
        more,
        visible_keys,
        sections,
    }
}

// Decode the object once for the typed arrangement. On normalization only, retain groups
// and unknown fields as raw JSON: a Value round trip can round numbers and reinterpret keys.
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Normalize<'a> {
    #[serde(borrow)]
    pages: &'a RawValue,
}

#[derive(Serialize)]
struct Normalized<'a> {
    #[serde(flatten)]
    pages: &'a Pages,
    #[serde(flatten)]
    extra: BTreeMap<String, &'a RawValue>,
}

/// Normalize pages separately: preferences of a hidden or unavailable page survive a read.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "navigation: invalid input";
    if let Ok(input) = serde_json::from_str::<Input>(json) {
        return serde_json::to_string(&arrange_sidebar(&input)).map_err(|_| "navigation: invalid result");
    }
    let input: Record<Normalize> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let raw = input.pages.get();
    let pages: Record<Pages> = serde_json::from_str(raw).map_err(|_| INVALID)?;
    let mut extra: BTreeMap<String, &RawValue> = serde_json::from_str(raw).map_err(|_| INVALID)?;
    for field in ["order", "shown", "hidden", "more", "assign", "removed"] {
        extra.remove(field);
    }
    if pages.groups.is_empty() {
        extra.remove("groups");
    }
    serde_json::to_string(&Normalized { pages: &pages, extra }).map_err(|_| "navigation: invalid result")
}
