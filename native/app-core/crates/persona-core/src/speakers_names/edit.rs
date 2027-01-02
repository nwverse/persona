//! Atomic previews. Parse the entire batch before looking up a target. Undo groups run in
//! reverse batch order, but the steps inside a group must stay in their original order.

use super::{BTreeMap, INVALID, Person, Record, SpeakerId, record, word};
use serde::{Deserialize, Serialize};

const EPS: f64 = 1e-9;
const MINOR_SECONDS: f64 = 20.0;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Batch {
    next: i64,
    people: Vec<Record<Person>>,
    stats: BTreeMap<SpeakerId, (f64, i64)>,
    edits: Option<Record<Counts>>,
    ops: Vec<Record<Operand>>,
}

#[derive(Default, Deserialize)]
#[serde(rename_all = "snake_case")]
enum Verb {
    Name,
    Merge,
    Unmerge,
    Clear,
    #[default]
    #[serde(other)]
    Unknown,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct Operand {
    #[serde(deserialize_with = "word")]
    op: Verb,
    id: String,
    name: String,
    me: bool,
    from: String,
    into: String,
}

#[derive(Serialize)]
#[serde(tag = "op", rename_all = "snake_case")]
enum Op {
    Name {
        id: SpeakerId,
        name: String,
        #[serde(skip_serializing_if = "std::ops::Not::not")]
        me: bool,
    },
    Merge {
        from: SpeakerId,
        into: SpeakerId,
    },
    Unmerge {
        id: SpeakerId,
    },
    Clear,
}

#[derive(Clone, Copy, Default, Deserialize, Serialize)]
#[serde(default)]
struct Counts {
    #[serde(skip_serializing_if = "zero")]
    name: u64,
    #[serde(skip_serializing_if = "zero")]
    merge: u64,
    #[serde(skip_serializing_if = "zero")]
    unmerge: u64,
    #[serde(skip_serializing_if = "zero")]
    clear: u64,
}

fn zero(count: &u64) -> bool {
    *count == 0
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum FailureKind {
    Invalid,
    Refused,
    Missing,
}

#[derive(Clone, Copy, Serialize)]
enum Code {
    #[serde(rename = "recordingspeakers.ops.empty")]
    EmptyBatch,
    #[serde(rename = "recordingspeakers.op.unknown")]
    UnknownOp,
    #[serde(rename = "recordingspeakers.speaker.empty")]
    EmptyId,
    #[serde(rename = "recordingspeakers.speaker.format")]
    BadId,
    #[serde(rename = "recordingspeakers.name.multiline")]
    Multiline,
    #[serde(rename = "recordingspeakers.name.too_long")]
    TooLong,
    #[serde(rename = "recordingspeakers.speaker.not_found")]
    NotFound,
    #[serde(rename = "recordingspeakers.speaker.merged")]
    Merged,
    #[serde(rename = "recordingspeakers.speaker.already_merged")]
    AlreadyMerged,
    #[serde(rename = "recordingspeakers.speaker.not_merged")]
    NotMerged,
    #[serde(rename = "recordingspeakers.merge.same_speaker")]
    SameSpeaker,
}

#[derive(Serialize)]
struct Refusal {
    error: FailureKind,
    error_code: Code,
}

impl Code {
    fn refusal(self) -> Refusal {
        let error = match self {
            Self::NotFound => FailureKind::Missing,
            Self::Merged | Self::AlreadyMerged | Self::NotMerged => FailureKind::Refused,
            Self::EmptyBatch
            | Self::UnknownOp
            | Self::EmptyId
            | Self::BadId
            | Self::Multiline
            | Self::TooLong
            | Self::SameSpeaker => FailureKind::Invalid,
        };
        Refusal {
            error,
            error_code: self,
        }
    }
}

fn parse_name(raw: &str) -> Result<&str, Code> {
    // Line breaks are invalid even at the edges; otherwise blank means clear.
    if raw.contains(['\r', '\n']) {
        return Err(Code::Multiline);
    }
    let name = raw.trim();
    if name.chars().count() > 100 {
        return Err(Code::TooLong);
    }
    Ok(name)
}

impl Operand {
    fn parse(&self) -> Result<Op, Code> {
        let id = |s: &str| {
            SpeakerId::parse(s).ok_or_else(|| {
                if s.trim().is_empty() {
                    Code::EmptyId
                } else {
                    Code::BadId
                }
            })
        };
        Ok(match self.op {
            Verb::Name => Op::Name {
                id: id(&self.id)?,
                name: parse_name(&self.name)?.to_owned(),
                me: self.me,
            },
            Verb::Merge => Op::Merge {
                from: id(&self.from)?,
                into: id(&self.into)?,
            },
            Verb::Unmerge => Op::Unmerge { id: id(&self.id)? },
            Verb::Clear => Op::Clear,
            Verb::Unknown => return Err(Code::UnknownOp),
        })
    }
}

impl Person {
    fn restore_name(&self) -> Op {
        Op::Name {
            id: self.id,
            name: self.name.clone(),
            me: self.me,
        }
    }
}

#[derive(Clone)]
struct Roster<'a> {
    people: Vec<Person>,
    index: BTreeMap<SpeakerId, usize>,
    stats: &'a BTreeMap<SpeakerId, (f64, i64)>,
}

impl<'a> Roster<'a> {
    fn restore(input: &'a Batch) -> Option<Self> {
        let mut people = Vec::with_capacity(input.people.len());
        let mut index = BTreeMap::new();
        for p in &input.people {
            if p.id.0 >= input.next || index.insert(p.id, people.len()).is_some() {
                return None;
            }
            let name = parse_name(&p.name).ok()?;
            if name.is_empty() && !p.name.is_empty() {
                return None;
            }
            people.push(Person {
                name: name.to_owned(),
                ..**p
            });
        }
        for p in &people {
            if let Some(target) = p.merged_into
                && (p.me || p.minor || !p.name.is_empty() || people[*index.get(&target)?].merged_into.is_some())
            {
                return None;
            }
        }
        // As on restore in the hub, zero is shorthand for one on an empty roster only.
        // A preview does not allocate IDs, so the next number is not part of the result.
        if input.next < 0
            || input
                .stats
                .values()
                .any(|&(seconds, lines)| !seconds.is_finite() || seconds < 0.0 || lines < 0)
        {
            return None;
        }
        Some(Self {
            people,
            index,
            stats: &input.stats,
        })
    }

    fn lookup(&self, id: SpeakerId) -> Result<usize, Code> {
        self.index.get(&id).copied().ok_or(Code::NotFound)
    }

    fn seconds(&self) -> Vec<f64> {
        let mut totals = vec![0.0; self.people.len()];
        for (id, &(seconds, _)) in self.stats {
            if let Some(&i) = self.index.get(id) {
                let target = self.people[i].merged_into.map_or(i, |id| self.index[&id]);
                totals[target] += seconds;
            }
        }
        totals
    }

    /// Both manual and automatic merges move the losing speaker's children directly
    /// to the winner. Capture the old parent before moving each child, in roster order.
    fn merge(&mut self, from: usize, into: SpeakerId, undo: &mut Vec<Op>) {
        let loser = &mut self.people[from];
        let id = loser.id;
        let restore = (!loser.name.is_empty() || loser.me).then(|| loser.restore_name());
        loser.name.clear();
        loser.me = false;
        loser.minor = false;
        loser.merged_into = Some(into);
        undo.push(Op::Unmerge { id });
        for child in &mut self.people {
            if child.merged_into == Some(id) {
                child.merged_into = Some(into);
                undo.push(Op::Unmerge { id: child.id });
                undo.push(Op::Merge {
                    from: child.id,
                    into: id,
                });
            }
        }
        undo.extend(restore);
    }

    fn rename(&mut self, id: SpeakerId, name: &str, me: bool, undo: &mut Vec<Op>) -> Result<(), Code> {
        let i = self.lookup(id)?;
        if self.people[i].merged_into.is_some() {
            return Err(Code::Merged);
        }
        let other = self
            .people
            .iter()
            .position(|p| p.id != id && !name.is_empty() && p.name == name);
        let owner = if me {
            self.people
                .iter_mut()
                .enumerate()
                .find(|(j, p)| *j != i && Some(*j) != other && p.me)
                .map(|(_, p)| {
                    let restore = p.restore_name();
                    p.me = false;
                    restore
                })
        } else {
            None
        };
        if let Some(j) = other {
            let seconds = self.seconds();
            let merged_me = me || self.people[i].me || self.people[j].me;
            if seconds[i] > seconds[j] + EPS {
                // Free the name before restoring its previous holder, or undo would merge again.
                undo.push(self.people[i].restore_name());
                self.merge(j, id, undo);
                self.people[i].name = name.to_owned();
                self.people[i].me = merged_me;
            } else {
                // The existing holder wins a tie.
                self.merge(i, self.people[j].id, undo);
                if merged_me != self.people[j].me {
                    undo.push(self.people[j].restore_name());
                    self.people[j].me = merged_me;
                }
            }
        } else if self.people[i].name != name || self.people[i].me != me {
            undo.push(self.people[i].restore_name());
            self.people[i].name = name.to_owned();
            self.people[i].me = me;
        }
        undo.extend(owner);
        Ok(())
    }

    /// Refuse excessive expansion before collecting another group. An input can shift the
    /// same subtree many times, producing two inverse steps per child on every move.
    /// `None` is a replay budget rejection, not a domain error or a truncated undo.
    fn apply(&mut self, ops: &[Op]) -> Result<Option<Vec<Op>>, Code> {
        if ops.is_empty() {
            return Err(Code::EmptyBatch);
        }
        const MAX_WORK: usize = 4_000_000;
        const MAX_INVERSE: usize = 65_536;
        let limit = MAX_WORK / (self.people.len() + self.stats.len()).max(1);
        if ops.len() > limit {
            return Ok(None);
        }
        let mut inverse = Vec::new();
        for op in ops {
            let start = inverse.len();
            match op {
                Op::Name { id, name, me } => self.rename(*id, name, *me, &mut inverse)?,
                Op::Merge { from, into } => {
                    let i = self.lookup(*from)?;
                    let target = &self.people[self.lookup(*into)?];
                    if self.people[i].merged_into.is_some() {
                        return Err(Code::AlreadyMerged);
                    }
                    let canonical = target.merged_into.unwrap_or(*into);
                    if *from == canonical {
                        return Err(Code::SameSpeaker);
                    }
                    self.merge(i, canonical, &mut inverse);
                }
                Op::Unmerge { id } => {
                    let i = self.lookup(*id)?;
                    let into = self.people[i].merged_into.take().ok_or(Code::NotMerged)?;
                    inverse.push(Op::Merge { from: *id, into });
                }
                Op::Clear => {
                    self.people.clear();
                    self.index.clear();
                    inverse.clear();
                    continue;
                }
            }
            if inverse.len() > MAX_INVERSE {
                return Ok(None);
            }
            inverse[start..].reverse();
        }
        inverse.reverse();
        let totals = self.seconds();
        for (p, seconds) in self.people.iter_mut().zip(totals) {
            p.minor = p.merged_into.is_none() && seconds + EPS < MINOR_SECONDS;
        }
        Ok(Some(inverse))
    }
}

#[derive(Serialize)]
struct Preview {
    people: Vec<Person>,
    edits: Counts,
    undo: Vec<Op>,
    verify_undo_roundtrip: bool,
}

pub(super) fn preview(raw: &str) -> Result<String, &'static str> {
    let batch: Batch = record(raw).ok_or(INVALID)?;
    let mut roster = Roster::restore(&batch).ok_or(INVALID)?;
    let ops = batch.ops.iter().map(|o| o.parse()).collect::<Result<Vec<_>, _>>();
    let original = roster.people.clone();
    let undo = match ops.and_then(|ops| roster.apply(&ops)) {
        Ok(undo) => undo.ok_or(INVALID)?,
        Err(e) => return serde_json::to_string(&e.refusal()).map_err(|_| INVALID),
    };
    let mut edits = batch.edits.as_deref().copied().unwrap_or_default();
    for op in &batch.ops {
        let count = match op.op {
            Verb::Name => &mut edits.name,
            Verb::Merge => &mut edits.merge,
            Verb::Unmerge => &mut edits.unmerge,
            Verb::Clear => &mut edits.clear,
            Verb::Unknown => return Err(INVALID),
        };
        *count = count.checked_add(1).ok_or(INVALID)?;
    }
    let verify_undo_roundtrip = if undo.is_empty() {
        false
    } else {
        let mut restored = roster.clone();
        match restored.apply(&undo) {
            Ok(Some(_)) => restored.people == original,
            Ok(None) => return Err(INVALID),
            Err(_) => false,
        }
    };
    serde_json::to_string(&Preview {
        people: roster.people,
        edits,
        undo,
        verify_undo_roundtrip,
    })
    .map_err(|_| INVALID)
}
