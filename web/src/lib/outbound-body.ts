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
 * body, subject, attachments or editable draft is a missing body and blocks Allow. An outward message card with
 * neither a preview nor a non-blank editable draft is a missing body too; a non-message outward write (a tainted
 * command, deploy or other owner action) and an exact owner proposal show their full command or operation instead
 * and are not blocked. A card without a preview and without an editable draft keeps its existing behavior.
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

/** True when the card carries outbound message content: an outward message channel, an editable draft field (even
 *  blank), sender choices, a frozen draft digest or a voice-lint report. Other outward writes carry none of these. */
function hasMessageContent(ix: Interaction): boolean {
  return outwardMessageChannel(ix.tool_name)
    || typeof ix.editable_text === "string"
    || (ix.sender_options?.length ?? 0) > 0
    || trimmed(ix.default_sender) !== null
    || trimmed(ix.draft_sha256) !== null
    || (ix.lint_report !== undefined && ix.lint_report !== null);
}

/** Exact owner proposals show their complete arguments unclipped (mirrors server ask_cards.go). */
function isExactOwnerProposal(ix: Interaction): boolean {
  return ix.owner_proposal === true && trimmed(ix.approval_batch_id) !== null;
}

export function outboundBodyReview(ix: Interaction): OutboundBodyReview | null {
  const preview = ix.message_preview;
  const hasEditableDraft = trimmed(ix.editable_text) !== null;
  if (!preview && !hasEditableDraft) {
    if (!isOutwardCard(ix) || isExactOwnerProposal(ix) || !hasMessageContent(ix)) return null;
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
