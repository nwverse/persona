//! Old transcripts lack `injected.line`. Recognize the hub's exact envelopes, never a guessed
//! substring or a translated fallback. Only the yes/no decision is needed for chat search.

use crate::cache_window::automatic_prompt;
use crate::legacy_notice::{Notice, recognize};
use crate::projection_input::title_marker;

/// Only distinctions that affect legacy prompt recognition. All four count as deliveries for
/// the index, but only some allow a model-only card to be hidden from the in-chat fields.
#[derive(Clone, Copy, PartialEq, Eq)]
pub(super) enum Source {
    Extension,
    BoundSupervision,
    SubscribedNotice,
    Other,
}

/// `prompts.ParseInjected`, after the owner and client-ID gates in `searchInjected`.
pub(super) fn prompt(mut text: &str, source: Option<Source>) -> bool {
    if source == Some(Source::SubscribedNotice)
        && let Some((head, rest)) = text.split_once('\n')
        && owner_retry(head)
    {
        text = rest.trim_start_matches(['\r', '\n']);
    }
    if let Some(notice) = recognize(text, source.is_none()) {
        return notice != Notice::Extension || matches!(source, None | Some(Source::Extension));
    }
    let (head, rest) = text.split_once('\n').unwrap_or((text, ""));
    match head {
        "<persona-limit-continue />" | "<persona-limit-fallback />" => !rest.trim().is_empty(),
        _ if head.starts_with("<persona-wake") => !rest.trim().is_empty() && title_marker(head, "wake"),
        // i18n-ignore: historical wire text from server/internal/prompts/injected.go.
        _ if head.starts_with("🔔 任务「") => {
            rest.contains("这是 Persona 的任务通知")
                && pattern!(
                    r"^🔔 任务「.+」(?:做完了|在等用户|被模型服务出错打断了|stopped in the agent|没开起来)(?:（.+）)?$"
                )
                .is_match(head)
        }
        _ => {
            head.starts_with("⏰（Persona 叫你接着做）订阅的用量额度已经重置了")
                || automatic_prompt(text)
                || source == Some(Source::BoundSupervision) && routed_card(head, rest)
        }
    }
}

// i18n-ignore: the three exact owner-answer headers from assistant/card_wake_retry.md.
fn owner_retry(head: &str) -> bool {
    matches!(
        head,
        "The previous turn left this card unhandled. Take action in this turn. Check whether the user's choice was already carried out before proceeding, and tell the user the result."
            | "前のターンでこのカードが処理されませんでした。このターンで対応してください。ユーザーが選んだ操作が実行済みか確認してから対応し、結果をユーザーに伝えてください。"
            | "上一个回合没有处理这张卡片。请在本回合处理。先核对用户选定的操作是否已执行，再继续处理并告诉用户结果。"
    )
}

/// `parseRoutedCardInjected` only recognizes internal cards with a persisted supervision relay.
/// A similar header in an owner's text carries no provenance and cannot hide their words.
fn routed_card<'a>(mut head: &'a str, mut rest: &'a str) -> bool {
    // i18n-ignore: non-owner wire retry and card headers in the three supported languages.
    if head.starts_with("The previous turn left this card unhandled. Take action in this turn. Answer with interaction_answer.")
        || head.starts_with("上一个回合没有处理这张卡片。请在本回合处理。用 interaction_answer 回答；")
        || head.starts_with("前のターンでこのカードが処理されませんでした。このターンで対応してください。interaction_answer で回答してください。")
    {
        let Some(card) = rest.trim_start_matches(['\r', '\n']).split_once('\n') else { return false };
        (head, rest) = card;
    }
    let source = [
        ("请审核这张内部卡片（", "）。"),
        ("この内部カード（", "）を審査してください。"),
        ("Non-owner card (", ") routed to you for a decision."),
        ("Card (", ") routed to you for a decision."),
    ]
    .into_iter()
    .find_map(|(prefix, suffix)| head.strip_prefix(prefix)?.strip_suffix(suffix));
    matches!(
        source,
        Some(
            "agent_permission"
                | "agent_question"
                | "agent_plan"
                | "device_control"
                | "extension_approval"
                | "park_watch_approval"
                | "tool_permission"
                | "ask_user"
                | "confirm_outbound"
        )
    ) && rest
        .split('\n')
        .next()
        .is_some_and(|line| line.starts_with("interaction_id=") && line.contains(" kind="))
}
