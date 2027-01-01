//! Read-only `navigation_sidebar_visibility_v2` projection. The host supplies its available
//! catalog, including any module-specific migrations. Saved placements never grant visibility.

#![forbid(unsafe_code)]

use std::borrow::Cow;
use std::collections::{BTreeMap, HashMap, HashSet};

use serde::de::{Error, MapAccess, Visitor};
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
    let key = canonical(raw);
    (!key.is_empty()).then(|| PageKey(key.into_owned()))
}

fn canonical(raw: &str) -> Cow<'_, str> {
    let key = raw.trim_matches(web_whitespace);
    Cow::Borrowed(match key {
        "knowledge" => "kb",
        "schedules" => "routines",
        "token_usage" | "resources" | "devices" => "machines",
        "review_center" => "review-center",
        "overview" => "home",
        "todo" => "todos",
        _ if let Some(path) = key.strip_prefix("extension:") => {
            if path.contains('/') {
                let mut out = String::with_capacity(2 + path.len());
                out.push_str("p:");
                out.push_str(path);
                return Cow::Owned(out);
            }
            ""
        }
        _ => key,
    })
}

impl From<String> for PageKey {
    fn from(raw: String) -> Self {
        let key = canonical(&raw);
        if key == raw { Self(raw) } else { Self(key.into_owned()) }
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
    let mut keys = Option::<Vec<PageKey>>::deserialize(d)?.unwrap_or_default();
    // Borrow the normalized keys while marking first occurrences, then compact in place.
    let mut seen = HashSet::with_capacity(keys.len());
    let keep: Vec<_> = keys.iter().map(|k| !k.0.is_empty() && seen.insert(k)).collect();
    let mut keep = keep.into_iter();
    keys.retain(|_| keep.next().unwrap());
    Ok(keys)
}

// Read in wire order: first alias wins unless the shared ID itself is present, even if
// its assignment is the empty string (move back to the built-in Pages section).
#[derive(Default, Serialize)]
#[serde(transparent)]
struct Assignments(BTreeMap<PageKey, GroupId>);

impl<'de> Deserialize<'de> for Assignments {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        struct Entries;
        impl<'de> Visitor<'de> for Entries {
            type Value = Assignments;

            fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                f.write_str("page to group assignments")
            }

            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
                let mut seen = HashSet::new();
                let mut out = BTreeMap::new();
                while let Some((raw, group)) = map.next_entry::<String, GroupId>()? {
                    if let Some(key) = canonical_page_key(&raw) {
                        if key.0 == raw {
                            out.insert(key, group);
                        } else {
                            out.entry(key).or_insert(group);
                        }
                    }
                    if !seen.insert(raw) {
                        return Err(A::Error::custom("duplicate page assignment"));
                    }
                }
                Ok(Assignments(out))
            }
        }
        d.deserialize_map(Entries)
    }
}

fn or_default<'de, D: Deserializer<'de>, T: Deserialize<'de> + Default>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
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
    #[serde(skip_serializing, deserialize_with = "or_default")]
    groups: Vec<Record<Group>>,
    #[serde(deserialize_with = "or_default", skip_serializing_if = "Assignments::is_empty")]
    assign: Assignments,
    #[serde(deserialize_with = "or_default", skip_serializing_if = "Vec::is_empty")]
    removed: Vec<GroupId>,
}

impl Assignments {
    fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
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

impl Page {
    fn declared_group(&self) -> Option<&Group> {
        // The empty ID names the host's default section, never an extension UIGroup.
        self.group.as_deref().filter(|g| !g.id.0.is_empty())
    }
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
fn ordered<'a>(catalog: Vec<&'a Page>, order: &[PageKey]) -> Vec<&'a Page> {
    if order.is_empty() {
        return catalog;
    }
    // Both sequences are already unique. A missing anchor leaves its slot empty.
    let anchors: HashMap<_, _> = order.iter().enumerate().map(|(i, k)| (k, i)).collect();
    let mut runs = vec![&catalog[..0]; order.len()];
    let mut start = 0;
    for (i, page) in catalog.iter().enumerate() {
        if let Some(&slot) = anchors.get(&page.k) {
            runs[slot] = &catalog[start..=i];
            start = i + 1;
        }
    }
    let mut out = Vec::with_capacity(catalog.len());
    for run in runs {
        out.extend_from_slice(run);
    }
    out.extend_from_slice(&catalog[start..]);
    out
}

static DEFAULT_GROUP: GroupId = GroupId(String::new());

// Keep even empty user groups. Catalog groups use their first declared title unless renamed.
fn sections<'a, 'p>(catalog: &[&'p Page], prefs: &'p Pages) -> (Vec<Section<'a>>, HashMap<&'p GroupId, usize>) {
    let removed: HashSet<_> = prefs.removed.iter().collect();
    let mut declared = HashMap::new();
    let mut groups = Vec::new();
    for group in catalog.iter().filter_map(|p| p.declared_group()) {
        if !removed.contains(&group.id) && !declared.contains_key(&group.id) {
            declared.insert(&group.id, group.title.as_deref());
            groups.push(group);
        }
    }
    let mut out = Vec::with_capacity(groups.len() + 1);
    let mut indices = HashMap::with_capacity(groups.len() + 1);
    let mut add = |id: &'p GroupId, title: Option<&str>| {
        indices.entry(id).or_insert_with(|| {
            out.push(Section {
                id: id.clone(),
                title: title.filter(|s| !s.is_empty()).map(str::to_owned),
                pages: Vec::new(),
            });
            out.len() - 1
        });
    };
    if !prefs.groups.iter().any(|g| g.id.0.is_empty()) {
        add(&DEFAULT_GROUP, None);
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
    let mut seen = HashSet::with_capacity(input.0.catalog.len());
    let mut catalog = Vec::with_capacity(input.0.catalog.len());
    for page in &input.0.catalog {
        if !page.k.0.is_empty() && seen.insert(&page.k) {
            catalog.push(&**page);
        }
    }
    let (mut sections, groups) = sections(&catalog, prefs);
    if record.sidebar_enabled.0.is_empty() {
        // Empty sections and their titles are still part of a hidden sidebar.
        return Projection {
            shown: Vec::new(),
            more: Vec::new(),
            visible_keys: Vec::new(),
            sections,
        };
    }
    let pages = ordered(catalog, &prefs.order.0);
    let enabled: HashSet<_> = record.sidebar_enabled.0.iter().collect();
    let omitted: HashSet<_> = record.sidebar_omitted.0.iter().collect();
    let hidden: HashSet<_> = prefs.hidden.0.iter().collect();
    let shown: HashSet<_> = prefs.shown.0.iter().collect();
    let moved = |k: &PageKey| prefs.assign.0.get(k).and_then(|id| groups.get(id)).copied();
    // Reserve explicit placements before masking. Once the cap is reached, the
    // exact count cannot affect automatic placement, even for omitted pages.
    let mut extensions = pages
        .iter()
        .filter(|p| {
            p.k.0.starts_with("p:") && !hidden.contains(&p.k) && (shown.contains(&p.k) || moved(&p.k).is_some())
        })
        .take(EXTENSION_CAP)
        .count();
    let mut visible_keys = Vec::with_capacity(pages.len().min(enabled.len()));
    let mut more = Vec::new();
    for page in pages {
        let key = &page.k;
        let visible = enabled.contains(key) && !omitted.contains(key);
        if !visible && extensions == EXTENSION_CAP {
            continue;
        }
        let moved = moved(key);
        let declared = page.declared_group().and_then(|g| groups.get(&g.id)).copied();
        let listed = !hidden.contains(key)
            && (moved.is_some() || shown.contains(key) || page.top || {
                let automatic = key.0.starts_with("p:") && declared.is_some() && extensions < EXTENSION_CAP;
                extensions += usize::from(automatic);
                automatic
            });
        if !visible {
            continue;
        }
        visible_keys.push(key);
        if listed {
            let section = moved.or(declared).unwrap_or_else(|| groups[&DEFAULT_GROUP]);
            sections[section].pages.push(key);
        } else {
            more.push(key);
        }
    }
    let mut shown = Vec::with_capacity(visible_keys.len() - more.len());
    for section in &sections {
        shown.extend_from_slice(&section.pages);
    }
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

// Unknown members must round-trip literally, not as parsed Numbers or serde_json markers.
// Reject repeated keys before forwarding rather than silently discarding a field.
#[derive(Serialize)]
#[serde(transparent)]
struct Fields<'a>(BTreeMap<String, &'a RawValue>);

impl<'de> Deserialize<'de> for Fields<'de> {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        struct Unique;
        impl<'de> Visitor<'de> for Unique {
            type Value = Fields<'de>;
            fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                f.write_str("a navigation object with unique keys")
            }
            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
                let mut fields = BTreeMap::new();
                while let Some((key, value)) = map.next_entry::<String, &RawValue>()? {
                    if fields.insert(key, value).is_some() {
                        return Err(A::Error::custom("duplicate navigation field"));
                    }
                }
                Ok(Fields(fields))
            }
        }
        d.deserialize_map(Unique)
    }
}

#[derive(Serialize)]
struct Normalized<'a> {
    #[serde(flatten)]
    pages: &'a Pages,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    groups: Vec<Fields<'a>>,
    #[serde(flatten)]
    extra: Fields<'a>,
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
    let mut extra: Fields = serde_json::from_str(raw).map_err(|_| INVALID)?;
    for field in ["order", "shown", "hidden", "more", "assign", "removed"] {
        extra.0.remove(field);
    }
    let mut groups: Vec<Fields> = match extra.0.remove("groups") {
        Some(value) if !pages.groups.is_empty() => serde_json::from_str(value.get()).map_err(|_| INVALID)?,
        _ => Vec::new(),
    };
    for (fields, group) in groups.iter_mut().zip(&pages.groups) {
        // Match readPrefs, which omits an empty title but trims a nonempty one only for display.
        if group.title.as_deref().is_none_or(str::is_empty) {
            fields.0.remove("title");
        }
    }
    serde_json::to_string(&Normalized {
        pages: &pages,
        groups,
        extra,
    })
    .map_err(|_| "navigation: invalid result")
}
