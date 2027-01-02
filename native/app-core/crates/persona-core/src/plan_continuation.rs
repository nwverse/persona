//! Replay each plan line at its creation time. A cleared link is not proof of a
//! failed start. Keep the whole page (including other conversations) for joins.

mod starts;

use std::collections::{BTreeMap, HashMap, HashSet};

use serde::{Deserialize, Deserializer, Serialize};

use crate::ids_wire::{ConversationID, MachineID, SessionID, TodoID};
use crate::projection_input::{Record, Text, Time, encode_sized, replay_record, web_whitespace, word};
use crate::state::utc_timestamp;
use starts::Work;

const INVALID: &str = "plan_continuation: invalid input";
const SAME_HANDOFF_MS: i128 = 120_000;

// Date.parse in the feed compares milliseconds, even for submillisecond links.
fn millis(raw: &str) -> Option<i128> {
    utc_timestamp(raw).map(|ns| ns.div_euclid(1_000_000))
}

fn link_time<'de, D: Deserializer<'de>>(d: D) -> Result<Option<i128>, D::Error> {
    Ok(Option::<Text>::deserialize(d)?.and_then(|raw| millis(&raw.0)))
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Feed {
    conversation: ConversationID,
    plans: Vec<Record<Dispatch>>,
    todos: Vec<Record<Work>>,
    now: Option<Time>,
}

#[derive(Deserialize, Eq, Hash, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct PlanKey(String);

#[derive(Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum DispatchState {
    Started,
    Open,
    Dismissed,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
struct Dispatch {
    id: PlanKey,
    conversation: ConversationID,
    #[serde(deserialize_with = "word")]
    state: DispatchState,
    #[serde(default, deserialize_with = "link_time")]
    created_at: Option<i128>,
    tasks: Vec<Record<Step>>,
}

fn title_key<'de, D: Deserializer<'de>>(d: D) -> Result<Option<String>, D::Error> {
    Ok(crate::todo::work_title_key(&Text::deserialize(d)?.0, web_whitespace))
}

#[derive(Deserialize)]
struct Step {
    #[serde(default, rename = "title", deserialize_with = "title_key")]
    title_key: Option<String>,
    todo_id: Option<TodoID>,
    continues: Option<TodoID>,
    reuse_todo: Option<TodoID>,
    reserved_todo_id: Option<TodoID>,
    todo_write_seq: Option<u64>,
    #[serde(default)]
    error: String,
    #[serde(default)]
    permission_deferred: bool,
    #[serde(default)]
    skipped: bool,
    covered_by: Option<Record<Covered>>,
    machine: Option<MachineID>,
    placement: Option<Record<Placement>>,
}

#[derive(Deserialize)]
struct Covered {}

#[derive(Deserialize)]
struct Placement {
    session_id: Option<SessionID>,
    choice: Option<MachineID>,
    target: Option<MachineID>,
    status: Option<String>,
}

fn nonempty(id: &Option<TodoID>) -> Option<&TodoID> {
    id.as_ref().filter(|s| !s.as_str().is_empty())
}

impl Step {
    fn continued(&self) -> Option<&TodoID> {
        nonempty(&self.continues).or_else(|| nonempty(&self.reuse_todo))
    }

    fn lost_link(&self) -> bool {
        nonempty(&self.todo_id).is_none()
            && self.error.is_empty()
            && !self.skipped
            && self.covered_by.is_none()
            && !self.permission_deferred
    }

    fn marked(&self) -> bool {
        self.todo_write_seq.unwrap_or_default() > 0
    }

    fn placed_session(&self) -> Option<&str> {
        let place = self.placement.as_ref()?;
        let session = place.session_id.as_ref()?.as_str().trim_matches(web_whitespace);
        let machine = [&place.choice, &place.target, &self.machine]
            .into_iter()
            .flatten()
            .map(|s| s.as_str().trim_matches(web_whitespace))
            .find(|s| !s.is_empty())?;
        (!session.is_empty() && machine != "auto" && place.status.as_deref() != Some("failed")).then_some(session)
    }
}

#[derive(Deserialize)]
struct Link {
    session_id: SessionID,
    #[serde(default, deserialize_with = "link_time")]
    linked_at: Option<i128>,
    released_at: Option<String>,
    dismissed_at: Option<String>,
    #[serde(default)]
    start_error: String,
    source: Option<String>,
}

impl Link {
    fn released(&self) -> bool {
        self.released_at.as_ref().is_some_and(|r| !r.is_empty())
    }

    fn released_time(&self) -> i128 {
        self.released_at
            .as_deref()
            .and_then(millis)
            .filter(|&n| n != 0)
            .or(self.linked_at)
            .unwrap_or_default()
    }
}

#[derive(Clone, Copy, Eq, PartialEq)]
enum Successor {
    Here,
    Elsewhere,
    Unseen,
}

#[derive(Default)]
struct Tenure {
    successor: Option<Successor>,
    until: Option<i128>,
}

// A currently linked task is authoritative even if another plan also names it.
// For cleared links, only later runs bound the time window. A direct holder at
// any date still decides which conversation has a replacement card.
// Only this conversation is rendered. Direct holders count even without dates;
// for indirect claims we need the first later timestamp, and whether *any* later
// claim is local. Equal timestamps never take a line over.
#[derive(Default)]
struct Claims<'a> {
    first: Option<&'a PlanKey>,
    multiple: bool,
}

impl<'a> Claims<'a> {
    fn add(&mut self, plan: &'a Dispatch) {
        self.multiple |= *self.first.get_or_insert(&plan.id) != &plan.id;
    }

    fn other_than(&self, plan: &Dispatch) -> bool {
        self.multiple || self.first.is_some_and(|id| id != &plan.id)
    }
}

#[derive(Default)]
struct Runs<'a> {
    all: Claims<'a>,
    direct_here: Claims<'a>,
    direct_elsewhere: bool,
    latest_here: Option<i128>,
    dates: Vec<i128>,
}

impl<'a> Runs<'a> {
    fn add(&mut self, plan: &'a Dispatch, here: bool, direct: bool) {
        self.all.add(plan);
        if direct {
            if here {
                self.direct_here.add(plan);
            } else {
                self.direct_elsewhere = true;
            }
        }
        if let Some(at) = plan.created_at {
            self.dates.push(at);
            if here {
                self.latest_here = self.latest_here.max(Some(at));
            }
        }
    }

    fn tenure(&self, plan: &Dispatch) -> Tenure {
        let until = plan
            .created_at
            .and_then(|from| self.dates.get(self.dates.partition_point(|&at| at <= from)).copied());
        let successor = if self.direct_here.other_than(plan)
            || plan
                .created_at
                .is_some_and(|from| self.latest_here.is_some_and(|at| at > from))
        {
            Some(Successor::Here)
        } else if self.direct_elsewhere || until.is_some() {
            Some(Successor::Elsewhere)
        } else {
            None
        };
        Tenure { successor, until }
    }
}

struct Page<'a> {
    plans: HashMap<&'a PlanKey, &'a Dispatch>,
    todos: HashMap<&'a TodoID, &'a Work>,
    legacy: HashMap<&'a PlanKey, &'a TodoID>,
    runs: HashMap<&'a TodoID, Runs<'a>>,
    retries: starts::Retries<'a>,
    covered: HashSet<&'a TodoID>,
}

impl<'a> Page<'a> {
    fn new(feed: &'a Feed) -> Result<Self, &'static str> {
        let mut page = Self {
            plans: HashMap::with_capacity(feed.plans.len()),
            todos: HashMap::with_capacity(feed.todos.len()),
            legacy: HashMap::new(),
            runs: HashMap::new(),
            retries: HashMap::new(),
            covered: HashSet::new(),
        };
        let mut made = HashMap::<&PlanKey, Vec<&TodoID>>::new();
        let mut links = 0;
        for todo in &feed.todos {
            if todo.id.as_str().trim().is_empty() || page.todos.insert(&todo.id, todo).is_some() {
                return Err(INVALID);
            }
            if let Some(plan) = &todo.plan_id {
                made.entry(plan).or_default().push(&todo.id);
            }
            links += todo.links().len();
            if todo
                .links()
                .iter()
                .any(|a| a.session_id.as_str().trim().is_empty() && a.start_error.is_empty())
            {
                return Err(INVALID);
            }
        }
        // Repeated references can fan a small page out into a quadratic number of
        // link/claim comparisons. Bound the work independently of the byte limit.
        let steps: usize = feed.plans.iter().map(|p| p.tasks.len()).sum();
        if steps.saturating_mul(steps + links + feed.plans.len()) > 8_388_608 {
            return Err(INVALID);
        }
        // Only a missing link on a started, error-free step can consult the
        // claim index (including legacy joins and reserved IDs).
        let track_runs = feed.plans.iter().any(|p| {
            p.state == DispatchState::Started
                && p.tasks
                    .iter()
                    .any(|t| nonempty(&t.todo_id).is_none() && t.error.is_empty())
        });
        for plan in &feed.plans {
            if plan.id.0.trim().is_empty()
                || plan.conversation.as_str().trim().is_empty()
                || page.plans.insert(&plan.id, plan).is_some()
            {
                return Err(INVALID);
            }
            if !track_runs || plan.state != DispatchState::Started {
                continue;
            }
            let here = plan.conversation == feed.conversation;
            let made_here = made.get(&plan.id);
            let mut held = HashSet::new();
            let mut bare = 0;
            for step in &plan.tasks {
                let link = nonempty(&step.todo_id);
                if let Some(id) = link.or_else(|| step.continued()) {
                    if made_here.is_some() {
                        held.insert(id);
                    }
                } else if step.lost_link() {
                    bare += 1;
                }
                if step.skipped || step.covered_by.is_some() {
                    continue;
                }
                if let Some(id) = link {
                    page.runs.entry(id).or_default().add(plan, here, true);
                } else if step.lost_link() {
                    if let Some(id) = step.continued() {
                        page.runs.entry(id).or_default().add(plan, here, false);
                    }
                    if let Some(id) = nonempty(&step.reuse_todo).filter(|&id| Some(id) != step.continued()) {
                        page.runs.entry(id).or_default().add(plan, here, false);
                    }
                }
            }
            // Pre-reservation hubs: the join is safe only when both sides are unique.
            if bare == 1
                && let Some(ids) = made_here
            {
                let mut free = ids.iter().copied().filter(|id| !held.contains(id));
                if let (Some(id), None) = (free.next(), free.next()) {
                    page.legacy.insert(&plan.id, id);
                }
            }
        }
        for runs in page.runs.values_mut() {
            runs.dates.sort_unstable();
        }
        page.covered = starts::covered(&feed.todos, feed.now);
        page.retries = page.index_retries(feed);
        Ok(page)
    }

    fn task_id(&self, plan: &'a Dispatch, step: &'a Step, check_others: bool) -> Option<&'a TodoID> {
        if let Some(id) = nonempty(&step.todo_id) {
            return Some(id);
        }
        if !step.error.is_empty() || plan.state != DispatchState::Started {
            return None;
        }
        if let Some(id) = step.continued() {
            return Some(id);
        }
        if let Some(id) = nonempty(&step.reserved_todo_id)
            && (step.marked()
                || self.todos.contains_key(id)
                || check_others && self.runs.get(id).is_some_and(|runs| runs.all.other_than(plan)))
        {
            return Some(id);
        }
        self.legacy.get(&plan.id).copied()
    }

    fn tenure(&self, plan: &Dispatch, step: &Step, id: &TodoID) -> Tenure {
        if nonempty(&step.todo_id).is_some() {
            return Tenure::default();
        }
        let mut run = self.runs.get(id).map(|runs| runs.tenure(plan)).unwrap_or_default();
        if run.successor.is_none() && step.marked() {
            run.successor = Some(Successor::Unseen);
        }
        run
    }
}

fn newest<'a>(links: impl Iterator<Item = &'a Link> + Clone) -> Vec<&'a Link> {
    let current = links.clone().filter(|a| !a.released());
    let time = |a: &Link| a.linked_at.unwrap_or_default();
    if let Some(last) = current.clone().map(time).max() {
        return current.filter(|a| last - time(a) <= SAME_HANDOFF_MS).collect();
    }
    // The first row wins a release-time tie.
    links
        .min_by_key(|a| std::cmp::Reverse(a.released_time()))
        .into_iter()
        .collect()
}

fn own_agents<'a>(links: impl Iterator<Item = &'a Link> + Clone, since: Option<i128>, run: &Tenure) -> Vec<&'a Link> {
    let undated = links.clone().any(|a| a.linked_at.is_none());
    if undated && run.successor.is_some() {
        return Vec::new();
    }
    let mut agents = if let Some(from) = since
        && !undated
    {
        let inside = links.filter(|a| {
            a.linked_at
                .is_some_and(|at| at >= from && run.until.is_none_or(|end| at < end))
        });
        let Some(first) = inside.clone().filter_map(|a| a.linked_at).min() else {
            return Vec::new();
        };
        inside
            .filter(|a| a.linked_at.is_some_and(|at| at - first <= SAME_HANDOFF_MS))
            .collect()
    } else {
        newest(links)
    };
    // Apply this after grouping: an unseen takeover cannot move the first wave.
    if run.successor == Some(Successor::Unseen) {
        agents.retain(|a| a.released());
    }
    agents
}

#[derive(Serialize)]
#[serde(rename_all = "lowercase")]
enum Waiting {
    Failed,
    Missing,
    Closed,
    Starting,
}

#[derive(Serialize)]
#[serde(untagged)]
enum LineCard<'a> {
    Agent {
        todo: Option<&'a TodoID>,
        agent: &'a str,
        superseded: bool,
    },
    Task {
        todo: Option<&'a TodoID>,
        agent: (),
        state: Waiting,
    },
}

impl<'a> Page<'a> {
    fn cards(&self, plan: &'a Dispatch, index: usize, step: &'a Step) -> Vec<LineCard<'a>> {
        if step.permission_deferred {
            return Vec::new();
        }
        let pending = |todo, state| vec![LineCard::Task { todo, agent: (), state }];
        if step.skipped || step.covered_by.is_some() {
            return pending(None, Waiting::Starting);
        }
        let id = self.task_id(plan, step, true);
        let todo = id.and_then(|id| self.todos.get(id).copied());
        let run = id.map(|id| self.tenure(plan, step, id)).unwrap_or_default();
        let placed = step
            .placed_session()
            .filter(|_| todo.is_none_or(|t| t.agents.is_none()));
        if let Some(t) = todo {
            let links = t
                .links()
                .iter()
                .map(|a| &**a)
                .filter(|a| a.source.as_deref() != Some("spawned") && a.start_error.is_empty());
            let own = own_agents(links.clone(), plan.created_at, &run);
            let superseded = run.successor.is_some() && !own.is_empty();
            let shown = if own.is_empty() && matches!(run.successor, Some(Successor::Elsewhere | Successor::Unseen)) {
                newest(links)
            } else {
                own
            };
            if !shown.is_empty() {
                return shown
                    .into_iter()
                    .map(|a| LineCard::Agent {
                        todo: id,
                        agent: a.session_id.as_str(),
                        superseded,
                    })
                    .collect();
            }
        }
        if run.successor == Some(Successor::Here) && placed.is_none() {
            return Vec::new();
        }
        if todo.is_some_and(|t| t.superseded() || self.covered.contains(&t.id))
            || (id.is_none() && self.retried(plan, index, step))
        {
            return pending(id, Waiting::Starting);
        }
        let error = todo
            .and_then(|t| t.failure(self, plan.created_at))
            .unwrap_or(&step.error);
        if !error.trim_matches(web_whitespace).is_empty() {
            return pending(id, Waiting::Failed);
        }
        if let Some(agent) = placed {
            return vec![LineCard::Agent {
                todo: id,
                agent,
                superseded: run.successor.is_some(),
            }];
        }
        let state = match todo {
            None if id.is_some() => Waiting::Missing,
            Some(t) if t.done() && !t.failed() => Waiting::Closed,
            _ => Waiting::Starting,
        };
        pending(id, state)
    }
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    let feed: Feed = replay_record(input).ok_or(INVALID)?;
    if feed.conversation.as_str().trim().is_empty() {
        return Err(INVALID);
    }
    let page = Page::new(&feed)?;
    let mut output = BTreeMap::new();
    let mut remaining = crate::REPLAY_LIMIT;
    let mut estimate = 2;
    for plan in feed.plans.iter().filter(|p| p.conversation == feed.conversation) {
        estimate += plan.id.0.len() + 6;
        let mut line = Vec::with_capacity(plan.tasks.len());
        for (index, step) in plan.tasks.iter().enumerate() {
            for card in page.cards(plan, index, step) {
                // Repeated links and IDs must not amplify a bounded request without limit.
                let (todo, agent) = match &card {
                    LineCard::Task { todo, .. } => (todo, ""),
                    LineCard::Agent { todo, agent, .. } => (todo, *agent),
                };
                let size = 32 + todo.map_or(0, |id| id.as_str().len()) + agent.len();
                remaining = remaining.checked_sub(size).ok_or(INVALID)?;
                estimate += size + 18;
                line.push(card);
            }
        }
        output.insert(&plan.id, line);
    }
    encode_sized(&output, estimate).ok_or(INVALID)
}
