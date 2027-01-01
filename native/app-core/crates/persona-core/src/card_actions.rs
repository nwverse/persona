//! Offline replay of the hub's pending-card projection. Only the host supplies current
//! direction membership. No permission check, action dispatch or client policy lives here.

#![forbid(unsafe_code)]

use serde::de::{DeserializeOwned, IntoDeserializer};
use serde::{Deserialize, Deserializer};

use crate::card_actions_wire::{
    PendingCard, PendingCardAction as Action, PendingCardActionKey as Key, PendingCardClass as Class,
};
use crate::ids_wire::ConversationID;
use crate::projection_input::{Record, Time};
use crate::todo::ReviewState;

#[derive(Debug, Deserialize)]
#[serde(transparent)]
pub struct Input(Record<Request>);

#[derive(Debug, Deserialize)]
#[serde(tag = "shape", rename_all = "snake_case", deny_unknown_fields)]
enum Request {
    Decision {
        facts: Box<Record<Facts>>,
        expired: bool,
        direction_leaders: Option<Vec<ConversationID>>,
    },
    Interaction {
        interaction: Record<Interaction>,
    },
    ReplyDraft {},
    WriteBack {},
}

// Nested records are projections of open wire objects. Read the facts, not a previously
// projected `card`, a button label, or the answers on the interaction.
#[derive(Debug, Deserialize)]
struct Facts {
    ask: Option<Record<Ask>>,
    done_at: Option<Time>,
    decision_review: Option<Record<DecisionReview>>,
    supervision: Option<Record<Supervision>>,
    direction_id: Option<ConversationID>,
    origin: Option<ConversationID>,
}

// Unit-variant serde also accepts an externally tagged object. These wire words
// must be strings: a map or index must not create an action on a malformed card.
fn word<'de, D: Deserializer<'de>, T: DeserializeOwned>(d: D) -> Result<T, D::Error> {
    T::deserialize(String::deserialize(d)?.into_deserializer())
}

fn optional_word<'de, D: Deserializer<'de>, T: DeserializeOwned>(d: D) -> Result<Option<T>, D::Error> {
    Option::<String>::deserialize(d)?
        .map(|s| T::deserialize(s.into_deserializer()))
        .transpose()
}

#[derive(Debug, Deserialize)]
struct Ask {
    #[serde(default, deserialize_with = "optional_word")]
    outcome: Option<Outcome>,
    #[serde(default, deserialize_with = "optional_word")]
    delivery: Option<Delivery>,
    #[serde(default)]
    verdict: String,
    options: Option<Vec<Record<Choice>>>,
}

#[derive(Debug, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Outcome {
    Decide,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Delivery {
    Blocked,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize)]
struct Choice {
    #[serde(default)]
    label: String,
}

#[derive(Debug, Deserialize)]
struct Supervision {
    supervisor: Option<ConversationID>,
    #[serde(default, deserialize_with = "optional_word")]
    state: Option<ReviewState>,
    reviews: Option<Vec<Record<Review>>>,
}

#[derive(Debug, Deserialize)]
struct Review {
    at: Option<Time>,
}

#[derive(Debug, Deserialize)]
struct DecisionReview {
    review_at: Option<Time>,
    dismissal_id: Option<DismissalId>,
}

#[derive(Debug, Deserialize)]
#[serde(transparent)]
struct DismissalId(String);

impl Facts {
    fn round_dismissed(&self) -> bool {
        let Some(round) = &self.decision_review else {
            return false;
        };
        if round.dismissal_id.as_ref().is_none_or(|id| id.0.is_empty()) {
            return false;
        }
        // Go compares instants, not strings. An absent or zero latest review cannot
        // prove the dismissal belongs to an earlier round (time.Time.IsZero).
        const GO_ZERO: Time = Time(-62_135_596_800_000_000_000);
        let last = self.supervision.as_ref().and_then(|s| s.reviews.as_ref()?.last()?.at);
        last.is_none_or(|at| at == GO_ZERO || round.review_at == Some(at))
    }

    fn direction<'a>(&self, leaders: &'a [ConversationID]) -> Option<&'a ConversationID> {
        let supervisor = self.supervision.as_ref().and_then(|s| s.supervisor.as_ref());
        // Membership is checked *after* choosing the first nonblank candidate. A stale
        // explicit owner does not grant access to a different conversation.
        let id = [self.direction_id.as_ref(), supervisor, self.origin.as_ref()]
            .into_iter()
            .flatten()
            .map(|id| id.as_str().trim())
            .find(|id| !id.is_empty())?;
        leaders.iter().find(|leader| leader.as_str() == id)
    }

    fn decision(&self, expired: bool, leaders: &[ConversationID]) -> PendingCard {
        let Some(ask) = &self.ask else {
            return PendingCard::default();
        };
        let decision = ask.outcome == Some(Outcome::Decide);
        let blocked = decision && ask.delivery == Some(Delivery::Blocked);
        // A blocked round takes only a resend. Dismiss hands it back even without a review.
        let mut actions = vec![
            action(Key::Later),
            Action {
                disabled: (self.decision_review.is_none() && !blocked).then_some(true),
                ..action(Key::Dismiss)
            },
        ];
        if decision
            && !blocked
            && !expired
            && ask
                .options
                .iter()
                .flatten()
                .filter(|o| !o.label.trim().is_empty())
                .nth(1)
                .is_some()
        {
            if self.done_at.is_none()
                && self.supervision.as_ref().and_then(|s| s.state) == Some(ReviewState::NeedsUser)
                && !self.round_dismissed()
                && !ask.verdict.is_empty()
            {
                actions.push(action(Key::AskInMain));
                if let Some(target) = self.direction(leaders) {
                    actions.push(Action {
                        target: Some(target.as_str().to_owned()),
                        ..action(Key::AskInDirection)
                    });
                }
            }
            actions.push(action(Key::WriteOther));
        }
        PendingCard {
            card_class: decision.then_some(Class::Answer),
            actions: Some(actions),
            requires_review: None,
        }
    }
}

#[derive(Debug, Deserialize)]
struct Interaction {
    #[serde(deserialize_with = "word")]
    kind: Kind,
    #[serde(default, deserialize_with = "optional_word")]
    tool_name: Option<Tool>,
    dialog: Option<Record<Dialog>>,
    #[serde(default)]
    requires_review: bool,
    #[serde(default)]
    delegating: bool,
    #[serde(default)]
    terminal_only: bool,
    #[serde(default)]
    answer_in: String,
    #[serde(default)]
    can_cancel: bool,
    #[serde(default)]
    no_hand_back: bool,
}

#[derive(Debug, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Question,
    Elicitation,
    Plan,
    Permission,
    Screen,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Tool {
    AskUser,
    PersonaToolLoop,
    PersonaSessionReview,
    CommandInput,
    SecretRun,
    SecretHandoff,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
struct Dialog {
    command: String,
    detail: String,
}

impl Dialog {
    fn is_command(&self) -> bool {
        // Match the first row only, with the hub's ASCII word boundary.
        !self.command.is_empty()
            || ["Bash command", "PowerShell command"].iter().any(|prefix| {
                self.detail.strip_prefix(prefix).is_some_and(|rest| {
                    rest.as_bytes()
                        .first()
                        .is_none_or(|c| !c.is_ascii_alphanumeric() && *c != b'_')
                })
            })
    }
}

impl Interaction {
    fn card(&self) -> PendingCard {
        let class = match self.kind {
            Kind::Question | Kind::Elicitation => Class::Answer,
            Kind::Plan => Class::Approve,
            Kind::Permission if self.tool_name == Some(Tool::CommandInput) => Class::Answer,
            Kind::Permission => Class::Approve,
            Kind::Screen if self.dialog.as_ref().is_some_and(|d| d.is_command()) => Class::Approve,
            Kind::Screen => Class::Answer,
            Kind::Unknown => return PendingCard::default(),
        };
        let mut card = PendingCard {
            card_class: Some(class),
            requires_review: self.requires_review.then_some(true),
            actions: None,
        };
        let question = self.kind == Kind::Question;
        if (self.delegating && !question)
            || (question && self.tool_name == Some(Tool::PersonaSessionReview))
            || (self.terminal_only && !self.answer_in.is_empty())
            || (self.kind == Kind::Permission && matches!(self.tool_name, Some(Tool::SecretRun | Tool::SecretHandoff)))
        {
            return card;
        }
        let tool_loop = question && self.tool_name == Some(Tool::PersonaToolLoop);
        let mut add = |key| card.actions.get_or_insert_with(Vec::new).push(action(key));
        if question && self.can_cancel {
            add(Key::Skip);
        }
        if !self.no_hand_back && !tool_loop && !(question && self.tool_name == Some(Tool::AskUser)) {
            add(Key::HandBack);
        }
        if question && !tool_loop {
            add(Key::WriteOther);
        }
        card
    }
}

fn action(key: Key) -> Action {
    Action {
        key,
        disabled: None,
        target: None,
    }
}

/// A missing ask or an unsupported interaction has no card (`{}`). No actions means
/// the field is absent, including for a write-back whose offers are carried separately.
pub fn project(input: &Input) -> PendingCard {
    match &*input.0 {
        Request::Decision {
            facts,
            expired,
            direction_leaders,
        } => facts.decision(*expired, direction_leaders.as_deref().unwrap_or_default()),
        Request::Interaction { interaction } => interaction.card(),
        Request::ReplyDraft {} | Request::WriteBack {} => PendingCard {
            card_class: Some(Class::ConfirmSend),
            actions: matches!(*input.0, Request::ReplyDraft {}).then(|| vec![action(Key::Later), action(Key::Dismiss)]),
            requires_review: None,
        },
    }
}

/// Shared host decoder. A malformed request is an error, never an empty card or an echo of its contents.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input = serde_json::from_str(json).map_err(|_| "card_actions: invalid input")?;
    serde_json::to_string(&project(&input)).map_err(|_| "card_actions: invalid result")
}
