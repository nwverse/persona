import type { Interaction } from "./types";

/** The eight outward message channels, mirrored from server `proto.OutwardMessageChannel`. */
export const OUTWARD_MESSAGE_CHANNELS: ReadonlySet<string> = new Set([
  "message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli",
]);

/** Mirrors server `proto.OutwardMessageChannel`: trims and lowercases the channel name. */
export function outwardMessageChannel(channel: string | undefined | null): boolean {
  return typeof channel === "string" && OUTWARD_MESSAGE_CHANNELS.has(channel.trim().toLowerCase());
}

/** Mirrors server `proto.Interaction.IsOutwardCard`: outward flag, canonical preview, non-blank editable draft, or an
 *  outward channel tool name. */
export function isOutwardCard(ix: Interaction): boolean {
  return ix.outward_write === true
    || ix.message_preview !== undefined && ix.message_preview !== null
    || trimmed(ix.editable_text) !== null
    || outwardMessageChannel(ix.tool_name);
}

/**
 * One body-completeness judgment for an outward message approval card, shared by the preview rendering and every
 * Allow entry point (button, Enter, confirmation, owner reply). The server `summary` is never treated as the body.
 *
 * A truncated preview without a complete editable draft blocks Allow even when attachments exist. A complete
 * preview with no text but a subject and/or attachments shows them and can be allowed. A complete preview with no
 * body, subject, attachments or editable draft is a missing body and blocks Allow. An outward card with neither a
 * preview nor a non-blank editable draft is missing its body too and blocks Allow by default: only an exact owner
 * proposal (which shows its complete arguments unclipped), an un-gated built-in non-message outward write (a
 * tainted shell command, device control or browser run with no message metadata) and an un-gated, un-metadated
 * non-message connector write that shows a non-blank operation summary not cut by the server card limit (a board,
 * issue or similar change with no outward channel, message-send action or opaque proxy wrapper) stay approvable,
 * since their card shows the operation instead. A card without a preview and without an editable draft that is not
 * an outward card keeps its existing behavior.
 */
export interface OutboundBodyReview {
  /** Canonical preview body; null when the preview has no non-blank text. */
  body: string | null;
  subject: string | null;
  attachments: string[];
  truncated: boolean;
  /** Truncation metadata preserved from the preview, shown whenever the preview was cut. */
  truncationReason: string | null;
  originalRunes: number | null;
  /** A non-blank server-frozen editable draft exists and is the text that will be submitted. */
  hasEditableDraft: boolean;
  /** Complete preview without text; the subject and/or attachments are the content. */
  textless: boolean;
  blocked: boolean;
  /** i18n key of the blocking reason (`approval-action.*`); null when Allow is available. */
  reasonKey: string | null;
}

function trimmed(value: string | undefined | null): string | null {
  const text = value?.trim();
  return text ? text : null;
}

/** Built-in non-message outward writes: tainted shell commands, device control and browser runs. Every other
 *  outward card (gated Lark titles, MCP connectors, outward channels or unknown tools) requires a message body. */
const NON_MESSAGE_OUTWARD_TOOL_NAMES = [
  "bash", "exec_command", "shell", "computer_state", "computer_run", "browser_run", "browser_fetch_download", "iphone_do",
];
const NON_MESSAGE_OUTWARD_TOOLS: ReadonlySet<string> = new Set(NON_MESSAGE_OUTWARD_TOOL_NAMES);

/** True when the card carries outbound message metadata: an editable draft field (even blank), sender choices, a
 *  default or frozen sender, a frozen draft digest or a voice-lint report. */
function hasOutboundMessageMetadata(ix: Interaction): boolean {
  return typeof ix.editable_text === "string"
    || (ix.sender_options?.length ?? 0) > 0
    || trimmed(ix.default_sender) !== null
    || trimmed(ix.draft_sha256) !== null
    || (ix.lint_report !== undefined && ix.lint_report !== null);
}

/** Exact owner proposals show their complete arguments unclipped (mirrors server ask_cards.go). A blank editable
 *  draft string is still message metadata, so it fails closed instead. */
function isExactOwnerProposal(ix: Interaction): boolean {
  return ix.owner_proposal === true
    && typeof ix.editable_text !== "string"
    && (trimmed(ix.approval_batch_id) !== null || trimmed(ix.tool_name)?.toLowerCase() === "propose_external_actions");
}

/** True when the card carries any gated command, including a degraded gated Lark send. */
function hasGatedCommand(ix: Interaction): boolean {
  return ix.gated_command !== undefined && ix.gated_command !== null;
}

/** A built-in non-message outward write shows its full command, and must carry neither a gated command nor any
 *  outbound message metadata. */
function isNonMessageOutwardWrite(ix: Interaction): boolean {
  const tool = trimmed(ix.tool_name)?.toLowerCase();
  return !hasGatedCommand(ix)
    && !hasOutboundMessageMetadata(ix)
    && tool !== undefined
    && NON_MESSAGE_OUTWARD_TOOLS.has(tool);
}

/** Splits a tool name the way the server's connectorwire.ActionWords does: at punctuation, spaces and case changes,
 *  keeping every Unicode letter and digit. */
function toolNameWords(name: string): string[] {
  return name
    .replace(/(\p{Ll}|\p{N})(\p{Lu})/gu, "$1 $2")
    .replace(/(\p{Lu}+)(\p{Lu}\p{Ll})/gu, "$1 $2")
    .split(/[^\p{L}\p{N}]+/u)
    .filter((word) => word.length > 0)
    .map((word) => word.toLowerCase());
}

/** Outward communication verbs (server proto.ConnectorVerbDecisionClass DecisionOutward plus messaging, review and
 *  extension speech, prompt, push and alert words). */
const MESSAGE_SEND_VERBS: ReadonlySet<string> = new Set(
  "send reply forward comment publish share invite react broadcast notify announce dm review say speak tell ask talk tts followup prompt push alert whisper".split(" "),
);
/** Communication and public-text objects whose write verb makes the action an outward message write. */
const MESSAGE_OBJECTS: ReadonlySet<string> = new Set(
  "message messages mail email dm comment comments chat review post".split(" "),
);
/** Verbs that, with a communication object, send, post or change a message ("post_message", "create_comment"). */
const MESSAGE_OBJECT_VERBS: ReadonlySet<string> = new Set(
  "send reply forward post edit create add update share publish write pin unpin submit react invite comment review".split(" "),
);

/** True for generic message, comment, review or outward-notification actions, judged by the tool name's verb words
 *  rather than by a vendor or extension name. A trailing or leading "review" is an outward review action; an inner
 *  "review" is a modifier of another object ("study_change_review_status") and stays a non-message write. */
function atOutwardVerb(words: string[], verbs: ReadonlySet<string>): boolean {
  return words.some((word, index) => verbs.has(word)
    && (word !== "review" || index === 0 || index === words.length - 1));
}

/** Adjacent "follow" + "up" words say the action sends a follow-up message or instruction. */
function hasFollowUpWords(words: string[]): boolean {
  return words.some((word, index) => word === "follow" && words[index + 1] === "up");
}

function isMessageSendAction(name: string): boolean {
  const words = toolNameWords(name);
  if (hasFollowUpWords(words)) return true;
  if (atOutwardVerb(words, MESSAGE_SEND_VERBS)) return true;
  return words.some((word) => MESSAGE_OBJECTS.has(word)) && atOutwardVerb(words, MESSAGE_OBJECT_VERBS);
}

/** Generic proxy/dispatch verbs and nouns that only wrap another action behind an opaque connector tool name. */
const OPAQUE_PROXY_VERBS: ReadonlySet<string> = new Set("write call invoke dispatch proxy exec execute run launch".split(" "));
const OPAQUE_PROXY_NOUNS: ReadonlySet<string> = new Set("tool tools action actions app apps agent agents command commands request webhook".split(" "));

/** True when the tool name says nothing about the action it performs: a single word, or a connector prefix followed
 *  only by generic proxy, dispatch or wrapper nouns and verbs ("chatgpt_write", "cursorcloud_launch", "app_call_tool",
 *  "mcp_invoke"). Such a wrapper may run any underlying write, including sending a message, so it fails closed. */
function isOpaqueProxyConnectorAction(words: string[]): boolean {
  if (words.length <= 1) return true;
  return words.slice(1).every((word) => OPAQUE_PROXY_VERBS.has(word) || OPAQUE_PROXY_NOUNS.has(word));
}

/** Server connector action names are plain ASCII identifiers; a localized or unknown title fails closed. */
const CONNECTOR_ACTION_NAME = /^[A-Za-z0-9_.:-]+$/;
/** Server connector/gate.go `card(summary)` cut suffix, escaped so the source carries no CJK copy. The card can
 *  append the audience and notice lines after the cut, so the suffix is matched wherever it appears. */
const TRUNCATED_SUMMARY_SUFFIX = /\n\n\uFF08\u540E\u9762\u8FD8\u6709 \d+ \u5B57\uFF0C\u5361\u7247\u53EA\u663E\u793A\u524D \d+ \u5B57\uFF09/;

/** A connector's non-message outward write (a board item, issue, document or similar change) stays approvable only
 *  when the server sent no preview because none is a message, with no gated command, no outbound message metadata,
 *  no outward channel name, no message-send action and no opaque proxy wrapper, and the card shows a visible
 *  non-blank operation summary that does not carry the server's 16,000-rune truncation suffix. This checks only the
 *  server card cut; an extension that clips its own summary is not detected here. */
function isNonMessageConnectorWrite(ix: Interaction): boolean {
  const tool = trimmed(ix.tool_name);
  if (tool === null || !CONNECTOR_ACTION_NAME.test(tool)) return false;
  if (NON_MESSAGE_OUTWARD_TOOLS.has(tool.toLowerCase())) return false;
  if (hasGatedCommand(ix) || hasOutboundMessageMetadata(ix)) return false;
  if (outwardMessageChannel(tool) || isMessageSendAction(tool)) return false;
  if (isOpaqueProxyConnectorAction(toolNameWords(tool))) return false;
  const summary = trimmed(ix.summary);
  return summary !== null && !TRUNCATED_SUMMARY_SUFFIX.test(summary);
}

export function outboundBodyReview(ix: Interaction): OutboundBodyReview | null {
  const preview = ix.message_preview;
  const hasEditableDraft = trimmed(ix.editable_text) !== null;
  if (!preview && !hasEditableDraft) {
    if (!isOutwardCard(ix) || isExactOwnerProposal(ix) || isNonMessageOutwardWrite(ix) || isNonMessageConnectorWrite(ix)) return null;
    return {
      body: null,
      subject: null,
      attachments: [],
      truncated: false,
      truncationReason: null,
      originalRunes: null,
      hasEditableDraft: false,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_missing",
    };
  }

  const body = trimmed(preview?.body) === null ? null : preview?.body ?? null;
  const subject = trimmed(preview?.subject);
  const attachments = (preview?.attachments ?? [])
    .map((name) => name?.trim() ?? "")
    .filter((name) => name.length > 0);
  const truncationReason = trimmed(preview?.truncation_reason);
  const originalRunes = typeof preview?.original_runes === "number" && preview.original_runes > 0 ? preview.original_runes : null;
  const truncated = preview?.truncated === true || truncationReason !== null;

  if (truncated && !hasEditableDraft) {
    return {
      body,
      subject,
      attachments,
      truncated: true,
      truncationReason,
      originalRunes,
      hasEditableDraft,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_truncated",
    };
  }

  if (!truncated && body === null && subject === null && attachments.length === 0 && !hasEditableDraft) {
    return {
      body: null,
      subject: null,
      attachments: [],
      truncated: false,
      truncationReason,
      originalRunes,
      hasEditableDraft,
      textless: false,
      blocked: true,
      reasonKey: "approval-action.message_preview_missing",
    };
  }

  const textless = !truncated && body === null && !hasEditableDraft && (subject !== null || attachments.length > 0);
  return {
    body,
    subject,
    attachments,
    truncated,
    truncationReason,
    originalRunes,
    hasEditableDraft,
    textless,
    blocked: false,
    reasonKey: null,
  };
}

/** True for an allow-shaped resolution only when the outbound body is complete. Deny and clarification pass. */
export function outboundApprovalAllowed(ix: Interaction): boolean {
  return outboundBodyReview(ix)?.blocked !== true;
}
