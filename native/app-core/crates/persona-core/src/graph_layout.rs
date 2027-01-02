//! Slot geometry and reading order for a bounded, acyclic graph. See scripts/gen/graph_layout.py.
//! The two walks are independent: a node's first visit is not necessarily its longest path.

#![forbid(unsafe_code)]

use std::collections::BTreeMap;
use std::num::NonZeroUsize;

use crate::projection_input::{Record, Text, optional_word};
use serde::{Deserialize, Serialize, Serializer};

const INVALID: &str = "graph_layout: invalid input";
const MAX_NODES: usize = 300;
const MAX_EDGES: usize = 600;
const GROUP_GAP: f64 = 0.25;
const ROOT_GAP: f64 = 0.5;

#[derive(Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct NodeId<'a>(#[serde(borrow)] std::borrow::Cow<'a, str>);

#[derive(Deserialize)]
struct Node<'a> {
    #[serde(borrow)]
    id: NodeId<'a>,
    #[serde(borrow)]
    group: Option<Text<'a>>,
}

impl Node<'_> {
    fn title(&self) -> Option<&str> {
        self.group.as_ref().map(|s| s.0.as_ref()).filter(|s| !s.is_empty())
    }
}

#[derive(Deserialize)]
struct Edge<'a> {
    #[serde(borrow)]
    from: NodeId<'a>,
    #[serde(borrow)]
    to: NodeId<'a>,
}

#[derive(Clone, Copy, Default, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Layout {
    #[default]
    #[serde(alias = "")]
    Tree,
    Layered,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Default, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Direction {
    #[default]
    #[serde(alias = "")]
    Right,
    Down,
    #[serde(other)]
    Unknown,
}

// Web canvas options, not new layout modes. Omission preserves the shared geometry.
#[derive(Default, Deserialize)]
#[serde(default, rename_all = "camelCase", deny_unknown_fields)]
struct Options {
    max_leaf_rows: Option<NonZeroUsize>,
    group_by_title: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input<'a> {
    #[serde(borrow)]
    nodes: Vec<Record<Node<'a>>>,
    #[serde(borrow)]
    edges: Option<Vec<Record<Edge<'a>>>>,
    #[serde(borrow)]
    folded: Option<Vec<NodeId<'a>>>,
    #[serde(default, deserialize_with = "optional_word")]
    layout: Option<Layout>,
    #[serde(default, deserialize_with = "optional_word")]
    direction: Option<Direction>,
    options: Option<Record<Options>>,
}

#[derive(Serialize)]
struct Frame<'a> {
    group: &'a str,
    members: Vec<&'a NodeId<'a>>,
}

// These fields share the validated ID index's wire order. Keep map encoding
// without inserting the same keys into three more trees.
#[derive(Default)]
struct ById<'a, T>(Vec<(&'a NodeId<'a>, T)>);

impl<T: Serialize> Serialize for ById<'_, T> {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.collect_map(self.0.iter().map(|(id, value)| (*id, value)))
    }
}

#[derive(Default, Serialize)]
struct Projection<'a> {
    at: ById<'a, [f64; 2]>,
    size: [f64; 2],
    edges: Vec<[&'a NodeId<'a>; 2]>,
    order: Vec<&'a NodeId<'a>>,
    depth: ById<'a, usize>,
    folds: ById<'a, usize>,
    frames: Vec<Frame<'a>>,
}

// One contiguous list per direction. Count row ends, then fill backwards so
// each row starts at its final offset and retains the original edge order.
struct Neighbors {
    offsets: Vec<usize>,
    links: Vec<usize>,
}

impl Neighbors {
    fn new(count: usize, edges: &[(usize, usize)], reverse: bool) -> Self {
        let pair = |&(from, to)| if reverse { (to, from) } else { (from, to) };
        let mut offsets = vec![0; count + 1];
        for (i, _) in edges.iter().map(pair) {
            offsets[i] += 1;
        }
        for i in 1..=count {
            offsets[i] += offsets[i - 1];
        }
        let mut links = vec![0; edges.len()];
        for (i, j) in edges.iter().rev().map(pair) {
            offsets[i] -= 1;
            links[offsets[i]] = j;
        }
        Self { offsets, links }
    }
}

impl std::ops::Index<usize> for Neighbors {
    type Output = [usize];
    fn index(&self, i: usize) -> &Self::Output {
        &self.links[self.offsets[i]..self.offsets[i + 1]]
    }
}

impl std::ops::IndexMut<usize> for Neighbors {
    fn index_mut(&mut self, i: usize) -> &mut Self::Output {
        &mut self.links[self.offsets[i]..self.offsets[i + 1]]
    }
}

// Use node indices only internally. Keep original children for hidden counts even after
// pruning edges from the visible graph. Neither ids nor group names determine sort order.
struct Graph<'a> {
    nodes: &'a [Record<Node<'a>>],
    index: BTreeMap<&'a NodeId<'a>, usize>,
    children: Neighbors,
    folded: Vec<bool>,
    roots: Vec<usize>,
    visible: Vec<bool>,
    levels: Vec<usize>,
    drawn: Vec<(usize, usize)>,
}

impl<'a> Graph<'a> {
    fn build(input: &'a Input<'a>, layout: Layout) -> Result<Self, &'static str> {
        let count = input.nodes.len();
        let edges = input.edges.as_deref().unwrap_or_default();
        let folds = input.folded.as_deref().unwrap_or_default();
        if !(1..=MAX_NODES).contains(&count) || edges.len() > MAX_EDGES || folds.len() > MAX_NODES {
            return Err(INVALID);
        }
        let mut index = BTreeMap::new();
        for (i, node) in input.nodes.iter().enumerate() {
            if node.id.0.trim().is_empty()
                || (node.id.0.len() > 128 && node.id.0.chars().count() > 128)
                || node
                    .group
                    .as_ref()
                    .is_some_and(|s| s.0.len() > 60 && s.0.chars().count() > 60)
                || index.insert(&node.id, i).is_some()
            {
                return Err(INVALID);
            }
        }
        let mut folded = vec![false; count];
        for id in folds {
            // A local fold set may outlive a node in a refreshed graph.
            if let Some(&i) = index.get(id) {
                folded[i] = true;
            }
        }
        let mut pending = vec![0; count];
        let mut drawn = Vec::with_capacity(edges.len());
        for edge in edges {
            let from = *index.get(&edge.from).ok_or(INVALID)?;
            let to = *index.get(&edge.to).ok_or(INVALID)?;
            if from == to || (layout == Layout::Tree && pending[to] != 0) {
                return Err(INVALID);
            }
            pending[to] += 1;
            drawn.push((from, to));
        }

        // Count *all* incoming edges, including in disconnected or folded cycles. Only open
        // paths propagate visibility and contribute to the longest visible path.
        let children = Neighbors::new(count, &drawn, false);
        let mut queue = Vec::with_capacity(count);
        queue.extend((0..count).filter(|&i| pending[i] == 0));
        let roots = queue.len();
        let mut visible: Vec<_> = pending.iter().map(|&n| n == 0).collect();
        let mut levels = vec![0; count];
        // A repeated parent stamp means the same edge appeared twice. Reuse
        // the array across rows, including invisible ones. Cycles fail below.
        let mut last_parent = [MAX_NODES; MAX_NODES];
        let mut cursor = 0;
        while let Some(&parent) = queue.get(cursor) {
            cursor += 1;
            for &child in &children[parent] {
                if last_parent[child] == parent {
                    return Err(INVALID);
                }
                last_parent[child] = parent;
                if visible[parent] && !folded[parent] {
                    visible[child] = true;
                    levels[child] = levels[child].max(levels[parent] + 1);
                }
                pending[child] -= 1;
                if pending[child] == 0 {
                    queue.push(child);
                }
            }
        }
        if cursor != count {
            return Err(INVALID);
        }
        drawn.retain(|&(from, to)| visible[from] && !folded[from] && visible[to]);
        queue.truncate(roots);
        Ok(Self {
            nodes: &input.nodes,
            index,
            children,
            folded,
            roots: queue,
            visible,
            levels,
            drawn,
        })
    }

    fn id(&self, i: usize) -> &'a NodeId<'a> {
        &self.nodes[i].id
    }

    fn title(&self, i: usize) -> Option<&'a str> {
        self.nodes[i].title()
    }

    fn hidden_count(&self, i: usize, stack: &mut Vec<usize>) -> usize {
        let mut seen = [false; MAX_NODES];
        stack.extend(&self.children[i]);
        let mut hidden = 0;
        while let Some(node) = stack.pop() {
            if !seen[node] {
                seen[node] = true;
                hidden += usize::from(!self.visible[node]);
                stack.extend(&self.children[node]);
            }
        }
        hidden
    }

    fn frames<K: Eq>(&self, row: &[usize], key: impl Fn(usize) -> K, out: &mut Vec<Frame<'a>>) {
        for run in row.chunk_by(|&a, &b| key(a) == key(b)) {
            if let Some(group) = self.title(run[0]) {
                out.push(Frame {
                    group,
                    members: run.iter().map(|&i| self.id(i)).collect(),
                });
            }
        }
    }

    fn project(
        mut self,
        layout: Layout,
        direction: Direction,
        options: &Options,
    ) -> Result<Projection<'a>, &'static str> {
        let mut out = Projection::default();
        let mut pending = Vec::new();
        for (&id, &i) in &self.index {
            if self.visible[i] && !self.children[i].is_empty() {
                let hidden = if self.folded[i] {
                    self.hidden_count(i, &mut pending)
                } else {
                    0
                };
                out.folds.0.push((id, hidden));
            }
        }
        // Once hidden counts are final, only the drawn edges matter. Reuse
        // the original adjacency unless pruning actually removed an edge.
        let count = self.nodes.len();
        if self.drawn.len() != self.children.links.len() {
            self.children = Neighbors::new(count, &self.drawn, false);
        }
        let mut roots = std::mem::take(&mut self.roots);
        let nodes = self.nodes;
        let title = |i: usize| nodes[i].title();
        group(&mut roots, title);
        for i in 0..count {
            group(&mut self.children[i], title);
        }
        let mut stack: Vec<_> = roots.iter().rev().map(|&i| (i, 0)).collect();
        let mut depths = vec![None; count];
        out.order.reserve_exact(count);
        while let Some((i, depth)) = stack.pop() {
            if depths[i].is_none() {
                depths[i] = Some(depth);
                out.order.push(self.id(i));
                stack.extend(self.children[i].iter().rev().map(|&c| (c, depth + 1)));
            }
        }
        let slots = match layout {
            Layout::Tree => self.tree(&roots, options.max_leaf_rows, &mut out.frames),
            Layout::Layered => self.layered(options.group_by_title, &mut out.frames),
            Layout::Unknown => return Err(INVALID),
        };
        out.at.0.reserve_exact(out.order.len());
        out.depth.0.reserve_exact(out.order.len());
        for (&id, &i) in &self.index {
            let Some(depth) = depths[i] else { continue };
            out.depth.0.push((id, depth));
            let slot = slots[i];
            let level = self.levels[i] as f64;
            let point = match direction {
                Direction::Right => [level, slot],
                Direction::Down => [slot, level],
                Direction::Unknown => return Err(INVALID),
            };
            out.at.0.push((id, point));
            for (size, coordinate) in out.size.iter_mut().zip(point) {
                *size = size.max(coordinate + 1.0);
            }
        }
        out.edges = self.drawn.iter().map(|&(a, b)| [self.id(a), self.id(b)]).collect();
        Ok(out)
    }

    fn tree(&mut self, roots: &[usize], max_rows: Option<NonZeroUsize>, frames: &mut Vec<Frame<'a>>) -> Vec<f64> {
        // Iterative postorder keeps a full-length chain off the native call stack.
        enum Step<'r> {
            Visit(usize),
            Center(usize),
            Gap,
            Grid(&'r [usize], usize),
        }
        let kids = &self.children;
        let mut stack = Vec::new();
        let mut slots = vec![0.0; self.nodes.len()];
        let mut next = 0.0;
        self.frames(roots, |i| self.title(i), frames);
        for (k, &root) in roots.iter().enumerate() {
            if k > 0 {
                next += ROOT_GAP;
            }
            stack.push(Step::Visit(root));
            while let Some(step) = stack.pop() {
                match step {
                    Step::Gap => next += GROUP_GAP,
                    Step::Center(i) => {
                        // A packed last column may be partial, so use the full extent here.
                        let (lo, hi) = kids[i].iter().fold((f64::INFINITY, 0.0_f64), |(lo, hi), &c| {
                            (lo.min(slots[c]), hi.max(slots[c]))
                        });
                        slots[i] = (lo + hi) / 2.0;
                    }
                    Step::Grid(run, limit) => {
                        let rows = limit.max((run.len() as f64 * 2.8).sqrt().ceil() as usize);
                        for (offset, &leaf) in run.iter().enumerate() {
                            self.levels[leaf] += offset / rows;
                            slots[leaf] = next + (offset % rows) as f64;
                        }
                        next += rows.min(run.len()) as f64;
                    }
                    Step::Visit(i) if kids[i].is_empty() => {
                        slots[i] = next;
                        next += 1.0;
                    }
                    Step::Visit(i) => {
                        let row = &kids[i];
                        self.frames(row, |c| self.title(c), frames);
                        stack.push(Step::Center(i));
                        let mut right = None;
                        for run in row
                            .chunk_by(|&a, &b| {
                                kids[a].is_empty() && kids[b].is_empty() && self.title(a) == self.title(b)
                            })
                            .rev()
                        {
                            let group = self.title(run[0]);
                            if right.is_some_and(|g| g != group) {
                                stack.push(Step::Gap);
                            }
                            right = Some(group);
                            // A named group with a branch stays in one column so its frame
                            // doesn't enclose that branch's descendants.
                            if let Some(limit) = max_rows
                                && run.len() > limit.get()
                                && (group.is_none()
                                    || !row.iter().any(|&c| !kids[c].is_empty() && self.title(c) == group))
                            {
                                stack.push(Step::Grid(run, limit.get()));
                            } else {
                                stack.extend(run.iter().rev().copied().map(Step::Visit));
                            }
                        }
                    }
                }
            }
        }
        slots
    }

    fn layered(&self, by_title: bool, frames: &mut Vec<Frame<'a>>) -> Vec<f64> {
        let count = self.nodes.len();
        let mut parents = Neighbors::new(count, &self.drawn, true);
        if !by_title {
            for i in 0..count {
                parents[i].sort_unstable();
            }
        }
        let key = |i: usize| {
            self.title(i)
                .map(|title| (title, if by_title { &[][..] } else { &parents[i] }))
        };
        // Each level through the maximum has a visible member on a longest path.
        let mut layers = vec![Vec::new(); self.levels.iter().max().unwrap() + 1];
        let mut positions = vec![0; count];
        for (i, &level) in self.levels.iter().enumerate() {
            if self.visible[i] {
                positions[i] = layers[level].len();
                layers[level].push(i);
            }
        }
        let mut means = vec![(0, 1); count];
        let mut sweep = |row: &mut [usize], neighbors: &Neighbors| {
            sort_by_mean(row, neighbors, &positions, &mut means);
            // In title-only mode the next row sees the regrouped positions, not just the sort.
            if by_title {
                group(row, key);
            }
            for (k, &node) in row.iter().enumerate() {
                positions[node] = k;
            }
        };
        for row in layers.iter_mut().skip(1) {
            sweep(row, &parents);
        }
        for row in layers.iter_mut().rev().skip(1) {
            sweep(row, &self.children);
        }
        let mut slots = vec![0.0; count];
        let mut widest = 0.0_f64;
        for row in &mut layers {
            group(row, key);
            self.frames(row, key, frames);
            for pair in row.windows(2) {
                let [a, b] = [pair[0], pair[1]];
                slots[b] = slots[a] + 1.0 + if key(a) == key(b) { 0.0 } else { GROUP_GAP };
            }
            widest = widest.max(slots[*row.last().unwrap()]);
        }
        for row in layers {
            let offset = (widest - slots[*row.last().unwrap()]) / 2.0;
            for node in row {
                slots[node] += offset;
            }
        }
        slots
    }
}

// Pull each group together at its first occurrence. A node without a key keeps its own place.
fn group<K: Ord>(row: &mut [usize], key: impl Fn(usize) -> Option<K>) {
    if row.len() < 3 || row.iter().all(|&i| key(i).is_none()) {
        return;
    }
    let mut first = BTreeMap::new();
    let mut ranked = Vec::with_capacity(row.len());
    for (pos, &i) in row.iter().enumerate() {
        let rank = key(i).map_or(pos, |k| *first.entry(k).or_insert(pos));
        ranked.push((rank, pos, i));
    }
    ranked.sort_unstable();
    for (node, (_, _, i)) in row.iter_mut().zip(ranked) {
        *node = i;
    }
}

fn sort_by_mean(row: &mut [usize], neighbors: &Neighbors, positions: &[usize], means: &mut [(usize, usize)]) {
    if row.len() < 2 {
        return;
    }
    for &i in row.iter() {
        let adjacent = &neighbors[i];
        means[i] = if adjacent.is_empty() {
            (positions[i], 1)
        } else {
            (adjacent.iter().map(|&n| positions[n]).sum::<usize>(), adjacent.len())
        };
    }
    // Stable for equal fractions. Even on 32-bit targets each product is below 300^3.
    row.sort_by(|&a, &b| {
        let (x, n) = means[a];
        let (y, m) = means[b];
        (x * m).cmp(&(y * n))
    });
}

/// Lay out the normalized graph with its current fold set, without screen units or view data.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let layout = input.layout.unwrap_or_default();
    let graph = Graph::build(&input, layout)?;
    let projection = graph.project(
        layout,
        input.direction.unwrap_or_default(),
        input.options.as_deref().unwrap_or(&Options::default()),
    )?;
    serde_json::to_string(&projection).map_err(|_| "graph_layout: invalid result")
}
