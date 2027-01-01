//! Owner-scoped setup replay. The host supplies authenticated identities and the feature flag.
//! Persist only the accepted receipt prefix: the next step, dispositions and write count follow from it.

#![forbid(unsafe_code)]

use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};

use crate::ids_wire::DeviceID;
use crate::projection_input::{Record, word};

const VERSION: u8 = 1;
const INVALID: &str = "onboarding: invalid operation or snapshot";
const MAX_OPERATIONS: usize = 256;

#[derive(Clone, Copy, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
enum Step {
    Computer,
    Claude,
    Model,
    FirstMessage,
}

const STEPS: [Step; 4] = [Step::Computer, Step::Claude, Step::Model, Step::FirstMessage];

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Status {
    NotStarted,
    InProgress,
    Complete,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Disposition {
    Pending,
    Completed,
    Skipped,
}

#[derive(Clone, Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
struct Owner(String);

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
struct Key(String);

fn valid(id: &str, limit: usize) -> bool {
    !id.is_empty() && id.len() <= limit && id.trim() == id && !id.contains(['\0', '\r', '\n'])
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Action {
    Start,
    Complete,
    Skip,
}

#[derive(Clone, Debug, Deserialize, Eq, PartialEq, Serialize)]
#[serde(deny_unknown_fields)]
struct Receipt {
    device: DeviceID,
    receipt: Key,
    #[serde(deserialize_with = "word")]
    action: Action,
    #[serde(
        default,
        deserialize_with = "crate::projection_input::optional_word",
        skip_serializing_if = "Option::is_none"
    )]
    step: Option<Step>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Settlement {
    owner: Owner,
    device: DeviceID,
    receipt: Key,
    #[serde(deserialize_with = "word")]
    step: Step,
}

#[derive(Deserialize)]
#[serde(tag = "op", rename_all = "snake_case", deny_unknown_fields)]
enum Event {
    Restart {},
    Resume {
        owner: Owner,
        // The requesting device is not part of the lookup key.
        #[serde(rename = "device")]
        _device: Option<DeviceID>,
    },
    Start {
        owner: Owner,
        device: DeviceID,
        receipt: Key,
    },
    Complete(Settlement),
    Skip(Settlement),
}

#[derive(Deserialize)]
#[serde(transparent)]
pub struct Operation(Record<Event>);

#[derive(Debug, Serialize)]
pub struct Reply {
    enabled: bool,
    status: Status,
    #[serde(serialize_with = "next_id")]
    next: Option<Step>,
    steps: BTreeMap<Step, Disposition>,
    #[serde(skip_serializing_if = "Option::is_none")]
    receipt: Option<Key>,
    duplicate: bool,
    writes: usize,
}

// The empty ID denotes completion in the setup contract, not an unknown step.
fn next_id<S: serde::Serializer>(step: &Option<Step>, s: S) -> Result<S::Ok, S::Error> {
    match step {
        Some(id) => id.serialize(s),
        None => s.serialize_str(""),
    }
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Snapshot<T> {
    version: u8,
    // Pairs rather than a keyed JSON object: a duplicate owner must be detected, not overwritten.
    owners: Vec<(Owner, T)>,
}

/// One logical store, never shared across calls to `project_json`. No disk or wall-clock state.
#[derive(Default)]
pub struct Progress {
    owners: BTreeMap<Owner, Vec<Receipt>>,
    writes: usize,
}

impl Progress {
    /// Versioned replay data, not the manager's settings row or a source of authentication.
    pub fn snapshot(&self) -> Result<Vec<u8>, &'static str> {
        let owners = self.owners.iter().map(|(owner, log)| (owner.clone(), log)).collect();
        serde_json::to_vec(&Snapshot {
            version: VERSION,
            owners,
        })
        .map_err(|_| INVALID)
    }

    /// Rebuild only from legal prefixes. Reusing an owner or a receipt cannot merge or reset a record.
    pub fn restore(bytes: &[u8]) -> Result<Self, &'static str> {
        let snapshot: Record<Snapshot<Vec<Record<Receipt>>>> = serde_json::from_slice(bytes).map_err(|_| INVALID)?;
        if snapshot.version != VERSION {
            return Err(INVALID);
        }
        let mut state = Self::default();
        for (owner, log) in &snapshot.owners {
            if !valid(&owner.0, 256) || log.is_empty() || state.owners.contains_key(owner) {
                return Err(INVALID);
            }
            for receipt in log {
                if state.commit(owner, (**receipt).clone())?.1 {
                    return Err(INVALID);
                }
            }
        }
        Ok(state)
    }

    /// Validate and locate a receipt before changing anything. Only a new prefix element counts as a write.
    fn commit(&mut self, owner: &Owner, request: Receipt) -> Result<(Key, bool), &'static str> {
        if !valid(request.device.as_str(), 256) || !valid(&request.receipt.0, 128) {
            return Err(INVALID);
        }
        let prior = self.owners.get(owner).map(Vec::as_slice).unwrap_or_default();
        if let Some(original) = prior.iter().find(|r| r.receipt == request.receipt) {
            return if original == &request {
                Ok((original.receipt.clone(), true))
            } else {
                Err("onboarding: receipt conflict")
            };
        }
        let index = match (request.action, request.step) {
            (Action::Start, None) => 0,
            (Action::Complete | Action::Skip, Some(step)) => 1 + step as usize,
            _ => return Err(INVALID),
        };
        if let Some(original) = prior.get(index) {
            // A fresh key (even on another device) for the same disposition returns the original receipt.
            return if original.action == request.action {
                Ok((original.receipt.clone(), true))
            } else {
                Err("onboarding: step already settled")
            };
        }
        if index != prior.len() {
            return Err("onboarding: missing start or out-of-order step");
        }
        let key = request.receipt.clone();
        self.owners.entry(owner.clone()).or_default().push(request);
        self.writes += 1;
        Ok((key, false))
    }

    /// Restart replaces the entire state from its serialized bytes and produces no reply.
    /// `writes` is cumulative across owners. Disabling hides progress and adds no writes;
    /// it does not reset the counter or discard existing receipts.
    pub fn apply(&mut self, enabled: bool, op: &Operation) -> Result<Option<Reply>, &'static str> {
        let (owner, mutation) = match &*op.0 {
            Event::Restart {} => {
                *self = Self::restore(&self.snapshot()?)?;
                return Ok(None);
            }
            Event::Resume { owner, .. } => (owner, None),
            Event::Start { owner, device, receipt } => (
                owner,
                Some(Receipt {
                    action: Action::Start,
                    step: None,
                    device: device.clone(),
                    receipt: receipt.clone(),
                }),
            ),
            Event::Complete(s) | Event::Skip(s) => (
                &s.owner,
                Some(Receipt {
                    action: if matches!(&*op.0, Event::Complete(_)) {
                        Action::Complete
                    } else {
                        Action::Skip
                    },
                    step: Some(s.step),
                    device: s.device.clone(),
                    receipt: s.receipt.clone(),
                }),
            ),
        };
        if !valid(&owner.0, 256)
            || mutation
                .as_ref()
                .is_some_and(|r| !valid(r.device.as_str(), 256) || !valid(&r.receipt.0, 128))
        {
            return Err(INVALID);
        }
        let (receipt, duplicate) = if enabled && let Some(request) = mutation {
            let (key, duplicate) = self.commit(owner, request)?;
            (Some(key), duplicate)
        } else {
            (None, false)
        };
        let log = if enabled {
            self.owners.get(owner).map(Vec::as_slice).unwrap_or_default()
        } else {
            &[]
        };
        let next = STEPS.get(log.len().saturating_sub(1)).copied();
        let status = match (log.is_empty(), next) {
            (true, _) => Status::NotStarted,
            (false, Some(_)) => Status::InProgress,
            (false, None) => Status::Complete,
        };
        let steps = STEPS
            .into_iter()
            .enumerate()
            .map(|(i, step)| {
                let disposition = match log.get(i + 1).map(|r| r.action) {
                    Some(Action::Complete) => Disposition::Completed,
                    Some(Action::Skip) => Disposition::Skipped,
                    None | Some(Action::Start) => Disposition::Pending,
                };
                (step, disposition)
            })
            .collect();
        Ok(Some(Reply {
            enabled,
            status,
            next,
            steps,
            receipt,
            duplicate,
            writes: self.writes,
        }))
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request {
    enabled: bool,
    operations: Vec<Operation>,
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    if json.len() > 1 << 20 {
        return Err(INVALID);
    }
    let input: Record<Request> = serde_json::from_str(json).map_err(|_| INVALID)?;
    if input.operations.len() > MAX_OPERATIONS {
        return Err(INVALID);
    }
    let mut progress = Progress::default();
    let mut replies = Vec::new();
    for op in &input.operations {
        if let Some(reply) = progress.apply(input.enabled, op)? {
            replies.push(reply);
        }
    }
    serde_json::to_string(&replies).map_err(|_| INVALID)
}
