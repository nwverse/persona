//! The list and bar select the same rows. Only the list needs to order them or produce row references.

use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};

use serde::{Deserialize, Serialize};

use super::{Item, Section, validate_items};
use crate::ids_wire::{InboxItemID, InteractionID, MachineID, SessionID};
use crate::projection_input::{Record, Time};

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Snapshot<S> {
    items: Vec<Record<Item>>,
    interactions: Vec<Record<Interaction>>,
    sessions: Vec<Record<Session>>,
    mutes: Record<Mutes>,
    pub(super) settings: Record<S>,
    pub(super) done_days_total: Option<u64>,
}

#[derive(Debug, Deserialize)]
pub(super) struct Session {
    machine_id: MachineID,
    session_id: SessionID,
    space_name: Option<String>,
}

#[derive(Debug, Deserialize)]
struct Interaction {
    id: InteractionID,
    machine_id: MachineID,
    session_id: SessionID,
    kind: String,
    created_at: Option<Time>,
    session_title: Option<String>,
    summary: Option<String>,
    title: String,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Mutes {
    sessions: BTreeSet<String>,
    spaces: BTreeSet<String>,
    allowed: BTreeSet<String>,
}

fn valid_key(machine: &str, name: &str) -> bool {
    !machine.trim().is_empty() && !machine.contains('/') && !name.trim().is_empty()
}

impl Mutes {
    fn validate(&self) -> Result<(), &'static str> {
        for key in self.sessions.iter().chain(&self.spaces).chain(&self.allowed) {
            // Session IDs and space names are opaque; only the first slash separates the machine.
            if !key
                .split_once('/')
                .is_some_and(|(machine, name)| valid_key(machine, name))
            {
                return Err("invalid mute key");
            }
        }
        Ok(())
    }

    fn muted(&self, card: &Interaction, space_muted: bool) -> bool {
        if self.sessions.is_empty() && !space_muted {
            return false;
        }
        let key = format!("{}/{}", card.machine_id, card.session_id);
        self.sessions.contains(&key) || (space_muted && !self.allowed.contains(&key))
    }
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Mode {
    #[serde(flatten)]
    filter: Filter,
    expanded: Vec<Section>,
}

#[derive(Debug, Deserialize)]
#[serde(try_from = "String")]
enum Kind {
    Any,
    Group,
    Agent,
    Exact(String),
}

impl TryFrom<String> for Kind {
    type Error = &'static str;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        match value.as_str() {
            "" => Ok(Self::Any),
            "group" => Ok(Self::Group),
            "agent" => Ok(Self::Agent),
            "mention" | "dm" | "mail" => Ok(Self::Exact(value)),
            _ => Err("unknown kind filter"),
        }
    }
}

#[derive(Debug, Deserialize)]
pub(super) struct Filter {
    source: String,
    kind: Kind,
    query: String,
}

impl Filter {
    pub(super) fn filtered(&self) -> bool {
        !self.source.is_empty() || !matches!(self.kind, Kind::Any)
    }

    pub(super) fn searching(&self) -> bool {
        !self.query.is_empty()
    }

    fn matches(&self, item: &Item, search: &mut Search) -> bool {
        if !self.source.is_empty() && self.source != item.account {
            return false;
        }
        let kind = match &self.kind {
            Kind::Any => true,
            Kind::Exact(kind) => item.kind == *kind,
            Kind::Group => matches!(item.kind.as_str(), "group" | "bot"),
            Kind::Agent => false,
        };
        kind && search.matches([
            Some(&item.title),
            item.sender.as_ref(),
            Some(&item.preview),
            item.summary.as_ref(),
        ])
    }
}

/// Kotlin's `contains(ignoreCase = true)` compares individual characters. Whole-word
/// lowercasing makes sigma position-dependent; full folding can expand sharp s into two letters.
fn search_key(text: &str, key: &mut String) {
    key.clear();
    if text.is_ascii() {
        key.push_str(text);
        key.make_ascii_lowercase();
        return;
    }
    key.extend(text.chars().map(|ch| {
        if ch.is_ascii() {
            return ch.to_ascii_lowercase();
        }
        let mut upper = ch.to_uppercase();
        let single = match (upper.next(), upper.next()) {
            (Some(only), None) => only,
            _ => ch,
        };
        // Simple lowercase of dotted capital I is i, without the combining dot.
        single.to_lowercase().next().unwrap_or(single)
    }));
}

#[derive(Default)]
struct Search {
    query: String,
    field: String,
}

impl Search {
    fn matches<const N: usize>(&mut self, fields: [Option<&String>; N]) -> bool {
        self.query.is_empty()
            || fields.into_iter().flatten().any(|text| {
                search_key(text, &mut self.field);
                self.field.contains(&self.query)
            })
    }
}

#[derive(Default)]
pub(super) struct Rows<'a> {
    items: BTreeMap<Section, Vec<&'a Item>>,
    waiting: Vec<&'a Interaction>,
    action_count: usize,
}

impl Rows<'_> {
    pub(super) fn count(&self, section: Section) -> usize {
        let cards = if section == Section::Action {
            self.waiting.len()
        } else {
            0
        };
        cards + self.items.get(&section).map_or(0, Vec::len)
    }
}

impl<S> Snapshot<S> {
    pub(super) fn select(&self, filter: &Filter) -> Result<Rows<'_>, &'static str> {
        validate_items(&self.items)?;
        self.mutes.validate()?;
        let mut spaces = HashMap::with_capacity(self.sessions.len());
        for session in &self.sessions {
            let muted = !self.mutes.spaces.is_empty()
                && session.space_name.as_ref().is_some_and(|name| {
                    !name.is_empty() && self.mutes.spaces.contains(&format!("{}/{name}", session.machine_id))
                });
            let key = (&session.machine_id, &session.session_id);
            if !valid_key(key.0.as_str(), key.1.as_str()) || spaces.insert(key, muted).is_some() {
                return Err("invalid or duplicate session");
            }
        }
        let mut rows = Rows::default();
        let mut search = Search::default();
        search_key(&filter.query, &mut search.query);
        for item in &self.items {
            let section = item.section();
            // Unlike the bar and section headers this count includes filtered items, never cards.
            rows.action_count += usize::from(section == Section::Action);
            if filter.matches(item, &mut search) {
                rows.items.entry(section).or_default().push(item);
            }
        }
        let show_cards = filter.source.is_empty() && matches!(filter.kind, Kind::Any | Kind::Agent);
        let mut ids = HashSet::with_capacity(self.interactions.len());
        for card in &self.interactions {
            if !valid_key(card.machine_id.as_str(), card.session_id.as_str())
                || card.id.as_str().trim().is_empty()
                || card.kind.trim().is_empty()
                || !ids.insert(&card.id)
            {
                return Err("invalid or duplicate interaction");
            }
            // A pending card need not have a session in the list. Session mutes still apply.
            let space_muted = spaces
                .get(&(&card.machine_id, &card.session_id))
                .copied()
                .unwrap_or(false);
            if show_cards
                && !self.mutes.muted(card, space_muted)
                && search.matches([card.session_title.as_ref(), card.summary.as_ref(), Some(&card.title)])
            {
                rows.waiting.push(card);
            }
        }
        Ok(rows)
    }
}

/// Sort only the slots sharing a real instant, even if separated by other rows. Sorting the
/// whole cache by timestamp would move optimistic updates; a missing timestamp has no peers.
fn break_update_ties(items: &mut [&Item]) {
    // Group indices, not the rows themselves. Keep positions in input order within a tie and
    // reuse one scratch list instead of allocating a vector for every distinct instant.
    let mut slots = Vec::with_capacity(items.len());
    for (i, item) in items.iter().enumerate() {
        if item.updated_at.is_some() {
            slots.push(i);
        }
    }
    slots.sort_unstable_by_key(|&i| (items[i].updated_at, i));
    let mut tied = Vec::new();
    let mut rest = slots.as_slice();
    while let Some(&first) = rest.first() {
        let time = items[first].updated_at;
        let len = rest.iter().take_while(|&&i| items[i].updated_at == time).count();
        let (positions, tail) = rest.split_at(len);
        rest = tail;
        if len > 1 {
            tied.extend(positions.iter().map(|&i| items[i]));
            tied.sort_unstable_by_key(|item| &item.id);
            for (&index, item) in positions.iter().zip(tied.drain(..)) {
                items[index] = item;
            }
        }
    }
}

/// Opaque caller text. The projection never interprets or translates these headings.
#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Titles {
    action: String,
    working: String,
    fyi: String,
    noise: String,
    done: String,
}

impl Titles {
    fn get(&self, section: Section) -> &str {
        match section {
            Section::Action => &self.action,
            Section::Working => &self.working,
            Section::Fyi => &self.fyi,
            Section::Noise => &self.noise,
            Section::Done => &self.done,
        }
    }
}

#[derive(Clone, Copy, Serialize)]
#[serde(tag = "type", content = "id", rename_all = "snake_case")]
enum Row<'a> {
    Item(&'a InboxItemID),
    Interaction(&'a InteractionID),
}

#[derive(Serialize)]
struct Group<'a> {
    id: Section,
    title: &'a str,
    count: usize,
    rows: Vec<Row<'a>>,
    visible_rows: Vec<Row<'a>>,
    folded: bool,
}

#[derive(Serialize)]
pub(super) struct Groups<'a> {
    groups: Vec<Group<'a>>,
    action_count: usize,
    filter_counts: BTreeMap<Section, usize>,
}

impl Snapshot<Mode> {
    pub(super) fn groups<'a>(&'a self, titles: &'a Titles) -> Result<Groups<'a>, &'static str> {
        if self.done_days_total.is_some() || Section::ORDER.iter().any(|&id| titles.get(id).trim().is_empty()) {
            return Err("invalid list context");
        }
        let mut selected = self.select(&self.settings.filter)?;
        selected
            .waiting
            .sort_unstable_by_key(|card| (card.created_at, &card.id));
        let mut groups = Vec::new();
        for id in Section::ORDER {
            let count = selected.count(id);
            if count == 0 {
                continue;
            }
            let mut rows = Vec::with_capacity(count);
            if id == Section::Action {
                rows.extend(selected.waiting.iter().map(|card| Row::Interaction(&card.id)));
            }
            let mut items = selected.items.remove(&id).unwrap_or_default();
            if id == Section::Done {
                items.sort_unstable_by_key(|item| (Reverse(item.done_at), &item.id));
            } else {
                break_update_ties(&mut items);
            }
            rows.extend(items.into_iter().map(|item| Row::Item(&item.id)));
            let folded = id != Section::Working && !self.settings.expanded.contains(&id);
            groups.push(Group {
                id,
                title: titles.get(id),
                count,
                visible_rows: if folded { Vec::new() } else { rows.clone() },
                rows,
                folded,
            });
        }
        Ok(Groups {
            groups,
            action_count: selected.action_count,
            filter_counts: BTreeMap::new(),
        })
    }
}
