//! Changed files for one run of work, in first-edit order (`spec/fixtures/fold-changes`).
//! No working directory or filesystem: a fold keeps paths relative when the call did.

#![forbid(unsafe_code)]

use std::borrow::Cow;
use std::collections::BTreeMap;

use serde::Serialize;
use serde_json::{Map, Value};

pub use crate::fold_input::Input;
use crate::fold_input::{Results, Tool};

#[derive(Debug, Serialize)]
pub struct Projection {
    pub changes: Vec<Change>,
}

#[derive(Debug, Serialize)]
pub struct Change {
    pub path: String,
    pub add: usize,
    pub del: usize,
    pub exact: bool,
}

pub fn project(input: &Input) -> Projection {
    let mut changes = Vec::new();
    let mut positions = BTreeMap::new();
    let mut diff = Diff::default();
    for (tool, args, _) in input.successful_calls(Results::Last) {
        let Some(args) = args.as_object() else { continue };
        let Some(path) = ["file_path", "notebook_path", "path"]
            .iter()
            .filter_map(|key| args.get(*key)?.as_str().map(str::trim))
            .find(|s| !s.is_empty())
        else {
            continue;
        };
        let (add, del) = match tool {
            Tool::Edit => match args.get("diff").and_then(Value::as_str) {
                Some(patch) => patch_counts(patch, text(args, "change")),
                None => diff.edit_counts(args),
            },
            Tool::Write => (text(args, "content").split_terminator('\n').count(), 0),
            Tool::MultiEdit => args
                .get("edits")
                .and_then(Value::as_array)
                .into_iter()
                .flatten()
                .filter_map(Value::as_object)
                .map(|edit| diff.edit_counts(edit))
                .fold((0, 0), |(a, d), (add, del)| (a + add, d + del)),
            _ => continue,
        };
        let index = *positions.entry(clean(path)).or_insert_with_key(|path| {
            changes.push(Change {
                path: path.as_ref().to_owned(),
                add: 0,
                del: 0,
                exact: true,
            });
            changes.len() - 1
        });
        let file = &mut changes[index];
        file.add += add;
        file.del += del;
        file.exact &= !args.values().any(clipped);
    }
    Projection { changes }
}

// Go path.Clean, not the host platform's path rules. An absolute path cannot ascend past root.
fn clean(path: &str) -> Cow<'_, str> {
    // Clean paths already have one nonempty component between separators. Check
    // after one leading slash so a second slash still takes the normalization path.
    if path
        .strip_prefix('/')
        .unwrap_or(path)
        .split('/')
        .all(|p| !matches!(p, "" | "." | ".."))
    {
        return Cow::Borrowed(path);
    }
    let rooted = path.starts_with('/');
    let mut parts = Vec::new();
    for part in path.split('/') {
        match part {
            "" | "." => (),
            ".." if parts.last().is_some_and(|&p| p != "..") => {
                parts.pop();
            }
            ".." if rooted => (),
            _ => parts.push(part),
        }
    }
    Cow::Owned(match (rooted, parts.is_empty()) {
        (true, _) => format!("/{}", parts.join("/")),
        (false, true) => ".".into(),
        _ => parts.join("/"),
    })
}

fn text<'a>(args: &'a Map<String, Value>, key: &str) -> &'a str {
    args.get(key).and_then(Value::as_str).unwrap_or_default()
}

// The hub may clip any string, including a note in a nested structural clipping marker.
fn clipped(value: &Value) -> bool {
    const PREFIX: &str = "\n…（已截断，共 "; // i18n-ignore: hub clip note
    const SUFFIX: &str = " 字节）"; // i18n-ignore: hub clip note
    match value {
        Value::String(s) => {
            let Some((_, note)) = s.rsplit_once(PREFIX) else {
                return false;
            };
            let Some(size) = note.strip_suffix(SUFFIX) else {
                return false;
            };
            let digits = size.strip_prefix('≈').unwrap_or(size);
            !digits.is_empty() && digits.bytes().all(|b| b.is_ascii_digit())
        }
        Value::Array(a) => a.iter().any(clipped),
        Value::Object(o) => o.values().any(clipped),
        _ => false,
    }
}

fn patch_counts(patch: &str, change: &str) -> (usize, usize) {
    let (mut add, mut del) = (0, 0);
    let (mut saw_hunk, mut in_hunk) = (false, false);
    for line in patch.split_terminator('\n') {
        if line.starts_with("diff --git") {
            in_hunk = false;
        } else if line.starts_with("@@") {
            saw_hunk = true;
            in_hunk = true;
        } else if in_hunk && line.starts_with('+') {
            add += 1;
        } else if in_hunk && line.starts_with('-') {
            del += 1;
        }
    }
    if saw_hunk {
        return (add, del);
    }
    let lines = patch.split_terminator('\n').count();
    if change == "delete" { (0, lines) } else { (lines, 0) }
}

// A final LF starts an extra line only when the opposite text is nonempty and lacks a final LF.
// split_terminator, unlike str::lines, preserves a CR before an LF.
fn lines<'a>(s: &'a str, other: &str) -> (usize, impl Iterator<Item = &'a str>) {
    let terminated = s.ends_with('\n');
    let extra = terminated && !other.is_empty() && !other.ends_with('\n');
    // Count delimiters before allocating, without walking the full split iterator twice.
    let count = s.bytes().filter(|&b| b == b'\n').count() + usize::from(extra || (!s.is_empty() && !terminated));
    (count, s.split_terminator('\n').chain(extra.then_some("")))
}

// Reuse line tables and the Myers frontier across Edit and MultiEdit calls in this run.
// References never outlive the parsed input. Keep both original limits before filling buffers.
#[derive(Default)]
struct Diff<'a> {
    old: Vec<&'a str>,
    new: Vec<&'a str>,
    frontier: Vec<usize>,
}

impl<'a> Diff<'a> {
    fn edit_counts(&mut self, args: &'a Map<String, Value>) -> (usize, usize) {
        const LINE_LIMIT: usize = 60_000;
        const EDIT_LIMIT: usize = 6_000;
        let (old, new) = (text(args, "old_string"), text(args, "new_string"));
        let ((n, a), (m, b)) = (lines(old, new), lines(new, old));
        if n + m > LINE_LIMIT || n.abs_diff(m) > EDIT_LIMIT || n == 0 || m == 0 {
            return (m, n);
        }
        // Equal ends are in a longest common subsequence. Keep the original lengths
        // for the full-replacement fallback if the edit cap is exceeded.
        self.old.clear();
        self.new.clear();
        self.old.reserve(n);
        self.new.reserve(m);
        self.old.extend(a);
        self.new.extend(b);
        let prefix = self.old.iter().zip(&self.new).take_while(|(x, y)| x == y).count();
        let (mut a, mut b) = (&self.old[prefix..], &self.new[prefix..]);
        while !a.is_empty() && a.last() == b.last() {
            a = &a[..a.len() - 1];
            b = &b[..b.len() - 1];
        }
        if a.is_empty() || b.is_empty() {
            return (b.len(), a.len());
        }
        let limit = EDIT_LIMIT.min(a.len() + b.len());
        let offset = limit + 1;
        let v = &mut self.frontier;
        v.resize(2 * limit + 3, 0);
        // The first diagonal is seeded here. Every other read is from depth d - 1.
        v[offset + 1] = 0;
        for d in 0..=limit {
            for k in (offset - d..=offset + d).step_by(2) {
                let mut x = if k == offset - d || (k != offset + d && v[k - 1] < v[k + 1]) {
                    v[k + 1]
                } else {
                    v[k - 1] + 1
                };
                let mut y = x + offset - k;
                while x < a.len() && y < b.len() && a[x] == b[y] {
                    x += 1;
                    y += 1;
                }
                v[k] = x;
                if x >= a.len() && y >= b.len() {
                    return ((m + d - n) / 2, (n + d - m) / 2);
                }
            }
        }
        (m, n)
    }
}
