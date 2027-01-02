//! One click on the plain question form. The host owns delays and delivery. The older
//! `answer` projection continues to give the synchronous answer without a review.

use std::collections::{BTreeMap, BTreeSet};

use serde::{Deserialize, Serialize};

use crate::answer::{self, Action, Answers, Question, QuestionOption};
use crate::ids_wire::InteractionID;
use crate::projection_input::{Record, replay_record, word};

const INVALID: &str = "question_review: invalid input";

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Profile {
    IosCurrent,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Click {
    #[serde(deserialize_with = "word")]
    profile: Profile,
    #[serde(default = "enabled")]
    steps_enabled: bool,
    interaction: Record<Card>,
    operation: Record<Gesture>,
}

fn enabled() -> bool {
    true
}

// Accept additive hub fields, but never positional arrays for any of the records.
#[derive(Deserialize)]
struct Card {
    id: InteractionID,
    kind: String,
    questions: Vec<Record<Prompt>>,
}

#[derive(Deserialize)]
struct Prompt {
    question: String,
    #[serde(default)]
    multi_select: bool,
    #[serde(default)]
    options: Vec<Record<QuestionOption>>,
}

#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Button {
    PickOption,
    Advance,
    Submit,
    ConfirmReview,
    ReviewBack,
}

type Picks = BTreeMap<String, BTreeSet<String>>;
type Other = BTreeMap<String, String>;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Gesture {
    #[serde(deserialize_with = "word")]
    action: Button,
    #[serde(default)]
    page: usize,
    #[serde(default)]
    picks: Picks,
    #[serde(default)]
    other: Other,
    #[serde(default)]
    sending: bool,
    #[serde(default)]
    reviewing: bool,
    option_index: Option<usize>,
}

#[derive(Default, Serialize)]
struct Effect {
    allowed: bool,
    resolution: Option<Answers>,
    reviewing: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    next_page: Option<usize>,
    // Only a pick changes the draft. Single choices clear, but do not remove, Other.
    #[serde(skip_serializing_if = "Option::is_none")]
    picks: Option<Picks>,
    #[serde(skip_serializing_if = "Option::is_none")]
    other: Option<Other>,
}

impl Click {
    fn apply(self) -> Option<Effect> {
        let Profile::IosCurrent = self.profile;
        let card = self.interaction.into_inner();
        let op = self.operation.into_inner();
        let mut keys = BTreeSet::new();
        if card.kind != "question"
            || card.id.as_str().is_empty()
            || op.page >= card.questions.len()
            || card
                .questions
                .iter()
                .any(|q| q.question.is_empty() || !keys.insert(&q.question))
        {
            return None;
        }
        let stepped = self.steps_enabled && card.questions.len() > 1;
        let in_review = stepped && op.reviewing;
        let mut effect = Effect {
            reviewing: op.reviewing,
            ..Effect::default()
        };
        if op.sending || in_review != matches!(op.action, Button::ReviewBack | Button::ConfirmReview) {
            return Some(effect);
        }
        let action = match op.action {
            Button::ReviewBack => {
                effect.allowed = true;
                effect.reviewing = false;
                effect.next_page = Some(op.page);
                return Some(effect);
            }
            Button::PickOption => Action::PickOption,
            Button::Advance => Action::Advance,
            Button::Submit | Button::ConfirmReview => Action::Submit,
        };
        let questions: Vec<_> = card
            .questions
            .into_iter()
            .map(|prompt| {
                let prompt = prompt.into_inner();
                Question {
                    question: prompt.question,
                    multi_select: prompt.multi_select,
                    options: prompt.options.into_iter().map(Record::into_inner).collect(),
                }
            })
            .collect();
        // The synchronous answer builder mirrors Swift's optional string. A
        // stale set of picks can yield Some("") there, but an empty answer is
        // not valid on the wire. Reject it before paging as well as on send.
        if action != Action::PickOption
            && questions
                .iter()
                .any(|q| answer::answer(q, &op.picks, &op.other).is_some_and(|value| value.is_empty()))
        {
            return None;
        }
        let next = answer::project(&answer::Input {
            interaction: answer::Interaction {
                kind: card.kind,
                questions,
            },
            operation: answer::Operation {
                action,
                page: op.page,
                picks: op.picks,
                other: op.other,
                sending: op.sending,
                option_index: op.option_index,
            },
        })?;
        // A restored review with a missing answer must not produce a partial resolution.
        if !next.allowed || (in_review && next.resolution.is_none()) {
            return Some(effect);
        }
        if let Some(resolution) = &next.resolution
            && resolution.answers.values().any(String::is_empty)
        {
            return None;
        }
        effect.allowed = true;
        if action == Action::PickOption {
            effect.picks = Some(next.picks);
            effect.other = Some(next.other);
        }
        if stepped && !in_review && next.resolution.is_some() {
            effect.reviewing = true;
            effect.next_page = Some(op.page);
        } else {
            effect.next_page = (next.page != op.page).then_some(next.page);
            effect.resolution = next.resolution;
        }
        Some(effect)
    }
}

pub fn project_json(input: &str) -> Result<String, &'static str> {
    let effect = replay_record::<Click>(input).and_then(Click::apply).ok_or(INVALID)?;
    serde_json::to_string(&effect).map_err(|_| INVALID)
}
