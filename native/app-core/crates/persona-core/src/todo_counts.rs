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
    // Outside decisions associate with other work but never contribute an alert to it.
    fn step_parent(&self) -> Option<&TodoID> {
        let parent = self.part_of.as_ref()?;
        (parent != &self.id && !self.id.as_str().starts_with("todo_od_")).then_some(parent)
    }

    fn needs_attention(&self, step_alert: impl FnOnce() -> bool) -> bool {
        if self.quiet || self.section != Section::NeedsYou {
            return false;
        }
        // Missing is not an explicit release. Only the row's own held decision is suppressed.
        let held = self.reason == Reason::CanWait && self.for_briefing != Some(false);
        // Consult the step index only if this row cannot alert on its own.
        !held
            || !(self.ask_present || self.supervision_needs_user)
            || self.delivery_owner
            || self.independent_ask
            || step_alert()
    }
}

/// The hub considers an immediate step independently. Apple's fallback only tests the carrier's own facts.
#[derive(Clone, Copy, Default, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Reader {
    #[default]
    Hub,
    AppleFallback,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct List {
    rows: Vec<Record<TodoFiled>>,
    #[serde(default, deserialize_with = "word")]
    reader: Reader,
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

/// Only facts that cannot be recovered from a section total need separate counters.
/// Fixed places and the progress subtotal are derived once when encoding the replay.
#[derive(Default)]
pub struct Projection<'a> {
    open: usize,
    alerts: usize,
    sections: [usize; Section::ALL.len()],
    projects: Vec<Project<'a>>,
}

struct Project<'a> {
    manager: Option<&'a ManagerId>,
    slug: &'a ProjectSlug,
    title: &'a str,
    alerts: usize,
}

impl Projection<'_> {
    pub fn section(&self, section: Section) -> usize {
        self.sections[section as usize]
    }

    pub fn in_progress(&self) -> usize {
        self.section(Section::Working) + self.section(Section::Waiting)
    }
}

// The replay is an output adapter only. Generated client types own the TodoPlaces wire contract.
// Keep fixed places out of the reduction: they repeat existing totals, not independent state.
#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "snake_case")]
enum PlaceKind {
    All,
    Today,
    Upcoming,
    Project,
}

struct Places<'a>(&'a Projection<'a>);

impl Serialize for Places<'_> {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        use serde::ser::SerializeSeq;
        #[derive(Serialize)]
        struct Fixed {
            id: PlaceKind,
            kind: PlaceKind,
            title: &'static str,
            needs_you: usize,
        }
        let mut places = serializer.serialize_seq(Some(3 + self.0.projects.len()))?;
        for (kind, needs_you) in [
            (PlaceKind::All, self.0.alerts),
            (PlaceKind::Today, 0),
            (PlaceKind::Upcoming, 0),
        ] {
            places.serialize_element(&Fixed {
                id: kind,
                kind,
                title: "",
                needs_you,
            })?;
        }
        for project in &self.0.projects {
            places.serialize_element(project)?;
        }
        places.end()
    }
}

impl Serialize for Project<'_> {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        use serde::ser::SerializeMap;
        let mut place = serializer.serialize_map(Some(5 + usize::from(self.manager.is_some())))?;
        place.serialize_entry("id", &format_args!("project:{}", self.slug.0))?;
        place.serialize_entry("kind", &PlaceKind::Project)?;
        place.serialize_entry("title", self.title)?;
        place.serialize_entry("project", self.slug)?;
        place.serialize_entry("needs_you", &self.alerts)?;
        if let Some(manager) = self.manager {
            place.serialize_entry("manager", manager)?;
        }
        place.end()
    }
}

struct Sections<'a>(&'a Projection<'a>);

impl Serialize for Sections<'_> {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        // ALL is already in the Section order used by the former sorted map.
        serializer.collect_map(Section::ALL.map(|s| (s, self.0.section(s))))
    }
}

struct Totals<'a>(&'a Projection<'a>);

impl Serialize for Totals<'_> {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        use serde::ser::SerializeStruct;
        let mut totals = serializer.serialize_struct("Totals", 4)?;
        totals.serialize_field("open", &self.0.open)?;
        totals.serialize_field("needs_you", &self.0.alerts)?;
        totals.serialize_field("in_progress", &self.0.in_progress())?;
        totals.serialize_field("sections", &Sections(self.0))?;
        totals.end()
    }
}

impl Serialize for Projection<'_> {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        use serde::ser::SerializeStruct;
        let mut result = serializer.serialize_struct("Projection", 2)?;
        result.serialize_field("counts", &Totals(self))?;
        result.serialize_field("places", &Places(self))?;
        result.end()
    }
}

/// Scope both the parent index and the project totals to one manager. A non-closed Someday
/// parent can carry a step even though neither contributes to the open count.
fn add_list<'a>(list: &'a List, out: &mut Projection<'a>) -> Result<(), &'static str> {
    let mut by_id = Vec::with_capacity(list.rows.len());
    let mut alerted_parents = BTreeSet::new();
    for row in &list.rows {
        if row.id.as_str().trim().is_empty() {
            return Err("todo_counts: missing or duplicate row id");
        }
        by_id.push(row);
        // RowAttention tests direct, open steps independently of the carrier's own hold.
        // A set keeps this independent of list order and coalesces multiple sibling alerts.
        if list.reader == Reader::Hub
            && !row.closed
            && let Some(parent) = row.step_parent()
            && row.needs_attention(|| false)
        {
            alerted_parents.insert(parent);
        }
    }
    // One flat index handles validation and parent lookups. It never changes row order.
    by_id.sort_unstable_by_key(|row| &row.id);
    if by_id.windows(2).any(|pair| pair[0].id == pair[1].id) {
        return Err("todo_counts: missing or duplicate row id");
    }
    let mut projects = BTreeMap::new();
    for row in &list.rows {
        if row.step_parent().is_some_and(|parent| {
            // A short scan costs less than several ordered string comparisons on small lists.
            if by_id.len() <= 16 {
                by_id.iter().any(|p| p.id == *parent && !p.closed)
            } else {
                by_id
                    .binary_search_by_key(&parent, |p| &p.id)
                    .is_ok_and(|i| !by_id[i].closed)
            }
        }) {
            continue;
        }
        out.sections[row.section as usize] += 1;
        let needs = usize::from(row.needs_attention(|| !row.closed && alerted_parents.contains(&row.id)));
        out.alerts += needs;
        if !row.closed && row.section != Section::Someday {
            out.open += 1;
            if let Some(slug) = &row.project
                && !slug.0.is_empty()
            {
                *projects.entry(slug).or_insert(0) += needs;
            }
        }
    }
    // String order is UTF-8 byte order. A project with no immediate alerts still has a place.
    out.projects.reserve(projects.len());
    for (slug, needs_you) in projects {
        let title = list.projects.0.get(slug).filter(|t| !t.is_empty()).unwrap_or(&slug.0);
        out.projects.push(Project {
            title,
            slug,
            alerts: needs_you,
            manager: list.manager.as_ref(),
        });
    }
    Ok(())
}

/// A single list has unstamped projects. A hub replay supplies the participating lists in
/// default-first order; identical slugs in two lists must not merge into one project.
pub fn project(input: &Input) -> Result<Projection<'_>, &'static str> {
    let mut out = Projection::default();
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
    Ok(out)
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    // Decode straight into the same two closed variants in declaration order. The
    // untagged derive otherwise buffers every field of every row before trying
    // either shape. A merge starts with `managers`, rejected by List at the key.
    let request = serde_json::from_str(json)
        .map(Request::Single)
        .or_else(|_| serde_json::from_str(json).map(Request::Merge))
        .map_err(|_| "todo_counts: invalid filed list")?;
    let input = Input(request);
    let output = project(&input)?;
    let mut bytes = Vec::with_capacity(384 + output.projects.len() * 96);
    serde_json::to_writer(&mut bytes, &output).map_err(|_| "todo_counts: invalid result")?;
    String::from_utf8(bytes).map_err(|_| "todo_counts: invalid result")
}
