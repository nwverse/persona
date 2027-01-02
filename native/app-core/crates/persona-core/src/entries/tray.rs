//! The five entries in `expected.tray`, before transport pagination. Groups are independent of row order:
//! a counted step can belong to an uncounted or shelved root and still contribute one group.

use std::cmp::Reverse;
use std::collections::{HashMap, HashSet};

use serde::Serialize;

use super::input::Todo;
use super::{Input, Place, Row};
use crate::ids_wire::TodoID;

#[derive(Debug, Default, Serialize)]
pub struct Tray {
    pub running: Entry,
    pub verify: Entry,
    pub parked: Entry,
    pub review: Entry,
    pub finished: Entry,
}

#[derive(Debug, Default, Serialize)]
pub struct Entry {
    pub n: usize,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub rows: Vec<TrayRow>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub shelved: Vec<TrayRow>,
}

#[derive(Debug, Default, Serialize)]
pub struct TrayRow {
    pub key: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub root: Option<String>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub uncounted: bool,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub fresh: bool,
}

impl Entry {
    pub(super) fn keys(&self) -> Vec<String> {
        self.rows.iter().map(|row| row.key.clone()).collect()
    }

    fn count_groups(&self) -> usize {
        self.rows
            .iter()
            .filter(|r| !r.uncounted)
            .map(|r| r.root.as_ref().unwrap_or(&r.key))
            .collect::<HashSet<_>>()
            .len()
    }
}

type Parents<'a> = HashMap<&'a TodoID, &'a TodoID>;
type Roots<'a> = HashMap<&'a TodoID, Option<&'a TodoID>>;

/// Highest visible ancestor, through invisible intermediates. Walk each edge once without recursion. Members
/// of a cycle stand alone; a tail joins the first visible cycle member it reaches (web `trayTaskRoots`).
fn roots<'a>(parents: &Parents<'a>, visible: HashSet<&'a TodoID>) -> Roots<'a> {
    let mut resolved = HashMap::new();
    let mut path = Vec::new();
    let mut positions = HashMap::new();
    for &start in parents.keys().chain(visible.iter()) {
        if resolved.contains_key(start) {
            continue;
        }
        positions.clear();
        let mut id = start;
        let mut root = loop {
            if let Some(&known) = resolved.get(id) {
                break known;
            }
            if let Some(index) = positions.insert(id, path.len()) {
                let cycle = &path[index..];
                let mut nearest = cycle.iter().copied().find(|key| visible.contains(key));
                for &member in cycle.iter().rev() {
                    if visible.contains(member) {
                        nearest = Some(member);
                    }
                    resolved.insert(member, nearest);
                }
                path.truncate(index);
                break nearest;
            }
            path.push(id);
            let Some(&parent) = parents.get(id) else { break None };
            id = parent;
        };
        for member in path.drain(..).rev() {
            if root.is_none() && visible.contains(member) {
                root = Some(member);
            }
            resolved.insert(member, root);
        }
    }
    resolved
}

fn rooted(row: &Row<'_>, roots: &Roots<'_>) -> TrayRow {
    let id = &row.slot.todo.id;
    let root = roots
        .get(id)
        .copied()
        .flatten()
        .filter(|&root| root != id)
        .map(|r| format!("task:{r}"));
    TrayRow {
        key: row.key.clone(),
        root,
        ..TrayRow::default()
    }
}

/// Only idle open steps follow a parked ancestor. A closed intermediate stops this move (but not grouping),
/// and work anywhere in the open subtree keeps the step in progress.
fn follow_parked<'a, 'r>(
    open: &mut Vec<&'r Row<'a>>,
    parked: &mut Vec<&'r Row<'a>>,
    rows: &[Row<'a>],
    todos: &HashMap<&'a TodoID, &'a Todo>,
    parents: &Parents<'a>,
) {
    if parked.is_empty() || open.is_empty() {
        return;
    }
    let parents: Parents<'_> = parents
        .iter()
        .filter(|(id, parent)| !todos[*id].closed() && todos.get(*parent).is_some_and(|t| !t.closed()))
        .map(|(&id, &parent)| (id, parent))
        .collect();
    let holds = roots(&parents, parked.iter().map(|r| &r.slot.todo.id).collect());
    let mut live = HashSet::new();
    for row in rows.iter().filter(|r| r.work.live) {
        let mut id = &row.slot.todo.id;
        while live.insert(id) {
            let Some(&next) = parents.get(id) else { break };
            id = next;
        }
    }
    // Web moves these rows from the end of the open list before its stable newest-first sort.
    let mut moved = Vec::new();
    open.retain(|&r| {
        let id = &r.slot.todo.id;
        if !live.contains(id) && holds.get(id).is_some_and(Option::is_some) {
            moved.push(r);
            return false;
        }
        true
    });
    parked.extend(moved.into_iter().rev());
}

pub(super) fn project(input: &Input, rows: &[Row<'_>], dock: &[String]) -> Tray {
    let todos: HashMap<_, _> = input.todos.iter().map(|t| (&t.id, t)).collect();
    let parents: Parents<'_> = input
        .todos
        .iter()
        .filter_map(|t| Some((&t.id, t.part_of.as_ref()?)))
        .collect();
    let mut slots: Vec<_> = rows.iter().collect();
    slots.sort_by_key(|r| (r.slot.at, &r.slot.order));
    let mut running = Vec::new();
    let mut shelved = Vec::new();
    let mut parked = Vec::new();
    let mut review = Vec::new();
    let mut verify = Vec::new();
    let mut finished = Vec::new();
    for row in slots {
        match row.place {
            Place::Running => running.push(row),
            Place::Shelved => shelved.push(row),
            Place::Parked => parked.push(row),
            Place::Review { .. } => review.push(row),
            Place::Verify => verify.push(row),
            Place::Finished { ended, fresh } => finished.push((Reverse(ended), row.key.clone(), fresh)),
            Place::Asking(_) | Place::Decision | Place::Hidden => {}
        }
    }
    follow_parked(&mut running, &mut parked, rows, &todos, &parents);
    for list in [&mut running, &mut review, &mut verify] {
        list.sort_by_key(|r| (r.rank, Reverse(r.slot.at)));
    }
    for list in [&mut parked, &mut shelved] {
        list.sort_by_key(|r| Reverse(r.slot.at));
    }
    finished.sort_unstable();

    let mut tray = Tray::default();
    let open_roots = roots(
        &parents,
        running.iter().chain(&shelved).map(|r| &r.slot.todo.id).collect(),
    );
    tray.running.rows.reserve_exact(running.len() + dock.len());
    for row in running {
        let mut item = rooted(row, &open_roots);
        item.uncounted = row.slot.uncounted(row.work.status, &todos);
        tray.running.rows.push(item);
    }
    for key in dock {
        tray.running.rows.push(TrayRow {
            key: key.clone(),
            ..TrayRow::default()
        });
    }
    tray.running.shelved = shelved.iter().map(|r| rooted(r, &open_roots)).collect();
    tray.running.n = tray.running.count_groups();
    let parked_roots = roots(&parents, parked.iter().map(|r| &r.slot.todo.id).collect());
    tray.parked.rows = parked.iter().map(|r| rooted(r, &parked_roots)).collect();
    tray.parked.n = tray.parked.count_groups();
    for (rows, entry) in [(review, &mut tray.review), (verify, &mut tray.verify)] {
        for row in rows {
            let uncounted = matches!(row.place, Place::Review { uncounted: true, .. });
            entry.n += usize::from(!uncounted);
            entry.rows.push(TrayRow {
                key: row.key.clone(),
                uncounted,
                ..TrayRow::default()
            });
        }
    }
    for (_, key, fresh) in finished {
        tray.finished.n += usize::from(fresh);
        tray.finished.rows.push(TrayRow {
            key,
            fresh,
            ..TrayRow::default()
        });
    }
    tray
}
