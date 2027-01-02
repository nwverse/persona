//! Off-thread projections of the rewind/edit contract. The caller supplies one normalized
//! candidate or an already scoped branch snapshot. Only the hub can execute a rewind.

#![forbid(unsafe_code)]

mod branch;

use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;

use crate::ids_wire::SessionID;
use crate::projection_input::{Record, Text, optional_word, web_whitespace, word};
use crate::state::AgentState as ActivityState;

const INVALID: &str = "rewind_edit: invalid input";

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Eligibility,
    RewindPoints,
    BranchView,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Request<'a> {
    #[serde(deserialize_with = "word")]
    operation: Operation,
    #[serde(borrow)]
    input: &'a RawValue,
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum ViewerRole {
    Full,
    ReadOnly,
    AnswerOnly,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Role {
    User,
    Assistant,
    System,
    #[serde(other)]
    Unknown,
}

#[derive(Debug, Deserialize, Eq, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Text,
    Image,
    ToolUse,
    ToolResult,
    Notice,
    #[serde(other)]
    Unknown,
}

// Source names are open. Only absence vs a nonempty mark matters: even a future
// attribution must keep the message out of the owner's editor and draft.
#[derive(Default, Eq, PartialEq)]
enum Attribution {
    #[default]
    Absent,
    Marked,
}

impl<'de> Deserialize<'de> for Attribution {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        match Option::<Text>::deserialize(d)? {
            Some(v) if !v.0.is_empty() => Ok(Self::Marked),
            _ => Ok(Self::Absent),
        }
    }
}

// Only for old terminal rows with no declared rewind capability. Display-name aliases
// must not turn an unknown launcher into a rewind-capable one.
#[derive(Deserialize)]
enum LegacyAgent {
    #[serde(rename = "")]
    Unspecified,
    #[serde(rename = "claude")]
    Terminal,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum ActionLabel {
    None,
    Edit,
    EditAsNew,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum BlockReason {
    Archived,
    ReadOnly,
    Guest,
    NonUserItem,
    Unsupported,
    RetiredSegment,
    BeforeCompact,
    Offline,
    Switching,
    NeedsYou,
    Working,
    Queued,
    ImageOnly,
    ImagesUnsupported,
    NotYours,
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "snake_case")]
enum ConfirmNotice {
    AgentConversation,
    AssistantBaseline,
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "snake_case")]
enum RewindAlternative {
    Branch,
}

#[derive(Debug, Deserialize, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(transparent)]
struct ItemId<'a>(#[serde(borrow)] std::borrow::Cow<'a, str>);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Candidate<'a> {
    #[serde(deserialize_with = "word")]
    viewer_role: ViewerRole,
    session: Record<Session>,
    #[serde(borrow)]
    item: Record<Message<'a>>,
}

// The envelope is closed; the hub may add fields to a session, capability set or item.
#[derive(Default, Deserialize)]
#[serde(default)]
struct Capabilities {
    send: bool,
    rewind: Option<bool>,
    rewind_code: Option<bool>,
    edit_in_place: Option<bool>,
    rewind_any_point: Option<bool>,
}

#[derive(Deserialize)]
struct Driver {
    behaviors: Option<Record<Behaviors>>,
}

#[derive(Deserialize)]
struct Behaviors {
    rewind: Option<bool>,
}

fn activity<'de, D: Deserializer<'de>>(d: D) -> Result<ActivityState, D::Error> {
    let state = Option::<Text>::deserialize(d)?;
    Ok(ActivityState::from_client(state.as_ref().map(|s| s.0.as_ref()), None))
}

#[derive(Deserialize)]
struct Session {
    session_id: SessionID,
    assistant: bool,
    #[serde(default, deserialize_with = "optional_word")]
    agent: Option<LegacyAgent>,
    #[serde(default)]
    source_kind: Attribution,
    driver: Option<Record<Driver>>,
    capabilities: Option<Record<Capabilities>>,
    #[serde(default, deserialize_with = "activity")]
    state: ActivityState,
    #[serde(default)]
    is_subagent: bool,
    #[serde(default)]
    guest: bool,
    #[serde(default)]
    archived: bool,
    #[serde(default)]
    read_only: bool,
    #[serde(default)]
    starting: bool,
    #[serde(default)]
    pending_interactions: u32,
    #[serde(default)]
    has_queued_messages: bool,
    #[serde(default)]
    has_pending_input: bool,
    #[serde(default)]
    switching: bool,
    #[serde(default)]
    local_sending: bool,
    #[serde(default)]
    can_fork: bool,
}

// Only owner targets can use a terminal's legacy rewind support.
#[derive(Clone, Copy, Eq, PartialEq)]
enum RewindScope {
    Owner,
    AnyPoint,
}

impl Session {
    fn supports_rewind(&self, scope: RewindScope) -> bool {
        if self.is_subagent || self.session_id.as_str().contains('@') {
            return false;
        }
        if let Some(declared) = self.capabilities.as_ref().and_then(|caps| caps.rewind) {
            return declared;
        }
        if self.assistant || scope == RewindScope::AnyPoint || self.source_kind == Attribution::Marked {
            return false;
        }
        self.driver
            .as_ref()
            .and_then(|driver| driver.behaviors.as_ref()?.rewind)
            .unwrap_or(matches!(
                self.agent,
                None | Some(LegacyAgent::Unspecified | LegacyAgent::Terminal)
            ))
    }

    fn needs_you(&self) -> bool {
        self.state == ActivityState::NeedsYou || self.pending_interactions > 0
    }

    fn transient_block(&self) -> Option<BlockReason> {
        // An idle Assistant can release its process. Starting is busy there, offline on an Agent.
        if !self.assistant && (self.state == ActivityState::Offline || self.starting) {
            Some(BlockReason::Offline)
        } else if self.switching {
            Some(BlockReason::Switching)
        } else if self.needs_you() {
            Some(BlockReason::NeedsYou)
        } else if self.state == ActivityState::Working || self.local_sending || self.starting {
            Some(BlockReason::Working)
        } else if self.has_queued_messages || self.has_pending_input {
            Some(BlockReason::Queued)
        } else {
            None
        }
    }
}

#[derive(Deserialize)]
struct Message<'a> {
    #[serde(borrow)]
    id: ItemId<'a>,
    #[serde(deserialize_with = "word")]
    role: Role,
    #[serde(deserialize_with = "word")]
    kind: Kind,
    #[serde(borrow)]
    text: Option<Text<'a>>,
    #[serde(default)]
    from: Attribution,
    #[serde(default)]
    source_kind: Attribution,
    #[serde(default)]
    has_images: bool,
    #[serde(default)]
    image_only: bool,
    #[serde(default)]
    queued: bool,
    #[serde(default)]
    wake: bool,
    #[serde(default)]
    injected: bool,
    #[serde(default)]
    withdrawn: bool,
    #[serde(default)]
    retired_segment: bool,
    #[serde(default)]
    before_compact: bool,
}

impl Message<'_> {
    fn owned(&self) -> bool {
        self.role == Role::User
            && !self.withdrawn
            && !self.queued
            && !self.wake
            && !self.injected
            && self.from == Attribution::Absent
            && self.source_kind == Attribution::Absent
            && (self.kind == Kind::Text || self.image_only)
    }
}

#[derive(Serialize)]
struct Eligibility {
    show_edit_action: bool,
    action_label: ActionLabel,
    can_edit_in_place: bool,
    can_rewind: bool,
    can_rewind_code: bool,
    block_reason: Option<BlockReason>,
    confirm_notice: Option<ConfirmNotice>,
}

#[derive(Serialize)]
struct Point {
    can_rewind: bool,
    needs_stop: bool,
    block_reason: Option<BlockReason>,
    alternative: Option<RewindAlternative>,
    restores_text: bool,
}

impl Point {
    fn allowed(needs_stop: bool, restores_text: bool) -> Self {
        Self {
            can_rewind: true,
            needs_stop,
            block_reason: None,
            alternative: None,
            restores_text,
        }
    }

    fn refused(reason: BlockReason, can_fork: bool) -> Self {
        Self {
            can_rewind: false,
            needs_stop: false,
            block_reason: Some(reason),
            alternative: (reason == BlockReason::BeforeCompact && can_fork).then_some(RewindAlternative::Branch),
            restores_text: false,
        }
    }
}

impl Candidate<'_> {
    fn access_block(&self) -> Option<BlockReason> {
        let s = &self.session;
        if s.archived {
            Some(BlockReason::Archived)
        } else if self.viewer_role != ViewerRole::Full
            || s.read_only
            || s.capabilities.as_ref().is_some_and(|c| !c.send)
        {
            Some(BlockReason::ReadOnly)
        } else if s.guest {
            Some(BlockReason::Guest)
        } else {
            None
        }
    }

    fn boundary(&self, scope: RewindScope) -> Option<BlockReason> {
        if !self.session.supports_rewind(scope) {
            Some(BlockReason::Unsupported)
        } else if self.item.retired_segment {
            Some(BlockReason::RetiredSegment)
        } else if self.item.before_compact {
            Some(BlockReason::BeforeCompact)
        } else {
            None
        }
    }

    fn eligibility(&self) -> Eligibility {
        use ActionLabel::{Edit, EditAsNew};
        let s = &self.session;
        let caps = s.capabilities.as_ref();
        let edit_images = caps.is_some_and(|c| c.edit_in_place == Some(true));
        let (label, can_rewind, block_reason) = if let Some(reason) = self.access_block() {
            let label = if reason == BlockReason::Guest {
                EditAsNew
            } else {
                ActionLabel::None
            };
            (label, false, Some(reason))
        } else if !self.item.owned() {
            (ActionLabel::None, false, Some(BlockReason::NonUserItem))
        } else if let Some(reason) = self.boundary(RewindScope::Owner) {
            (EditAsNew, false, Some(reason))
        } else if let Some(reason) = s.transient_block() {
            (Edit, false, Some(reason))
        } else if self.item.image_only {
            (ActionLabel::None, edit_images, Some(BlockReason::ImageOnly))
        } else if self.item.has_images && !edit_images {
            (EditAsNew, true, Some(BlockReason::ImagesUnsupported))
        } else {
            (Edit, true, None)
        };
        let action_label = if self.item.image_only { ActionLabel::None } else { label };
        Eligibility {
            show_edit_action: action_label != ActionLabel::None,
            action_label,
            can_edit_in_place: block_reason.is_none(),
            can_rewind,
            can_rewind_code: can_rewind
                && !s.assistant
                && caps.is_none_or(|c| c.rewind_code.unwrap_or(c.rewind.is_none())),
            block_reason,
            confirm_notice: can_rewind.then_some(if s.assistant {
                ConfirmNotice::AssistantBaseline
            } else {
                ConfirmNotice::AgentConversation
            }),
        }
    }

    fn rewind_point(&self) -> Point {
        let s = &self.session;
        if s.capabilities.as_ref().and_then(|c| c.rewind_any_point) != Some(true) {
            // Older peers can rewind exactly the targets accepted by the edit rule, never stop.
            let edit = self.eligibility();
            if edit.can_rewind {
                return Point::allowed(false, !self.item.image_only);
            }
            let reason = match edit.block_reason {
                Some(BlockReason::NonUserItem) => BlockReason::NotYours,
                Some(BlockReason::ImageOnly | BlockReason::ImagesUnsupported) | None => BlockReason::Unsupported,
                Some(reason) => reason,
            };
            return Point::refused(reason, s.can_fork);
        }
        if let Some(reason) = self.access_block().or_else(|| self.boundary(RewindScope::AnyPoint)) {
            return Point::refused(reason, s.can_fork);
        }
        if s.switching {
            return Point::refused(BlockReason::Switching, s.can_fork);
        }
        // Waiting messages stay queued; only an actual running or starting turn needs a stop.
        let running = s.starting || s.needs_you() || s.state == ActivityState::Working;
        let words = self
            .item
            .text
            .as_ref()
            .is_some_and(|t| t.0.chars().any(|c| !web_whitespace(c)));
        Point::allowed(running, self.item.owned() && self.item.kind == Kind::Text && words)
    }
}

/// The operation is explicit: the same input can have different edit and rewind decisions.
/// Decode the original records, not a Value round trip that would lose duplicate fields.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    let request: Record<Request<'_>> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let raw = request.input.get();
    match request.operation {
        Operation::Eligibility | Operation::RewindPoints => {
            let target: Record<Candidate> = serde_json::from_str(raw).map_err(|_| INVALID)?;
            if target.session.session_id.as_str().trim().is_empty() || target.item.id.0.trim().is_empty() {
                return Err(INVALID);
            }
            if matches!(request.operation, Operation::Eligibility) {
                serde_json::to_string(&target.eligibility())
            } else {
                serde_json::to_string(&target.rewind_point())
            }
        }
        Operation::BranchView => {
            let snapshot: Record<branch::Snapshot> = serde_json::from_str(raw).map_err(|_| INVALID)?;
            serde_json::to_string(&snapshot.view()?)
        }
    }
    .map_err(|_| "rewind_edit: invalid result")
}
