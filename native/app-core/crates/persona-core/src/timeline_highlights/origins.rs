//! Input membership and the normalized origin that the native timeline displays.

use super::{Block, Group, Kind, Role};
use crate::background_fold::{
    matches_delivery,
    text::{Opening, Prompt, legacy_prompt, opening},
};
use crate::legacy_notice::{Notice, automated_delivery, manager_id, recognize};
use crate::projection_input::{MessageSource, message_source, optional_word, word};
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

/// Snapshot origins are already on the wire. Only translate the two known spellings
/// for display. Every other nonempty value is an opaque non-user origin.
pub(super) enum EncodedOrigin<'a> {
    Known(Origin, OriginFormat),
    Snapshot(&'a str),
}

impl Serialize for EncodedOrigin<'_> {
    fn serialize<S: serde::Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        match self {
            Self::Known(Origin::Scheduled, OriginFormat::Wire) => s.serialize_str("scheduled_task"),
            Self::Known(Origin::Relay, OriginFormat::Wire) => s.serialize_str("conversation"),
            Self::Known(value, _) => value.serialize(s),
            Self::Snapshot(raw) => s.serialize_str(raw),
        }
    }
}

impl<'a> EncodedOrigin<'a> {
    pub(super) fn from_snapshot(raw: &'a str, format: OriginFormat) -> Option<Self> {
        match (raw, format) {
            ("", _) => None,
            ("scheduled_task", OriginFormat::Display) => Some(Self::Known(Origin::Scheduled, format)),
            ("conversation", OriginFormat::Display) => Some(Self::Known(Origin::Relay, format)),
            _ => Some(Self::Snapshot(raw)),
        }
    }
}

#[derive(Clone, Copy, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Provenance {
    Supervision,
    Followup,
    Patrol,
    #[serde(alias = "scheduled_task")]
    Scheduled,
    #[serde(alias = "conversation", alias = "side_conversation")]
    Relay,
    Extension,
    #[serde(rename = "notice", alias = "meeting")]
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
            Some(InjectionKind::Followup) => Provenance::Followup,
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

const LOGICAL_RELAY: &str = "segment-once:relay-";

impl Block {
    pub(super) fn promoted(&self) -> bool {
        if self.supervision_user || self.fold.as_ref().is_some_and(|f| f.supervision_user) {
            return true;
        }
        if let Some(injected) = &self.injected {
            return injected.state == Some(State::Supervise) && injected.level == Some(Level::User);
        }
        // transcripttext.Project can recover the level even when ItemSource already found
        // supervision. A relay needs a matching source; an app delivery never qualifies.
        let id = self.client_msg_id.as_str();
        if self.role != Role::User
            || self.kind != Kind::Text
            || !self.from.is_empty()
            || !(id.is_empty() || id.starts_with(LOGICAL_RELAY))
        {
            return false;
        }
        let text = opening(&self.text);
        if legacy_prompt(text.body) != Some(Prompt::User) {
            return false;
        }
        let meta = text.source.and_then(message_source);
        if text.source.is_some() && meta.is_none() {
            return false; // owner or malformed explicit provenance
        }
        let source = self.source.as_ref().map(|s| s.kind);
        if id.is_empty() {
            return source != Some(Provenance::Scheduled);
        }
        source == Some(Provenance::Supervision)
            || source.is_none() && meta.is_some_and(|s| s.kind == "supervision" && matches_delivery(id, &s))
    }

    fn provenance(
        &self,
        text: &Opening<'_>,
        meta: Option<MessageSource>,
        prompt: Option<Prompt>,
    ) -> Option<Provenance> {
        if let Some(source) = &self.source {
            return Some(source.kind);
        }
        let injected = self.injected.as_ref().map(|i| i.origin());
        if self.kind != Kind::Text || !self.from.is_empty() {
            return injected;
        }
        let id = self.client_msg_id.as_str();
        if text.source.is_some() {
            let Some(meta) = meta else {
                return injected;
            };
            if matches_delivery(id, &meta) {
                return Some(
                    Provenance::deserialize(serde_json::Value::String(meta.kind)).unwrap_or(Provenance::Unknown),
                );
            }
            // A wait wake keeps its manager ID even when an old transcript includes a source
            // block. Check the original envelope, never quoted text behind an owner marker.
            return injected.or_else(|| {
                (automated_delivery(id, &self.text)
                    || manager_id(id) && meta.kind == "notice" && meta.title.as_deref() == Some("Inbox"))
                .then_some(Provenance::System)
            });
        }
        if injected.is_some() {
            return injected;
        }
        if automated_delivery(id, &self.text) {
            return Some(Provenance::System);
        }
        // A restart ID carries only answer-again. A logical relay without a source can
        // carry an approval result, but never a pasted extension event or digest.
        if !id.is_empty() {
            if id.starts_with("turn-resume:") {
                return (recognize(text.body, false) == Some(Notice::Recovery)).then_some(Provenance::System);
            }
            return (id.starts_with(LOGICAL_RELAY) && recognize(text.body, true) == Some(Notice::Approval))
                .then_some(Provenance::System);
        }
        if text.relay {
            return Some(Provenance::Relay);
        }
        match prompt {
            Some(Prompt::User | Prompt::Supervision) => Some(Provenance::Supervision),
            Some(Prompt::Followup | Prompt::Continuation) => Some(Provenance::Followup),
            _ => match recognize(text.body, true) {
                Some(Notice::Extension) => Some(Provenance::Extension),
                Some(Notice::System | Notice::Recovery | Notice::Approval) => Some(Provenance::System),
                None if crate::cache_window::automatic_prompt(text.body) => Some(Provenance::System),
                None => None,
            },
        }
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

// Only the leading attachments can change whether the preview starts with /loop. Skip
// the same wrappers as transcript.inputIndexBody without altering actual input presence.
fn starts_loop(mut text: &str) -> bool {
    if !text.contains("/loop") {
        return false;
    }
    loop {
        text = text.trim_start();
        if let Some(rest) = text.strip_prefix("[Image #") {
            let digits = rest.trim_start_matches(|c: char| c.is_ascii_digit());
            let Some(tail) = digits.strip_prefix(']').filter(|_| digits.len() < rest.len()) else {
                return false;
            };
            text = tail;
        } else if let Some(rest) = text.strip_prefix("<attached_images>") {
            let Some((_, tail)) = rest.split_once("</attached_images>") else {
                return false;
            };
            text = tail;
        } else if let Some(tail) = file_tail(text) {
            text = tail;
        } else if let Some(tail) = image_tail(text) {
            text = tail;
        } else {
            return text.starts_with("/loop");
        }
    }
}

fn tag_end(attrs: &str) -> Option<&str> {
    if attrs.starts_with(|c: char| c.is_ascii_alphanumeric() || c == '_') {
        return None;
    }
    Some(attrs.split_once('>')?.1)
}

fn file_tail(text: &str) -> Option<&str> {
    let after = text.strip_prefix('<')?;
    let mut namespaces = crate::compat::message_namespaces().into_iter();
    let attrs = namespaces.find_map(|ns| after.strip_prefix(ns)?.strip_prefix("-file"))?;
    let tail = tag_end(attrs)?.trim_start_matches(|c: char| c.is_ascii_whitespace());
    let closing = tail.strip_prefix("</").and_then(|s| {
        crate::compat::message_namespaces()
            .into_iter()
            .find_map(|ns| s.strip_prefix(ns)?.strip_prefix("-file>"))
    });
    Some(closing.unwrap_or(tail))
}

fn image_tail(text: &str) -> Option<&str> {
    if let Some(alt) = text.strip_prefix("![") {
        let (_, rest) = alt.split_once(']').filter(|(label, _)| !label.contains(['\n', '\r']))?;
        let (link, end) = rest
            .strip_prefix('(')
            .map(|s| (s, ')'))
            .or_else(|| rest.strip_prefix('[').map(|s| (s, ']')))?;
        return link
            .split_once(end)
            .filter(|(s, _)| !s.contains(['\n', '\r']))
            .map(|(_, tail)| tail);
    }
    if text.get(..4).is_some_and(|s| s.eq_ignore_ascii_case("<img")) {
        return tag_end(&text[4..]);
    }
    const DATA: &str = "data:image/";
    if text.get(..DATA.len())?.eq_ignore_ascii_case(DATA) {
        let data = &text[DATA.len()..];
        let end = data.find(|c: char| c.is_ascii_whitespace() || matches!(c, '<' | '>' | '\'' | '"' | ')'))?;
        return (end != 0).then_some(&data[end..]);
    }
    None
}

impl Group {
    pub(super) fn observe(&mut self, item: &Block, index: usize) {
        let text = opening(&item.text);
        let meta = text.source.and_then(message_source);
        // ItemSource and ParseInjected answer different questions. A followup keeps
        // its scheduled origin even when its body continues the previous turn.
        let prompt = if item.injected.is_none()
            && item.kind == Kind::Text
            && item.client_msg_id.as_str().is_empty()
            && item.from.is_empty()
            && (text.source.is_none() || meta.is_some())
        {
            legacy_prompt(text.body)
        } else {
            None
        };
        let source = item.provenance(&text, meta, prompt);
        let continuation = if let Some(injection) = &item.injected {
            matches!(
                injection.state,
                Some(State::Wake | State::LimitContinue | State::LimitFallback)
            )
        } else {
            // transcripttext.Project also fills in missing injections behind other
            // sources, except for the visible instructions of an external scheduler.
            source != Some(Provenance::Scheduled) && prompt == Some(Prompt::Continuation)
        };
        let bot = item
            .botmux
            .as_ref()
            .is_some_and(|b| b.kind == Some(Envelope::Trigger) || b.sender_type == Some(Sender::Bot));
        let body = input_text(text.body);
        let origin = match source {
            Some(Provenance::Supervision) => Origin::Supervision,
            Some(Provenance::Scheduled | Provenance::Followup | Provenance::Patrol) => Origin::Scheduled,
            Some(Provenance::Relay) => Origin::Relay,
            Some(Provenance::Extension) => Origin::Extension,
            Some(Provenance::System) => Origin::System,
            // turnOriginOf falls back to the injection for a source without a display
            // origin. Another block in the same stem can still make the group visible.
            Some(Provenance::Unknown | Provenance::AutoContinue)
                if prompt == Some(Prompt::Continuation)
                    || item
                        .injected
                        .as_ref()
                        .is_some_and(|i| matches!(i.kind, Some(InjectionKind::Followup))) =>
            {
                Origin::Scheduled
            }
            _ if !item.from.is_empty() => Origin::Relay,
            _ if bot => Origin::Extension,
            Some(Provenance::Unknown | Provenance::AutoContinue) => Origin::System,
            None if item.wake || item.supervision_user => Origin::System,
            None if item.kind == Kind::Text && starts_loop(body) => Origin::Scheduled,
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
