//! One already scoped Inbox snapshot or selection trace (`spec/fixtures/inbox`). The caller
//! supplies pending interactions, their search titles and the list headings, never a clock.

#![forbid(unsafe_code)]

mod bar;
mod list;

use std::cmp::Reverse;
use std::collections::HashSet;

use serde::{Deserialize, Serialize};

use crate::ids_wire::InboxItemID;
use crate::projection_input::{Record, Time};
use bar::{Bar, Search, Selection};
use list::{Groups, Snapshot, Titles};

/// Only the operation and its input cross the boundary, plus caller-owned headings for `inbox_list`.
#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Operation>);

#[derive(Debug, Deserialize)]
#[serde(tag = "operation", rename_all = "snake_case", deny_unknown_fields)]
enum Operation {
    InboxItemState {
        input: Record<StateInput>,
    },
    HubInboxOrder {
        input: Record<OrderInput>,
    },
    InboxList {
        input: Record<Snapshot<list::Mode>>,
        section_titles: Record<Titles>,
    },
    InboxBar {
        input: Record<Snapshot<bar::Mode>>,
    },
    InboxBarLanding {
        input: Record<Landing>,
    },
    InboxBarSearch {
        input: Record<Search>,
    },
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct StateInput {
    items: Vec<Record<Item>>,
    // The original state probe includes an empty session inventory.
    sessions: Vec<Record<list::Session>>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct OrderInput {
    items: Vec<Record<Item>>,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct Landing {
    item: Record<Item>,
}

// The hub can add fields to individual records. Read only the list's fields, not message
// counts, unread flags, handling, source-specific details or localized follow-up text.
#[derive(Debug, Deserialize)]
struct Item {
    id: InboxItemID,
    account: String,
    kind: String,
    title: String,
    sender: Option<String>,
    preview: String,
    summary: Option<String>,
    tier: Option<String>,
    status: Option<String>,
    updated_at: Option<Time>,
    done_at: Option<Time>,
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case", try_from = "String")]
enum Section {
    Action,
    Working,
    Fyi,
    Noise,
    Done,
}

impl Section {
    const ORDER: [Self; 5] = [Self::Action, Self::Working, Self::Fyi, Self::Noise, Self::Done];

    fn open(status: &str) -> Option<Self> {
        match status {
            "action" => Some(Self::Action),
            "working" => Some(Self::Working),
            "fyi" => Some(Self::Fyi),
            "noise" => Some(Self::Noise),
            _ => None,
        }
    }
}

impl TryFrom<String> for Section {
    type Error = &'static str;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        if value == "done" {
            Ok(Self::Done)
        } else {
            Self::open(&value).ok_or("unknown section")
        }
    }
}

impl Item {
    // Working is a status, never a triage tier. An unknown nonempty tier is still triaged.
    fn triage(&self) -> Section {
        match self.tier.as_deref() {
            Some("fyi") => Section::Fyi,
            Some("noise") => Section::Noise,
            _ => Section::Action,
        }
    }

    fn section(&self) -> Section {
        if self.done_at.is_some() {
            Section::Done
        } else {
            self.status
                .as_deref()
                .and_then(Section::open)
                .unwrap_or_else(|| self.triage())
        }
    }
}

fn validate_items(items: &[Record<Item>]) -> Result<(), &'static str> {
    let mut ids = HashSet::with_capacity(items.len());
    for item in items {
        if item.id.as_str().trim().is_empty() || !ids.insert(&item.id) {
            return Err("invalid or duplicate item");
        }
    }
    Ok(())
}

#[derive(Serialize)]
struct ItemState<'a> {
    id: &'a InboxItemID,
    triage: Section,
    is_triaged: bool,
    is_done: bool,
}

#[derive(Serialize)]
#[serde(untagged)]
enum Output<'a> {
    State { items: Vec<ItemState<'a>> },
    Order { ids: Vec<&'a InboxItemID> },
    List(Groups<'a>),
    Bar(Bar),
    Landing { choice: Section },
    Search { after: Vec<Selection> },
}

/// Project a single operation. A rejected snapshot is distinct from a successful empty list.
pub fn project(input: &Input) -> Result<impl Serialize, &'static str> {
    Ok(match &*input.0 {
        Operation::InboxItemState { input } => {
            if !input.sessions.is_empty() {
                return Err("item state takes no sessions");
            }
            validate_items(&input.items)?;
            let items = input
                .items
                .iter()
                .map(|item| ItemState {
                    id: &item.id,
                    triage: item.triage(),
                    is_triaged: item.tier.as_ref().is_some_and(|tier| !tier.is_empty()),
                    is_done: item.done_at.is_some(),
                })
                .collect();
            Output::State { items }
        }
        Operation::HubInboxOrder { input } => {
            validate_items(&input.items)?;
            let mut items: Vec<_> = input.items.iter().collect();
            items.sort_unstable_by_key(|item| (Reverse(item.updated_at), &item.id));
            Output::Order {
                ids: items.into_iter().map(|item| &item.id).collect(),
            }
        }
        Operation::InboxList { input, section_titles } => Output::List(input.groups(section_titles)?),
        Operation::InboxBar { input } => Output::Bar(input.bar()?),
        Operation::InboxBarLanding { input } => {
            validate_items(std::slice::from_ref(&input.item))?;
            Output::Landing {
                choice: input.item.section(),
            }
        }
        Operation::InboxBarSearch { input } => Output::Search { after: input.replay() },
    })
}

/// Shared by the native bindings. Never echo a decoder error containing private snapshot text.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| "inbox: invalid input")?;
    let result = project(&input).map_err(|_| "inbox: invalid snapshot")?;
    serde_json::to_string(&result).map_err(|_| "inbox: invalid result")
}
