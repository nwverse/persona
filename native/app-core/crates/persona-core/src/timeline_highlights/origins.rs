//! Input membership and the normalized origin that the native timeline displays.

use super::{Block, Group, Kind};
use crate::background_fold::{
    matches_delivery,
    text::{Prompt, legacy_prompt, opening},
};
use crate::projection_input::{message_source, optional_word, word};
use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum Origin {
    Supervision,
    Scheduled,
    Relay,
    Extension,
    System,
}

#[derive(Clone, Copy, Default, Deserialize)]
#[serde(rename_all = "snake_case")]
pub(super) enum OriginFormat {
    #[default]
    Display,
    Wire,
}

/// The five display origins have two historical wire spellings. Keep the choice at serialization,
/// not in turn membership or in the reference reader used by the differential.
pub(super) struct EncodedOrigin(pub Origin, pub OriginFormat);

impl Serialize for EncodedOrigin {
    fn serialize<S: serde::Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        match (self.0, self.1) {
            (Origin::Scheduled, OriginFormat::Wire) => s.serialize_str("scheduled_task"),
            (Origin::Relay, OriginFormat::Wire) => s.serialize_str("conversation"),
            (value, _) => value.serialize(s),
        }
    }
}

impl Origin {
    pub(super) fn normalize(raw: &str) -> Option<Self> {
        match raw.trim() {
            "scheduled_task" | "scheduled" => Some(Self::Scheduled),
            "conversation" | "relay" => Some(Self::Relay),
            "supervision" => Some(Self::Supervision),
            "extension" => Some(Self::Extension),
            "system" => Some(Self::System),
            _ => None,
        }
    }
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Provenance {
    Supervision,
    #[serde(alias = "patrol", alias = "followup", alias = "scheduled_task")]
    Scheduled,
    #[serde(alias = "conversation", alias = "side_conversation")]
    Relay,
    Extension,
    #[serde(alias = "notice", alias = "meeting")]
    System,
    #[serde(alias = "auto-continue")]
    AutoContinue,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
pub(super) struct Source {
    #[serde(deserialize_with = "word")]
    kind: Provenance,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum InjectionKind {
    Followup,
    ExtensionEvent,
    System,
    TaskNotice,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum State {
    Supervise,
    Wake,
    LimitContinue,
    LimitFallback,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Level {
    User,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
pub(super) struct Injection {
    #[serde(default, deserialize_with = "optional_word")]
    kind: Option<InjectionKind>,
    #[serde(default, deserialize_with = "optional_word")]
    state: Option<State>,
    #[serde(default, deserialize_with = "optional_word")]
    level: Option<Level>,
}

impl Injection {
    fn origin(&self) -> Provenance {
        match self.kind {
            Some(InjectionKind::Followup) => Provenance::Scheduled,
            _ if self.state == Some(State::Supervise) => Provenance::Supervision,
            Some(InjectionKind::ExtensionEvent) => Provenance::Extension,
            Some(InjectionKind::TaskNotice | InjectionKind::System) => Provenance::System,
            _ => Provenance::Unknown,
        }
    }
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Envelope {
    Trigger,
    Message,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Sender {
    Bot,
    User,
    #[serde(other)]
    Unknown,
}

#[derive(Deserialize)]
pub(super) struct Automation {
    #[serde(default, deserialize_with = "optional_word")]
    kind: Option<Envelope>,
    #[serde(default, deserialize_with = "optional_word")]
    sender_type: Option<Sender>,
}

impl Block {
    pub(super) fn promoted(&self) -> bool {
        self.supervision_user
            || self.fold.as_ref().is_some_and(|f| f.supervision_user)
            || self
                .injected
                .as_ref()
                .is_some_and(|i| i.state == Some(State::Supervise) && i.level == Some(Level::User))
    }
}

// A removed reminder, hidden comment or empty request alone is not a turn. An attributed
// context, like an attachment, still occupies an input position even without preview text.
fn input_text(mut body: &str) -> &str {
    loop {
        body = body.trim();
        let Some((_, close)) = [
            ("<!--", "-->"),
            ("<system-reminder", "</system-reminder>"),
            ("<ADDITIONAL_METADATA", "</ADDITIONAL_METADATA>"),
            ("<persona-view-errors", "</persona-view-errors>"),
        ]
        .into_iter()
        .find(|(open, _)| body.starts_with(open)) else {
            break;
        };
        body = body.split_once(close).map_or("", |(_, rest)| rest);
    }
    body.strip_prefix("<USER_REQUEST>").map_or(body, |s| {
        s.split_once("</USER_REQUEST>").map_or(s, |(request, _)| request).trim()
    })
}

impl Group {
    pub(super) fn observe(&mut self, item: &Block, index: usize) {
        let text = opening(&item.text);
        let mut source = item.source.as_ref().map(|s| s.kind);
        let mut continuation = item.injected.as_ref().is_some_and(|injection| {
            matches!(
                injection.state,
                Some(State::Wake | State::LimitContinue | State::LimitFallback)
            )
        });
        let local = item.kind == Kind::Text && item.from.is_empty();
        if source.is_none()
            && local
            && let Some(meta) = text.source.and_then(message_source)
            && matches_delivery(item.client_msg_id.as_str(), &meta)
        {
            source = Some(Provenance::deserialize(serde_json::Value::String(meta.kind)).unwrap_or(Provenance::Unknown));
        }
        if source.is_none() {
            source = item.injected.as_ref().map(|i| i.origin());
        }
        if source.is_none() && local && item.client_msg_id.as_str().is_empty() && text.source.is_none() {
            source = match legacy_prompt(text.body) {
                Some(Prompt::User | Prompt::Supervision) => Some(Provenance::Supervision),
                Some(Prompt::Continuation) => {
                    continuation = true;
                    Some(Provenance::AutoContinue)
                }
                Some(Prompt::Followup) => Some(Provenance::Scheduled),
                _ if text.relay => Some(Provenance::Relay),
                _ if crate::cache_window::automatic_prompt(text.body) => Some(Provenance::System),
                _ => None,
            };
        }
        let bot = item
            .botmux
            .as_ref()
            .is_some_and(|b| b.kind == Some(Envelope::Trigger) || b.sender_type == Some(Sender::Bot));
        let body = input_text(text.body);
        let origin = match source {
            Some(Provenance::Supervision) => Origin::Supervision,
            Some(Provenance::Scheduled) => Origin::Scheduled,
            Some(Provenance::Relay) => Origin::Relay,
            Some(Provenance::Extension) => Origin::Extension,
            Some(Provenance::System) => Origin::System,
            _ if !item.from.is_empty() => Origin::Relay,
            _ if bot => Origin::Extension,
            Some(Provenance::Unknown | Provenance::AutoContinue) => Origin::System,
            None if item.wake || item.supervision_user => Origin::System,
            None if item.kind == Kind::Text && body.starts_with("/loop") => Origin::Scheduled,
            None => {
                self.present |= item.kind == Kind::Image
                    || !body.is_empty()
                    || crate::turns::leading_context(&item.text).is_some_and(|(attrs, _, _)| !attrs.trim().is_empty());
                return;
            }
        };
        self.origin.get_or_insert(origin);
        self.separate |= !item.queued && !continuation && source != Some(Provenance::AutoContinue);
        self.supervision |= index == self.start && source == Some(Provenance::Supervision);
    }
}
