//! Offline replay of a single claimed route or answer. The hub still owns admission,
//! persistence and retries. A manager reply is input, never inferred from a scene name.

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};

use crate::ids_wire::TodoID;
use crate::projection_input::{Record, optional_word, record, replay_request, word};

const INVALID: &str = "todo_writes: invalid input";

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Outcome,
    Settle,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Route {
    Message,
    Answer,
}

#[derive(Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Code {
    AssistantOffline,
    TasksContractsUnavailable,
    AssistantInDoubt,
    SendInDoubt,
    Conflict,
    AcceptNotTaken,
    AnswerRecorded,
    AskStale,
    InputDraft,
    DialogOpen,
    TodoNotFound,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Delivery {
    #[serde(rename = "")]
    Unspecified,
    None,
    Pending,
    Yes,
    Unknown,
    #[serde(other)]
    Unrecognized,
}

#[derive(Clone, Copy, Serialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum SendState {
    Delivered,
    Failed,
    Unknown,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Receipt {
    Done,
    Failed,
    Unknown,
}

#[derive(Serialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Retention {
    Keep,
    Forget,
}

#[derive(Deserialize, Serialize)]
#[serde(transparent)]
struct OperationId(String);

impl OperationId {
    // The header (not an ID from the POST body) uses clientop.IsUUID's exact spelling.
    fn canonical(&self) -> Result<Self, &'static str> {
        let uuid = self.0.len() == 36
            && self.0.bytes().enumerate().all(|(i, b)| match i {
                8 | 13 | 18 | 23 => b == b'-',
                _ => b.is_ascii_hexdigit(),
            });
        uuid.then(|| Self(self.0.to_ascii_lowercase())).ok_or(INVALID)
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Write {
    op_id: OperationId,
    #[serde(deserialize_with = "word")]
    route: Route,
    status: u16,
    #[serde(default, deserialize_with = "optional_word")]
    code: Option<Code>,
    #[serde(default, deserialize_with = "optional_word")]
    delivered: Option<Delivery>,
    // Recording affects the waiting round, not whether the words reached their destination.
    #[serde(rename = "recorded")]
    _recorded: Option<bool>,
}

impl Write {
    fn pending(&self) -> bool {
        (200..300).contains(&self.status) && self.delivered == Some(Delivery::Pending)
    }

    fn state(&self) -> SendState {
        // todoSendOutcome: a 200 with "none" was handed to the supervisor. A failure
        // with "yes" can follow typing; don't offer another send on that evidence.
        if self.pending() {
            SendState::Unknown
        } else if matches!(self.status, 0 | 200..=299) {
            SendState::Delivered
        } else if self.delivered == Some(Delivery::None)
            || matches!(
                self.code,
                Some(Code::AssistantOffline | Code::TasksContractsUnavailable)
            )
            || (matches!(self.delivered, None | Some(Delivery::Unspecified))
                && matches!(self.status, 400 | 401 | 403 | 404))
        {
            SendState::Failed
        } else {
            SendState::Unknown
        }
    }

    // clientop.Retry is a separate decision from todoReceiptState. Only an answer
    // can release its ID on a contracts refusal; offline releases either kind.
    fn retention(&self) -> Retention {
        match (&self.route, &self.code) {
            (_, Some(Code::AssistantOffline)) | (Route::Answer, Some(Code::TasksContractsUnavailable)) => {
                Retention::Forget
            }
            _ => Retention::Keep,
        }
    }

    fn project(&self, settlement: Option<&Settlement>) -> Result<Option<Outcome>, &'static str> {
        if self.status != 0 && !(100..=599).contains(&self.status) {
            return Err(INVALID);
        }
        if self.op_id.0.is_empty() {
            return Ok(None); // A plain relay emits no state and owns no receipt.
        }
        let op_id = self.op_id.canonical()?;
        let retention = self.retention();
        let transition = settlement
            .filter(|_| self.pending() && retention == Retention::Keep)
            .and_then(Settlement::first_terminal);
        let state = transition.map_or_else(|| self.state(), |(_, state)| state);
        let receipt = match state {
            SendState::Delivered => Receipt::Done,
            SendState::Failed => Receipt::Failed,
            SendState::Unknown => Receipt::Unknown,
        };
        Ok(Some(Outcome {
            op_id,
            state,
            receipt,
            retention,
            settled_at: transition.map(|(index, _)| index),
        }))
    }
}

#[derive(Serialize)]
struct Outcome {
    op_id: OperationId,
    state: SendState,
    receipt: Receipt,
    retention: Retention,
    #[serde(skip_serializing_if = "Option::is_none")]
    settled_at: Option<usize>,
}

#[derive(Deserialize, PartialEq)]
#[serde(transparent)]
struct ManagerId(String);

#[derive(Deserialize, PartialEq)]
#[serde(transparent)]
struct DeliveryRef(String);

#[derive(Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Role {
    Manager,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Notification {
    #[serde(deserialize_with = "word")]
    role: Role,
    manager: ManagerId,
    #[serde(rename = "ref")]
    reference: DeliveryRef,
    #[serde(deserialize_with = "word")]
    delivered: Delivery,
    #[serde(default)]
    handed: bool,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Settlement {
    write: Record<Write>,
    todo_id: TodoID,
    manager: ManagerId,
    delivery_ref: DeliveryRef,
    events: Vec<Record<Notification>>,
}

impl Settlement {
    fn first_terminal(&self) -> Option<(usize, SendState)> {
        if self.todo_id.as_str().is_empty() || self.manager.0.is_empty() || self.delivery_ref.0.is_empty() {
            return None;
        }
        // Only unknown receipts with a stored (manager, ref) can settle. Repeating
        // the event or even sending the opposite result cannot change a final ID.
        self.events.iter().enumerate().find_map(|(index, event)| {
            if event.role != Role::Manager || self.manager != event.manager || self.delivery_ref != event.reference {
                return None;
            }
            let state = match event.delivered {
                Delivery::Yes => SendState::Delivered,
                Delivery::None if event.handed => SendState::Delivered,
                Delivery::None => SendState::Failed,
                Delivery::Unknown | Delivery::Unspecified | Delivery::Unrecognized | Delivery::Pending => return None,
            };
            Some((index, state))
        })
    }
}

/// Classify a manager reply or replay its subsequent delivery notifications in order.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let (operation, raw) = replay_request(json).ok_or(INVALID)?;
    let result = match operation {
        Operation::Outcome => record::<Write>(raw).ok_or(INVALID)?.project(None)?,
        Operation::Settle => {
            let settlement = record::<Settlement>(raw).ok_or(INVALID)?;
            settlement.write.project(Some(&settlement))?
        }
    };
    serde_json::to_string(&result).map_err(|_| INVALID)
}
