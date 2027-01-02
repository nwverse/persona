//! Read-only history is a prefix of the active transcript followed by a recorded snapshot.
//! The projection borrows identities, not message bodies, live previews or feed contents.

use std::collections::{BTreeMap, BTreeSet};
use std::num::NonZeroU32;

use serde::de::{self, MapAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};

use super::{INVALID, ItemId};
use crate::projection_input::{Record, Text, Time};

#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct BranchId(String);

#[derive(Deserialize, Eq, PartialEq, Serialize)]
#[serde(transparent)]
struct GroupId(String);

#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct FeedId<'a>(#[serde(borrow)] std::borrow::Cow<'a, str>);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Snapshot<'a> {
    #[serde(borrow)]
    active_items: Vec<Record<Row<'a>>>,
    #[serde(borrow)]
    active_feed: Vec<Record<Card<'a>>>,
    #[serde(borrow)]
    tail_branches: Vec<Record<Tail<'a>>>,
    #[serde(borrow, deserialize_with = "payloads")]
    branch_payloads: BTreeMap<BranchId, Record<History<'a>>>,
    selected_branch: Option<Record<Selection>>,
}

#[derive(Deserialize)]
struct Selection {
    group_id: GroupId,
    branch_id: BranchId,
}

// Legacy timestamps are optional hints for unanchored cards. Bad text must not
// discard a snapshot or override a card's authoritative after_item_id.
fn time_hint<'de, D: Deserializer<'de>>(d: D) -> Result<Option<Time>, D::Error> {
    Ok(Option::<Text>::deserialize(d)?.and_then(|s| crate::state::utc_timestamp(&s.0).map(Time)))
}

#[derive(Deserialize)]
struct Row<'a> {
    #[serde(borrow)]
    id: ItemId<'a>,
    #[serde(borrow)]
    branch_group: Option<Record<Group<'a>>>,
    #[serde(borrow)]
    fold: Option<Record<FoldEnd<'a>>>,
    #[serde(default, deserialize_with = "time_hint")]
    ts: Option<Time>,
}

#[derive(Deserialize)]
struct FoldEnd<'a> {
    #[serde(borrow)]
    through_id: Option<ItemId<'a>>,
}

#[derive(Deserialize)]
struct Card<'a> {
    #[serde(borrow)]
    id: FeedId<'a>,
    #[serde(borrow)]
    after_item_id: Option<ItemId<'a>>,
    #[serde(default, deserialize_with = "time_hint")]
    at: Option<Time>,
}

#[derive(Deserialize)]
struct Group<'a> {
    group_id: GroupId,
    #[serde(borrow)]
    anchor_item_id: Option<ItemId<'a>>,
    current_index: NonZeroU32,
    total: NonZeroU32,
    versions: Vec<Record<Version>>,
}

#[derive(Deserialize)]
struct Version {
    branch_id: Option<BranchId>,
    version_index: NonZeroU32,
}

#[derive(Deserialize)]
struct Tail<'a> {
    branch_id: BranchId,
    #[serde(borrow)]
    anchor_item_id: Option<ItemId<'a>>,
}

#[derive(Deserialize)]
struct History<'a> {
    branch_id: BranchId,
    #[serde(borrow)]
    anchor_item_id: Option<ItemId<'a>>,
    #[serde(borrow)]
    replaced_item_id: Option<ItemId<'a>>,
    #[serde(borrow)]
    superseded_by_item_id: Option<ItemId<'a>>,
    version_index: NonZeroU32,
    total: Option<NonZeroU32>,
    return_version_index: Option<NonZeroU32>,
    #[serde(borrow)]
    items: Option<Vec<Record<Row<'a>>>>,
    #[serde(borrow)]
    feed: Option<Vec<Record<Card<'a>>>>,
}

// A duplicate key must not silently replace the history selected by the caller. The
// payload's own group can differ from the merged group on an older node, but not its ID.
fn payloads<'de, D: Deserializer<'de>>(d: D) -> Result<BTreeMap<BranchId, Record<History<'de>>>, D::Error> {
    struct Payloads;
    impl<'de> Visitor<'de> for Payloads {
        type Value = BTreeMap<BranchId, Record<History<'de>>>;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("a branch map")
        }

        fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Self::Value, A::Error> {
            let mut out = BTreeMap::new();
            while let Some((id, payload)) = map.next_entry::<BranchId, Record<History>>()? {
                if id.0.trim().is_empty() || id != payload.branch_id || out.insert(id, payload).is_some() {
                    return Err(de::Error::custom(INVALID));
                }
            }
            Ok(out)
        }
    }
    d.deserialize_map(Payloads)
}

#[derive(Serialize)]
pub(super) struct BranchView<'a> {
    viewing_history: bool,
    composer_read_only: bool,
    banner: Option<Banner>,
    visible_item_ids: Vec<&'a ItemId<'a>>,
    visible_feed_ids: Vec<&'a FeedId<'a>>,
    switchers: BTreeMap<&'a ItemId<'a>, Switcher<'a>>,
    tail_disclosure: Option<Disclosure<'a>>,
}

#[derive(Serialize)]
struct Banner {
    version_index: NonZeroU32,
    total: NonZeroU32,
    return_version_index: NonZeroU32,
}

#[derive(Serialize)]
struct Disclosure<'a> {
    count: usize,
    branch_ids: Vec<&'a BranchId>,
}

#[derive(Serialize)]
struct Switcher<'a> {
    group_id: &'a GroupId,
    current_index: NonZeroU32,
    total: NonZeroU32,
    can_prev: bool,
    can_next: bool,
}

impl Group<'_> {
    fn valid(&self) -> bool {
        let mut indices = BTreeSet::new();
        let mut ids = BTreeSet::new();
        !self.group_id.0.trim().is_empty()
            && self.current_index <= self.total
            && self.versions.iter().all(|v| {
                v.version_index <= self.total
                    && indices.insert(v.version_index)
                    && v.branch_id
                        .as_ref()
                        .is_none_or(|id| !id.0.trim().is_empty() && ids.insert(id))
            })
    }

    fn switcher(&self, index: NonZeroU32) -> Switcher<'_> {
        Switcher {
            group_id: &self.group_id,
            current_index: index,
            total: self.total,
            can_prev: index.get() > 1,
            can_next: index < self.total,
        }
    }
}

impl ItemId<'_> {
    fn line(&self) -> &str {
        self.0.split('#').next().unwrap_or_default()
    }
}

impl History<'_> {
    fn rows(&self) -> &[Record<Row<'_>>] {
        self.items.as_deref().unwrap_or_default()
    }

    // A node and the hub may have split the same line at different block suffixes.
    // Only put a switcher on a row that actually exists in the selected version.
    fn target(&self) -> Option<&ItemId<'_>> {
        let rows = self.rows();
        let exact = self.replaced_item_id.as_ref().filter(|id| !id.0.is_empty());
        exact
            .and_then(|id| {
                rows.iter()
                    .find(|r| r.id == *id)
                    .or_else(|| rows.iter().find(|r| r.id.line() == id.line()))
            })
            .or_else(|| rows.first())
            .map(|row| &row.id)
    }
}

impl Snapshot<'_> {
    fn prefix(&self, group: Option<(usize, &Group<'_>)>, history: &History<'_>) -> &[Record<Row<'_>>] {
        let rows = &self.active_items;
        // A missing anchor can come from the merged group or the detached summary.
        // An explicit empty anchor means the cut was before the first message.
        let anchor = group
            .and_then(|(_, g)| g.anchor_item_id.as_ref())
            .or(history.anchor_item_id.as_ref())
            .or_else(|| {
                self.tail_branches
                    .iter()
                    .find(|tail| tail.branch_id == history.branch_id)?
                    .anchor_item_id
                    .as_ref()
            });
        if let Some(anchor) = anchor {
            if anchor.0.is_empty() {
                return &[];
            }
            if let Some(i) = rows
                .iter()
                .position(|r| &r.id == anchor || r.fold.as_ref().and_then(|f| f.through_id.as_ref()) == Some(anchor))
                .or_else(|| rows.iter().rposition(|r| r.id.line() == anchor.line()))
            {
                return &rows[..=i];
            }
        }
        // A paged-out anchor must not expose the active replacement or anything after it.
        let end = group.map(|(i, _)| i).or_else(|| {
            let id = history.superseded_by_item_id.as_ref().filter(|id| !id.0.is_empty())?;
            rows.iter().position(|r| r.id.line() == id.line())
        });
        &rows[..end.unwrap_or(0)]
    }

    pub(super) fn view(&self) -> Result<BranchView<'_>, &'static str> {
        let selected = self.selected_branch.as_ref();
        let mut seen = BTreeSet::new();
        if selected.is_some_and(|s| s.branch_id.0.trim().is_empty() || s.group_id.0.trim().is_empty())
            || self
                .tail_branches
                .iter()
                .any(|t| t.branch_id.0.trim().is_empty() || !seen.insert(&t.branch_id))
            || self
                .active_items
                .iter()
                .filter_map(|r| r.branch_group.as_deref())
                .any(|g| !g.valid())
        {
            return Err(INVALID);
        }
        let history = selected.and_then(|s| self.branch_payloads.get(&s.branch_id));
        let group = selected.and_then(|s| {
            self.active_items.iter().enumerate().find_map(|(i, row)| {
                let g = row.branch_group.as_deref()?;
                (g.group_id == s.group_id).then_some((i, g))
            })
        });
        let prefix = match history {
            Some(payload) => self.prefix(group, payload),
            None => &self.active_items,
        };
        let mut view = BranchView {
            viewing_history: history.is_some(),
            composer_read_only: history.is_some(),
            banner: None,
            visible_item_ids: Vec::with_capacity(prefix.len() + history.map_or(0, |h| h.rows().len())),
            visible_feed_ids: Vec::new(),
            switchers: BTreeMap::new(),
            tail_disclosure: None,
        };
        // Check only visible identities. Reuse the prefix index for feed membership
        // before inserting any history IDs: a suffix must never retain an active card.
        let mut items = BTreeSet::new();
        for row in prefix {
            if row.id.0.trim().is_empty() || !items.insert(&row.id) {
                return Err(INVALID);
            }
            view.visible_item_ids.push(&row.id);
            if let Some(g) = row.branch_group.as_deref().filter(|g| g.total.get() > 1) {
                view.switchers.insert(&row.id, g.switcher(g.current_index));
            }
        }
        if let Some(payload) = history {
            let end = prefix.last().and_then(|r| r.ts);
            let kept = self.active_feed.iter().filter(|card| match &card.after_item_id {
                Some(id) => items.contains(id),
                None => card.at.zip(end).is_some_and(|(at, end)| at <= end),
            });
            // The same card can arrive in a catch-up and the branch snapshot. Preserve
            // first visible order without letting an excluded active card hide the old one.
            let mut seen = BTreeSet::new();
            view.visible_feed_ids.extend(
                kept.chain(payload.feed.iter().flatten())
                    .map(|c| &c.id)
                    .filter(|id| seen.insert(*id)),
            );
            for row in payload.rows() {
                if row.id.0.trim().is_empty() || !items.insert(&row.id) {
                    return Err(INVALID);
                }
                view.visible_item_ids.push(&row.id);
            }
            let version = group.and_then(|(_, g)| {
                g.versions
                    .iter()
                    .find(|v| v.branch_id.as_ref() == Some(&payload.branch_id))
                    .map(|v| (g, v.version_index))
            });
            view.banner = if let Some((g, index)) = version {
                if g.total.get() > 1
                    && let Some(id) = payload.target()
                {
                    view.switchers.insert(id, g.switcher(index));
                }
                Some(Banner {
                    version_index: index,
                    total: g.total,
                    return_version_index: g.current_index,
                })
            } else {
                // Older standalone snapshots can omit both counts. They are still read-only.
                payload
                    .total
                    .zip(payload.return_version_index)
                    .map(|(total, return_version_index)| Banner {
                        version_index: payload.version_index,
                        total,
                        return_version_index,
                    })
            };
        } else {
            view.visible_feed_ids.extend(self.active_feed.iter().map(|c| &c.id));
            if !self.tail_branches.is_empty() {
                view.tail_disclosure = Some(Disclosure {
                    count: self.tail_branches.len(),
                    branch_ids: self.tail_branches.iter().map(|t| &t.branch_id).collect(),
                });
            }
        }
        if view.visible_feed_ids.iter().any(|id| id.0.trim().is_empty())
            || view
                .banner
                .as_ref()
                .is_some_and(|b| b.version_index > b.total || b.return_version_index > b.total)
        {
            return Err(INVALID);
        }
        Ok(view)
    }
}
