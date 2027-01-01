//! Counts and places for already filed rows. No ranking, session lookup or inference from done_at.

#![forbid(unsafe_code)]

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use crate::ids_wire::TodoID;
use crate::projection_input::{Record, word};

#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Section {
    NeedsYou,
    CanWait,
    Working,
    Waiting,
    Todo,
    JustFinished,
    Someday,
    Done,
}

impl Section {
    pub const ALL: [Self; 8] = [
        Self::NeedsYou,
        Self::CanWait,
        Self::Working,
        Self::Waiting,
        Self::Todo,
        Self::JustFinished,
        Self::Someday,
        Self::Done,
    ];
}

#[derive(Clone, Copy, Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Reason {
    FailedStart,
    AgentAsks,
    Interrupted,
    StoppedUnfinished,
    OwnerDecides,
    Verify,
    StepsProposed,
    Signin,
    CanWait,
    AwaitsReply,
    PersonaWorking,
    AgentRunning,
    Starting,
    Queued,
    Background,
    ClosedUnseen,
    Completed,
    Canceled,
    Reported,
    Superseded,
    Parked,
    FinishedUnseen,
    FinishedRecent,
    PrOpen,
    UsageLimit,
    ComputerOffline,
    ScheduledReport,
    SomeoneElse,
    FinishedSeen,
    Deferred,
    #[default]
    Rest,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
struct ProjectSlug(String);

#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
struct ManagerId(String);

#[derive(Default)]
struct Titles(BTreeMap<ProjectSlug, String>);

impl<'de> Deserialize<'de> for Titles {
    fn deserialize<D: serde::Deserializer<'de>>(decoder: D) -> Result<Self, D::Error> {
        struct Unique;
        impl<'de> serde::de::Visitor<'de> for Unique {
            type Value = Titles;

            fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                f.write_str("titles by unique project slug")
            }

            fn visit_map<A: serde::de::MapAccess<'de>>(self, mut map: A) -> Result<Titles, A::Error> {
                let mut titles = Titles::default();
                while let Some((slug, title)) = map.next_entry()? {
                    if titles.0.insert(slug, title).is_some() {
                        return Err(serde::de::Error::custom("duplicate project slug"));
                    }
                }
                Ok(titles)
            }
        }
        decoder.deserialize_map(Unique)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct TodoFiled {
    id: TodoID,
    part_of: Option<TodoID>,
    #[serde(deserialize_with = "word")]
    section: Section,
    closed: bool,
    quiet: bool,
    #[serde(default, deserialize_with = "word")]
    reason: Reason,
    for_briefing: Option<bool>,
    #[serde(default)]
    ask_present: bool,
    #[serde(default)]
    supervision_needs_user: bool,
    #[serde(default)]
    delivery_owner: bool,
    #[serde(default)]
    independent_ask: bool,
    project: Option<ProjectSlug>,
}

impl TodoFiled {
    fn needs_attention(&self) -> bool {
        if self.quiet || self.section != Section::NeedsYou {
            return false;
        }
        // Missing is not an explicit release. Only the row's own held decision is suppressed.
        let held = self.reason == Reason::CanWait && self.for_briefing != Some(false);
        !held || !(self.ask_present || self.supervision_needs_user) || self.delivery_owner || self.independent_ask
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct List {
    rows: Vec<Record<TodoFiled>>,
    #[serde(default)]
    projects: Titles,
    manager: Option<ManagerId>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Merge {
    managers: Vec<Record<List>>,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum Request {
    Single(Record<List>),
    Merge(Record<Merge>),
}

#[derive(Deserialize)]
#[serde(transparent)]
pub struct Input(Request);

#[derive(Serialize)]
pub struct TodoCounts {
    pub open: usize,
    pub needs_you: usize,
    pub in_progress: usize,
    pub sections: BTreeMap<Section, usize>,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum PlaceKind {
    All,
    Today,
    Upcoming,
    Project,
}

#[derive(Serialize)]
struct Place<'a> {
    id: String,
    kind: PlaceKind,
    title: &'a str,
    needs_you: usize,
    #[serde(skip_serializing_if = "Option::is_none")]
    project: Option<&'a ProjectSlug>,
    #[serde(skip_serializing_if = "Option::is_none")]
    manager: Option<&'a ManagerId>,
}

#[derive(Serialize)]
pub struct TodoPlaces<'a> {
    pub counts: TodoCounts,
    places: Vec<Place<'a>>,
}

/// Scope both the parent index and the project totals to one manager. A non-closed Someday
/// parent can carry a step even though neither contributes to the open count.
fn add_list<'a>(list: &'a List, out: &mut TodoPlaces<'a>) -> Result<(), &'static str> {
    let mut closed = BTreeMap::new();
    for row in &list.rows {
        if row.id.as_str().trim().is_empty() || closed.insert(&row.id, row.closed).is_some() {
            return Err("todo_counts: missing or duplicate row id");
        }
    }
    let mut projects = BTreeMap::new();
    let counts = &mut out.counts;
    for row in &list.rows {
        if !row.id.as_str().starts_with("todo_od_")
            && let Some(parent) = &row.part_of
            && parent != &row.id
            && closed.get(parent) == Some(&false)
        {
            continue;
        }
        *counts.sections.entry(row.section).or_default() += 1;
        let needs = usize::from(row.needs_attention());
        counts.needs_you += needs;
        counts.in_progress += usize::from(matches!(row.section, Section::Working | Section::Waiting));
        if !row.closed && row.section != Section::Someday {
            counts.open += 1;
            if let Some(slug) = &row.project
                && !slug.0.is_empty()
            {
                *projects.entry(slug).or_insert(0) += needs;
            }
        }
    }
    // String order is UTF-8 byte order. A project with no immediate alerts still has a place.
    for (slug, needs_you) in projects {
        let title = list.projects.0.get(slug).filter(|t| !t.is_empty()).unwrap_or(&slug.0);
        out.places.push(Place {
            id: format!("project:{}", slug.0),
            kind: PlaceKind::Project,
            title,
            needs_you,
            project: Some(slug),
            manager: list.manager.as_ref(),
        });
    }
    Ok(())
}

/// A single list has unstamped projects. A hub replay supplies the participating lists in
/// default-first order; identical slugs in two lists must not merge into one project.
pub fn project(input: &Input) -> Result<TodoPlaces<'_>, &'static str> {
    let mut out = TodoPlaces {
        counts: TodoCounts {
            open: 0,
            needs_you: 0,
            in_progress: 0,
            sections: Section::ALL.map(|s| (s, 0)).into(),
        },
        places: [
            ("all", PlaceKind::All),
            ("today", PlaceKind::Today),
            ("upcoming", PlaceKind::Upcoming),
        ]
        .into_iter()
        .map(|(id, kind)| Place {
            id: id.into(),
            kind,
            title: "",
            needs_you: 0,
            project: None,
            manager: None,
        })
        .collect(),
    };
    match &input.0 {
        Request::Single(list) => {
            if list.manager.is_some() {
                return Err("todo_counts: manager outside merge");
            }
            add_list(list, &mut out)?;
        }
        Request::Merge(merge) => {
            let mut seen = BTreeSet::new();
            if merge.managers.is_empty() {
                return Err("todo_counts: no participating managers");
            }
            for list in &merge.managers {
                let manager = list.manager.as_ref().ok_or("todo_counts: missing manager")?;
                if manager.0.trim().is_empty() || !seen.insert(manager) {
                    return Err("todo_counts: empty or duplicate manager");
                }
                add_list(list, &mut out)?;
            }
        }
    }
    out.places[0].needs_you = out.counts.needs_you;
    Ok(out)
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Input = serde_json::from_str(json).map_err(|_| "todo_counts: invalid filed list")?;
    serde_json::to_string(&project(&input)?).map_err(|_| "todo_counts: invalid result")
}
