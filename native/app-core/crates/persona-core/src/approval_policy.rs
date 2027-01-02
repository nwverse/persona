//! Offline approval affordances, not authorization. Lock state says nothing about
//! the content requirements, answer validity or whether a request is still open.

use crate::projection_input::{record, word};
use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Profile {
    IosCurrent,
    Unified,
}

#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Entry {
    Conversation,
    Notification,
    LockScreen,
    Watch,
    SiriShortcut,
}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Plan,
    Permission,
    Question,
    Screen,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Query {
    #[serde(deserialize_with = "word")]
    profile: Profile,
    #[serde(deserialize_with = "word")]
    entry: Entry,
    #[serde(deserialize_with = "word")]
    kind: Kind,
    locked: bool,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "snake_case")]
enum ActionId {
    ApproveAll,
    ApproveEdits,
    ApproveStepwise,
    Reject,
    Allow,
    Deny,
    Always,
    Answer,
    ScreenAnswer,
    ChooseOption,
    OpenApp,
    Dismiss,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
enum PlanMode {
    BypassPermissions,
    AcceptEdits,
    Default,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum Authentication {
    Required,
    None,
    PlatformDefault,
    Unspecified,
}

impl Authentication {
    fn requires_unlock(self, locked: bool) -> Option<bool> {
        match self {
            Self::Required => Some(locked),
            Self::None => Some(false),
            Self::PlatformDefault | Self::Unspecified if locked => None,
            Self::PlatformDefault | Self::Unspecified => Some(false),
        }
    }
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Requirement {
    NotRejecting,
    FeedbackEmpty,
    ReasonEmpty,
    FullPlanRead,
    SessionPresent,
    SingleQuestionSingleChoice,
    QuestionNotIrreversible,
    PlainDialogOption,
    AlwaysOffered,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum TextInput {
    Feedback,
    Message,
    None,
}

#[derive(Serialize)]
struct Action {
    id: ActionId,
    #[serde(skip_serializing_if = "Option::is_none")]
    mode: Option<PlanMode>,
    authentication: Authentication,
    requires_unlock: Option<bool>,
    available_now: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    requirements: Option<&'static [Requirement]>,
    #[serde(skip_serializing_if = "Option::is_none")]
    input: Option<TextInput>,
    #[serde(skip_serializing_if = "Option::is_none")]
    max_options: Option<u8>,
}

impl Action {
    fn requiring(mut self, gates: &'static [Requirement]) -> Self {
        self.requirements = Some(gates);
        self
    }

    fn with_input(mut self, input: TextInput) -> Self {
        self.input = Some(input);
        self
    }
}

impl Query {
    fn action(&self, id: ActionId, authentication: Authentication) -> Action {
        let requires_unlock = authentication.requires_unlock(self.locked);
        Action {
            id,
            mode: match id {
                ActionId::ApproveAll => Some(PlanMode::BypassPermissions),
                ActionId::ApproveEdits => Some(PlanMode::AcceptEdits),
                ActionId::ApproveStepwise => Some(PlanMode::Default),
                _ => None,
            },
            authentication,
            requires_unlock,
            available_now: requires_unlock.map(|required| !required),
            requirements: None,
            input: None,
            max_options: matches!(id, ActionId::ChooseOption).then_some(3),
        }
    }

    fn actions(&self) -> Vec<Action> {
        use ActionId::*;
        use Authentication::{None as NoAuth, PlatformDefault, Required};
        use Kind::*;
        use Requirement::*;

        let required = |id| self.action(id, Required);
        let unified = self.profile == Profile::Unified;
        match self.entry {
            Entry::Conversation => {
                let mut actions = match self.kind {
                    Plan if unified => vec![
                        required(ApproveAll).requiring(&[FullPlanRead, FeedbackEmpty]),
                        required(ApproveEdits).requiring(&[FeedbackEmpty]),
                        required(ApproveStepwise).requiring(&[FeedbackEmpty]),
                        required(Reject),
                    ],
                    Plan => vec![
                        required(ApproveAll).requiring(&[NotRejecting]),
                        required(ApproveEdits).requiring(&[NotRejecting]),
                        required(Reject),
                    ],
                    Permission => vec![
                        required(Allow).requiring(if unified { &[ReasonEmpty] } else { &[] }),
                        required(Deny),
                        required(Always).requiring(if unified {
                            &[SessionPresent, ReasonEmpty, AlwaysOffered]
                        } else {
                            &[SessionPresent]
                        }),
                    ],
                    Question => vec![required(Answer)],
                    Screen => vec![required(ScreenAnswer)],
                };
                actions.push(required(Dismiss));
                actions
            }
            Entry::Notification | Entry::LockScreen => {
                let notification = self.entry == Entry::Notification;
                let mut actions = match self.kind {
                    Plan if notification => vec![
                        required(ApproveEdits),
                        self.action(Reject, if unified { NoAuth } else { Required })
                            .with_input(TextInput::Feedback),
                    ],
                    Plan => vec![required(ApproveEdits)],
                    Permission => vec![
                        required(Allow),
                        self.action(Deny, NoAuth).with_input(if notification && unified {
                            TextInput::Message
                        } else {
                            TextInput::None
                        }),
                    ],
                    Question if notification && unified => {
                        vec![required(ChooseOption).requiring(&[SingleQuestionSingleChoice, QuestionNotIrreversible])]
                    }
                    Screen if notification && unified => vec![required(ChooseOption).requiring(&[PlainDialogOption])],
                    Question | Screen => vec![],
                };
                actions.push(required(OpenApp));
                actions
            }
            Entry::Watch => {
                let yes = if unified { Required } else { PlatformDefault };
                let no = if unified { NoAuth } else { PlatformDefault };
                let mut actions = match self.kind {
                    Plan => vec![self.action(ApproveEdits, yes), self.action(Reject, no)],
                    Permission => vec![self.action(Allow, yes), self.action(Deny, no)],
                    Question => vec![self.action(Answer, PlatformDefault)],
                    Screen => vec![self.action(ScreenAnswer, PlatformDefault)],
                };
                actions.push(self.action(Dismiss, PlatformDefault));
                actions
            }
            Entry::SiriShortcut => vec![required(match self.kind {
                Plan => ApproveEdits,
                Permission => Allow,
                Question | Screen => OpenApp,
            })],
        }
    }
}

/// Project exactly one matrix cell. Unknown inputs never select a default policy.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "approval_policy: invalid input";
    #[derive(Serialize)]
    struct Policy {
        actions: Vec<Action>,
    }
    if json.len() > crate::REPLAY_LIMIT {
        return Err(INVALID);
    }
    let query: Query = record(json).ok_or(INVALID)?;
    serde_json::to_string(&Policy {
        actions: query.actions(),
    })
    .map_err(|_| INVALID)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn unstated_authentication_never_allows_a_locked_action() {
        for rule in [Authentication::PlatformDefault, Authentication::Unspecified] {
            assert_eq!(rule.requires_unlock(true), None);
            assert_eq!(rule.requires_unlock(false), Some(false));
        }
    }
}
