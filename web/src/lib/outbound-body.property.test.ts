// @vitest-environment jsdom
// Model-based property tests for the declared outbound review state contract (U1): the web mirrors the server
// `proto.NormalizeOutboundReviewState` + `proto.EnforceMessagePreviewReviewFloor` priority rules in outbound-body.ts,
// quick-answers.ts, notification-answer.ts and attention-signals-runtime.ts. An exhaustive finite Cartesian product of
// card inputs is checked against an independent specification oracle, and 2,600 seeded multi-step refresh, downgrade
// and reissue traces check fail-closed monotonicity, Rule 1 priority, the blank-summary downgrade, entry-point allow
// leakage, Deny preservation and the legacy U1-V7 fallback.
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import type { Interaction, Session } from "./types";

const posted = vi.hoisted(() => [] as Array<{ title?: string; body?: string; tag?: string; url?: string; ix?: string; review?: boolean }>);
const storeInteractions = vi.hoisted(() => [] as Interaction[]);

vi.mock("./notify", () => ({
  claimNotification: () => true,
  closeNotification: () => {},
  dismissNotification: () => {},
  FRONT_BEAT_MS: 20_000,
  inQuietHours: () => false,
  loadNotifyPrefs: async () => {},
  managerMuted: () => false,
  markFront: () => {},
  notificationText: () => ({ title: "Needs you", body: "Card" }),
  notifyPrefs: () => ({ input: true, done: "always" }),
  onNotifyPrefsChange: () => () => {},
  onSystemNotifyChange: () => () => {},
  otherTabInFront: () => false,
  postNotification: (n: { title?: string; body?: string; tag?: string; url?: string; ix?: string; review?: boolean }) => {
    posted.push(n);
  },
  releaseClaim: () => {},
  systemNotifyActive: () => true,
  systemNotifyAllowed: () => true,
  waitingCard: (interactions: readonly Interaction[], s: { machine_id: string; session_id: string }) =>
    interactions.find((ix) => ix.machine_id === s.machine_id && ix.session_id === s.session_id && !ix.mirror_of),
  wants: () => true,
}));

vi.mock("./store", () => ({
  getState: () => ({
    mutes: { spaces: [], sessions: [], allowed: [] as string[] },
    interactions: storeInteractions,
    sessions: {},
    assistant: { machine_id: "server", main: "main", conversations: [] },
    features: [] as string[],
    conn: "offline",
    pushGrading: false,
  }),
  onHello: () => () => {},
  onHubEvent: () => () => {},
  appSocketReady: () => false,
  send: () => {},
  connect: () => {},
  disconnect: () => {},
  DESKTOP_UNREGISTER_FEATURE: "desktop_unregister",
  setHelloExtras: () => {},
  sayHello: () => {},
}));

vi.mock("./notification-answer", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./notification-answer")>();
  return { ...actual, listenForNotificationClicks: () => () => {} };
});
vi.mock("./router", () => ({ href: () => "/", navigate: () => {}, parse: () => ({ name: "home" }) }));
vi.mock("../ui/atoms", () => ({ toast: () => {} }));

import { confirmationEnabled, setConfirmationEnabled } from "./approval-confirmation";
import { createAttentionRuntime } from "./attention-signals-runtime";
import { NOTE_MESSAGE, planClick } from "./notification-answer";
import { outboundApprovalAllowed, outboundBodyReview, parseOutboundReviewState } from "./outbound-body";
import { quickAnswers } from "./quick-answers";

// ── the closed set and the server oracle (proto/interaction.go:246-438) ──────────────────────────────────────────

const CLOSED_STATES = ["message", "external_operation_complete", "external_operation_incomplete", "opaque_agent_proxy", "unknown"] as const;
const CLOSED: ReadonlySet<string> = new Set(CLOSED_STATES);
const OUTWARD_CHANNELS = ["message_send", "larkx_send", "larkx_send_dm", "larkx_edit", "mail_send", "collab_send", "mcp_outward", "larkcli"];
const OUTWARD_CHANNEL_SET: ReadonlySet<string> = new Set(OUTWARD_CHANNELS);
const NON_MESSAGE_TOOLS: ReadonlySet<string> = new Set([
  "bash", "exec_command", "shell", "computer_state", "computer_run", "browser_run", "browser_fetch_download", "iphone_do",
]);

type OracleState = "" | "message" | "external_operation_complete" | "external_operation_incomplete" | "opaque_agent_proxy" | "unknown";

function hasNonBlank(value: unknown): boolean {
  return typeof value === "string" && value.trim() !== "";
}
function hasGated(ix: Interaction): boolean {
  return ix.gated_command !== undefined && ix.gated_command !== null;
}
function hasPreview(ix: Interaction): boolean {
  return ix.message_preview !== undefined && ix.message_preview !== null;
}
function isChannelTool(tool: string | undefined | null): boolean {
  return typeof tool === "string" && OUTWARD_CHANNEL_SET.has(tool.trim().toLowerCase());
}
function hasWebMessageMetadata(ix: Interaction): boolean {
  return typeof ix.editable_text === "string"
    || (ix.sender_options?.length ?? 0) > 0
    || hasNonBlank(ix.default_sender)
    || hasNonBlank(ix.draft_sha256)
    || (ix.lint_report !== undefined && ix.lint_report !== null);
}
function webOutwardCard(ix: Interaction): boolean {
  return ix.outward_write === true || hasPreview(ix) || hasNonBlank(ix.editable_text) || isChannelTool(ix.tool_name);
}
function exactOwnerProposal(ix: Interaction): boolean {
  return ix.owner_proposal === true
    && typeof ix.editable_text !== "string"
    && (hasNonBlank(ix.approval_batch_id) || (typeof ix.tool_name === "string" && ix.tool_name.trim().toLowerCase() === "propose_external_actions"));
}
function nonMessageOutwardWrite(ix: Interaction): boolean {
  const tool = typeof ix.tool_name === "string" ? ix.tool_name.trim().toLowerCase() : "";
  return !hasGated(ix) && !hasWebMessageMetadata(ix) && tool !== "" && NON_MESSAGE_TOOLS.has(tool);
}

/** Server Go `OutboundReviewState.UnmarshalJSON` + `ParseOutboundReviewState`: absent keeps "", explicit null and any
 *  unrecognized non-empty value become "unknown", known values match exactly. Non-string wire values fail shut to
 *  "unknown" on the web decoder (the Go JSON decoder rejects them). */
function oracleUnmarshal(raw: unknown): OracleState {
  if (raw === undefined) return "";
  if (raw === null) return "unknown";
  if (typeof raw !== "string") return "unknown";
  if (raw === "") return "";
  return CLOSED.has(raw) ? raw as OracleState : "unknown";
}

/** Server Go `Interaction.NormalizeOutboundReviewState` in priority order. */
function oracleNormalize(ix: Interaction): OracleState {
  if ((hasGated(ix) && ix.outward_write === true) || isChannelTool(ix.tool_name) || hasPreview(ix)) return "message";
  const state = oracleUnmarshal(ix.outbound_review_state);
  switch (state) {
    case "message":
    case "external_operation_incomplete":
    case "opaque_agent_proxy":
    case "unknown":
      return state;
    case "external_operation_complete":
      return hasNonBlank(ix.summary) ? "external_operation_complete" : "external_operation_incomplete";
    case "":
      return "";
    default:
      return "unknown";
  }
}

/** Server Go `Interaction.EnforceMessagePreviewReviewFloor`: returns the normalized state and the post-floor
 *  RequiresReview flag. Every non-message committed state forces review; a message state (or outward card without a
 *  declaration) forces it for a truncated preview or blank body without a usable editable draft. */
function oracleFloor(ix: Interaction): { state: OracleState; requiresReview: boolean; messageFloorSet: boolean } {
  const state = oracleNormalize(ix);
  if (state === "external_operation_complete" || state === "external_operation_incomplete" || state === "opaque_agent_proxy" || state === "unknown") {
    return { state, requiresReview: true, messageFloorSet: false };
  }
  const goOutward = ix.outward_write === true || hasPreview(ix) || isChannelTool(ix.tool_name);
  if (state !== "message" && !goOutward) {
    return { state, requiresReview: ix.requires_review === true, messageFloorSet: false };
  }
  const p = ix.message_preview;
  const messageFloorSet = Boolean((p && p.truncated === true)
    || ((!p || !hasNonBlank(p.body)) && (!hasNonBlank(ix.editable_text) || hasGated(ix))));
  return { state, requiresReview: messageFloorSet || ix.requires_review === true, messageFloorSet };
}

type ReviewOutcome =
  | { kind: "null" }
  | { kind: "review"; blocked: boolean; reasonKey: string | null };

const BLOCK_MISSING: ReviewOutcome = { kind: "review", blocked: true, reasonKey: "approval-action.message_preview_missing" };
const BLOCK_TRUNCATED: ReviewOutcome = { kind: "review", blocked: true, reasonKey: "approval-action.message_preview_truncated" };
const ALLOWED_REVIEW: ReviewOutcome = { kind: "review", blocked: false, reasonKey: null };

/** Independent web specification: the server priority rules plus the web message-metadata rule 1 and legacy rule 3. */
function oracleReview(ix: Interaction): ReviewOutcome {
  const preview = ix.message_preview;
  const hasDraft = hasNonBlank(ix.editable_text);
  const wire = oracleUnmarshal(ix.outbound_review_state);
  const declared = wire === "" ? null : wire;
  const messageIndicator = (hasGated(ix) && ix.outward_write === true)
    || isChannelTool(ix.tool_name)
    || hasPreview(ix)
    || hasWebMessageMetadata(ix);
  if (declared !== null) {
    if (!messageIndicator && declared !== "message") {
      if (declared === "external_operation_complete") return hasNonBlank(ix.summary) ? { kind: "null" } : BLOCK_MISSING;
      return BLOCK_MISSING;
    }
    if (!preview && !hasDraft) return BLOCK_MISSING;
  } else if (!preview && !hasDraft) {
    if (!webOutwardCard(ix) || exactOwnerProposal(ix) || nonMessageOutwardWrite(ix)) return { kind: "null" };
    return BLOCK_MISSING;
  }
  const truncated = preview?.truncated === true || hasNonBlank(preview?.truncation_reason);
  if (truncated && !hasDraft) return BLOCK_TRUNCATED;
  const body = hasNonBlank(preview?.body);
  const subject = hasNonBlank(preview?.subject);
  const attachments = (preview?.attachments ?? []).some((name) => hasNonBlank(name));
  if (!truncated && !body && !subject && !attachments && !hasDraft) return BLOCK_MISSING;
  return ALLOWED_REVIEW;
}
function oracleAllowed(ix: Interaction): boolean {
  const outcome = oracleReview(ix);
  return outcome.kind === "null" || !outcome.blocked;
}
function oracleRequiresReview(ix: Interaction): boolean {
  return ix.requires_review === true || ix.card?.requires_review === true;
}
function oracleNeedsFieldValues(ix: Interaction): boolean {
  return ix.kind === "permission" && (
    oracleRequiresReview(ix)
    || (ix.fields?.length ?? 0) > 0
    || (ix.sender_options?.length ?? 0) > 0
    || (ix.lint_report?.hard_blocks?.length ?? 0) > 0
  );
}
function oracleQuickKeys(ix: Interaction): string[] | null {
  // Confirmation is off in this suite, so only the card guards decide; no supervisor holds these cards.
  if (oracleRequiresReview(ix)) return ["deny"];
  if (oracleNeedsFieldValues(ix)) return null;
  if (webOutwardCard(ix) || !oracleAllowed(ix)) return ["deny"];
  return ["allow", "deny"];
}
function oracleNotificationAllowPlan(ix: Interaction): boolean {
  if (oracleRequiresReview(ix)) return false;
  if (oracleNeedsFieldValues(ix)) return false;
  if (webOutwardCard(ix) || !oracleAllowed(ix) || oracleUnmarshal(ix.outbound_review_state) !== "") return false;
  return true;
}
function oracleNotificationDenyPlan(ix: Interaction): boolean {
  return !(oracleNeedsFieldValues(ix) && !oracleRequiresReview(ix));
}
function oracleAttentionReview(ix: Interaction): boolean {
  // Session can approve and the card is not supervisor-held in this domain; a card that is not answerable gets no buttons.
  const answerable = (!oracleNeedsFieldValues(ix) || oracleRequiresReview(ix));
  if (!answerable) return false;
  return oracleRequiresReview(ix) || webOutwardCard(ix) || !oracleAllowed(ix) || oracleUnmarshal(ix.outbound_review_state) !== "";
}

// ── finite input dimensions ──────────────────────────────────────────────────────────────────────────────────────

interface StateCase { id: string; present: boolean; value: unknown }
const STATE_CASES: StateCase[] = [
  { id: "absent", present: false, value: undefined },
  { id: "undefined", present: true, value: undefined },
  { id: "empty", present: true, value: "" },
  { id: "null", present: true, value: null },
  ...CLOSED_STATES.map((value): StateCase => ({ id: `valid:${value}`, present: true, value })),
  { id: "ws-leading-message", present: true, value: " message" },
  { id: "upper-message", present: true, value: "MESSAGE" },
  { id: "trailing-complete", present: true, value: "external_operation_complete " },
  { id: "mixed-case-complete", present: true, value: "External_Operation_Complete" },
  { id: "upper-unknown", present: true, value: "UNKNOWN" },
  { id: "ws-leading-incomplete", present: true, value: " external_operation_incomplete" },
  { id: "unknown-string-channel", present: true, value: "message_send" },
  { id: "unknown-string-vendor", present: true, value: "vendor_future" },
  { id: "unknown-string-tab", present: true, value: "\t" },
  { id: "nonstring-zero", present: true, value: 0 },
  { id: "nonstring-true", present: true, value: true },
  { id: "nonstring-object", present: true, value: {} },
  { id: "nonstring-array", present: true, value: ["message"] },
];

type IndicatorId =
  | "none" | "gated" | "preview_complete" | "preview_blank" | "preview_truncated"
  | "editable_blank" | "editable_draft" | "sender_options" | "default_sender" | "draft_sha256" | "lint_report";

const INDICATOR_OVERRIDES: Record<IndicatorId, Partial<Interaction>> = {
  none: {},
  gated: { gated_command: { risk: "write", references: ["lark"], line_count: 1 } },
  preview_complete: { message_preview: { body: "Ship the release." } },
  preview_blank: { message_preview: { body: "   " } },
  preview_truncated: { message_preview: { body: "prefix", truncated: true, truncation_reason: "preview_cap", original_runes: 900 } },
  editable_blank: { editable_text: "   \n\t" },
  editable_draft: { editable_text: "Complete draft" },
  sender_options: { sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" }] },
  default_sender: { default_sender: "larkcli:bot" },
  draft_sha256: { draft_sha256: "abc123" },
  lint_report: { lint_report: { lang: "en", soft_hints: [{ code: "EN_MSG_FILLER", msg: "Filler phrase" }] } },
};
const INDICATOR_IDS = Object.keys(INDICATOR_OVERRIDES) as IndicatorId[];
const TOOLS = ["monday_create_item", "Bash", "message_send", "propose_external_actions"] as const;

interface SummaryCase { id: string; present: boolean; value: string }
const SUMMARY_CASES: SummaryCase[] = [
  { id: "absent", present: false, value: "" },
  { id: "blank", present: true, value: "  \n\t" },
  { id: "nonblank", present: true, value: "Create item in board 7\nTitle: Ship the release" },
];
type FlagCase = "absent" | false | true;
const FLAGS: FlagCase[] = ["absent", false, true];

interface CardSpec {
  state: StateCase;
  indicator: IndicatorId;
  tool: string;
  summary: SummaryCase;
  requiresReview: FlagCase;
  outwardWrite: FlagCase;
  ownerProposal: boolean;
}

function buildInteraction(spec: CardSpec, id = "p1"): Interaction {
  const ix: Interaction = {
    id, machine_id: "m", session_id: "s", kind: "permission", tool_name: spec.tool,
    ...INDICATOR_OVERRIDES[spec.indicator],
  };
  if (spec.state.present) (ix as unknown as Record<string, unknown>).outbound_review_state = spec.state.value;
  if (spec.summary.present) ix.summary = spec.summary.value;
  if (spec.requiresReview !== "absent") ix.requires_review = spec.requiresReview;
  if (spec.outwardWrite !== "absent") ix.outward_write = spec.outwardWrite;
  if (spec.ownerProposal) {
    ix.owner_proposal = true;
    ix.approval_batch_id = "batch_1";
  }
  return ix;
}

function specLabel(spec: CardSpec): string {
  return `state=${spec.state.id} indicator=${spec.indicator} tool=${spec.tool} summary=${spec.summary.id} requires_review=${String(spec.requiresReview)} outward_write=${String(spec.outwardWrite)} owner_proposal=${spec.ownerProposal}`;
}

// ── attention runtime harness (drives the real notification path through createAttentionRuntime) ────────────────

let runtime: ReturnType<typeof createAttentionRuntime> | undefined;
let drivenCards = 0;
const attentionSignatures = new Map<string, { ix: Interaction; expected: boolean }>();

function attentionSignature(ix: Interaction): string {
  return [
    oracleRequiresReview(ix),
    oracleNeedsFieldValues(ix),
    webOutwardCard(ix),
    oracleAllowed(ix),
    oracleUnmarshal(ix.outbound_review_state) !== "",
  ].join("|");
}
function rememberAttentionCase(ix: Interaction): void {
  const key = attentionSignature(ix);
  if (!attentionSignatures.has(key)) attentionSignatures.set(key, { ix, expected: oracleAttentionReview(ix) });
}
function driveAttentionReview(ix: Interaction): boolean | null {
  if (!runtime) runtime = createAttentionRuntime({ pane: undefined, sessions: [], interactions: [], loaded: true, pushGrading: false });
  const id = `property_card_${++drivenCards}`;
  const row = (state: "working" | "needs_you"): Session => ({
    machine_id: "m", session_id: "s", title: "property", cwd: "/p", state, status: state, last_text: "x",
    capabilities: { approve: true },
  } as Session);
  const card: Interaction = { ...ix, id, machine_id: "m", session_id: "s" };
  posted.length = 0;
  storeInteractions.length = 0;
  runtime.update([row("working")], [], true, false);
  storeInteractions.push(card);
  runtime.update([row("needs_you")], [card], true, false);
  const call = posted.at(-1);
  if (!call) return null;
  if (call.ix === undefined) return false;
  return call.review === true;
}

function checkAttentionSignatures(): void {
  expect(attentionSignatures.size).toBeGreaterThan(0);
  for (const [signature, { ix, expected }] of attentionSignatures) {
    const actual = driveAttentionReview(ix);
    expect(actual, `attention signature ${signature}`).toBe(expected);
  }
}

// ── the per-card equivalence check ───────────────────────────────────────────────────────────────────────────────

interface Stats {
  product: number;
  declaredAllowedComplete: number;
  blankSummaryDowngraded: number;
  rule1BlockedComplete: number;
  declaredFlippedQuickAllow: number;
  declaredBlockedQuickAllow: number;
  declaredBlockedNotificationAllow: number;
  declaredBlockedAttentionAllow: number;
  declaredCards: number;
  legacyNullAllowed: number;
  legacyBlocked: number;
}

function comparePlan(actual: ReturnType<typeof planClick>, expected: boolean, label: string, action: string): void {
  if ((actual !== undefined) !== expected) {
    throw new Error(`${label} (${action}): plan presence ${actual !== undefined}, oracle ${expected}`);
  }
}

function checkCard(ix: Interaction, label: string, stats: Stats): { allowed: boolean } {
  const wire = oracleUnmarshal(ix.outbound_review_state);
  const declared = wire === "" ? null : wire;
  const outcome = oracleReview(ix);
  const expectedAllowed = outcome.kind === "null" || !outcome.blocked;

  // 1. Wire decode matches Go UnmarshalJSON + ParseOutboundReviewState.
  const parsed = parseOutboundReviewState(ix.outbound_review_state);
  const expectedParsed = wire === "" ? null : wire;
  if (parsed !== expectedParsed) throw new Error(`${label}: parseOutboundReviewState=${String(parsed)}, oracle=${String(expectedParsed)}`);

  // 2. outboundBodyReview and outboundApprovalAllowed match the independent oracle.
  const review = outboundBodyReview(ix);
  if (outcome.kind === "null") {
    if (review !== null) throw new Error(`${label}: expected null review (approved non-message), got blocked=${review.blocked}`);
  } else {
    if (review === null) throw new Error(`${label}: expected review blocked=${outcome.blocked}, got null`);
    if (review.blocked !== outcome.blocked || review.reasonKey !== outcome.reasonKey) {
      throw new Error(`${label}: review blocked=${review.blocked} reason=${String(review.reasonKey)}, oracle blocked=${outcome.blocked} reason=${String(outcome.reasonKey)}`);
    }
  }
  if (outboundApprovalAllowed(ix) !== expectedAllowed) {
    throw new Error(`${label}: outboundApprovalAllowed=${outboundApprovalAllowed(ix)}, oracle=${expectedAllowed}`);
  }

  // 3. Server priority invariants (proto.NormalizeOutboundReviewState + proto.EnforceMessagePreviewReviewFloor).
  const floor = oracleFloor(ix);
  if (floor.state !== "" && floor.state !== "message" && floor.requiresReview !== true) {
    throw new Error(`${label}: server floor did not require review for committed state ${floor.state}`);
  }
  const messageIndicator = (hasGated(ix) && ix.outward_write === true)
    || isChannelTool(ix.tool_name)
    || hasPreview(ix)
    || hasWebMessageMetadata(ix);
  if (declared !== null && floor.state === "message" && review === null) {
    throw new Error(`${label}: declared card normalized to message must not take the non-message allow path`);
  }
  if (declared !== null && messageIndicator && review === null) {
    throw new Error(`${label}: Rule 1 message indicator must never allow the null non-message path`);
  }
  if (declared !== null && !messageIndicator && wire === "external_operation_complete" && !hasNonBlank(ix.summary) && expectedAllowed) {
    throw new Error(`${label}: blank summary must downgrade external_operation_complete to fail shut`);
  }
  if (declared !== null && !messageIndicator && wire && wire !== "external_operation_complete" && wire !== "message"
    && (outcome.kind === "null" || !outcome.blocked)) {
    throw new Error(`${label}: declared ${wire} must fail shut without message indicators`);
  }
  if (declared !== null && floor.state === "message" && floor.messageFloorSet && !oracleRequiresReview(ix)) {
    // Within this product domain a gated command never combines with an editable draft, so the server message floor
    // and the web blocked outcome agree.
    if (!review || !review.blocked) throw new Error(`${label}: server message floor set but web review is not blocked`);
  }

  // 4. Branch coverage counters (anti-vacuity).
  stats.product++;
  if (declared === "external_operation_complete" && !messageIndicator && hasNonBlank(ix.summary) && expectedAllowed) stats.declaredAllowedComplete++;
  if (declared !== null && !messageIndicator && wire === "external_operation_complete" && !hasNonBlank(ix.summary)) stats.blankSummaryDowngraded++;
  if (declared === "external_operation_complete" && messageIndicator && review !== null && review.blocked) stats.rule1BlockedComplete++;
  if (declared === null) {
    if (outcome.kind === "null") stats.legacyNullAllowed++;
    if (outcome.kind === "review" && outcome.blocked) stats.legacyBlocked++;
  }

  // 5. quick-answers: a declared state always yields quick Deny only; legacy cards follow the U1-V7 oracle.
  const answers = quickAnswers(ix);
  if (declared !== null) {
    stats.declaredCards++;
    if (!answers || answers.length !== 1 || answers[0]?.key !== "deny" || answers.some((c) => c.body.allow === true)) {
      throw new Error(`${label}: declared card offered quick answers ${answers ? answers.map((c) => c.key).join(",") : "null"}`);
    }
    stats.declaredBlockedQuickAllow++;
    const bare = { ...ix };
    delete bare.outbound_review_state;
    if (oracleQuickKeys(bare)?.includes("allow")) stats.declaredFlippedQuickAllow++;
  } else {
    const got = answers === null ? null : answers.map((c) => c.key);
    const want = oracleQuickKeys(ix);
    if (JSON.stringify(got) !== JSON.stringify(want)) {
      throw new Error(`${label}: quickAnswers=${JSON.stringify(got)}, oracle=${JSON.stringify(want)}`);
    }
  }

  // 6. notification-answer: a declared state always turns notification Allow into opening the full card; quick Deny
  // follows the protocol fields rule, unchanged by the declaration.
  const now = 1_000_000;
  const note = (action: "allow" | "deny") => ({ type: NOTE_MESSAGE, action, ix: ix.id, url: "/s/m/a", until: now + 1_000 });
  const allowPlan = planClick(note("allow"), [ix], now);
  comparePlan(allowPlan, oracleNotificationAllowPlan(ix), label, "notification allow");
  if (declared !== null && allowPlan !== undefined) {
    throw new Error(`${label}: declared card leaked a notification Allow plan`);
  }
  if (declared !== null) stats.declaredBlockedNotificationAllow++;
  const denyPlan = planClick(note("deny"), [ix], now);
  comparePlan(denyPlan, oracleNotificationDenyPlan(ix), label, "notification deny");
  if (declared !== null) {
    const bare = { ...ix };
    delete bare.outbound_review_state;
    const bareDeny = planClick(note("deny"), [bare], now);
    if ((denyPlan !== undefined) !== (bareDeny !== undefined)) {
      throw new Error(`${label}: declaration changed quick Deny availability`);
    }
    if (denyPlan !== undefined && (!("ix" in denyPlan) || denyPlan.allow !== false || denyPlan.body.allow !== false)) {
      throw new Error(`${label}: quick Deny plan is not a deny`);
    }
  }

  // 7. attention-signals-runtime: a declared state never yields a notification Allow first action.
  rememberAttentionCase(ix);
  const attentionAnswerable = !oracleNeedsFieldValues(ix) || oracleRequiresReview(ix);
  if (declared !== null && attentionAnswerable && oracleAttentionReview(ix) !== true) {
    throw new Error(`${label}: declared card is not forced into review by the attention oracle`);
  }
  if (declared !== null) stats.declaredBlockedAttentionAllow++;

  return { allowed: expectedAllowed };
}

// ── tests ───────────────────────────────────────────────────────────────────────────────────────────────────────

beforeAll(() => {
  localStorage.clear();
  setConfirmationEnabled(false);
});
afterAll(() => {
  runtime?.dispose();
  runtime = undefined;
  attentionSignatures.clear();
  setConfirmationEnabled(true);
  localStorage.clear();
});

describe("outbound review state contract: exhaustive Cartesian product against the server oracle", () => {
  it("matches the specification for every state, indicator, tool, summary, review flag, outward flag and owner proposal", () => {
    expect(confirmationEnabled()).toBe(false);
    const stats: Stats = {
      product: 0, declaredAllowedComplete: 0, blankSummaryDowngraded: 0, rule1BlockedComplete: 0,
      declaredFlippedQuickAllow: 0, declaredBlockedQuickAllow: 0, declaredBlockedNotificationAllow: 0,
      declaredBlockedAttentionAllow: 0, declaredCards: 0, legacyNullAllowed: 0, legacyBlocked: 0,
    };
    for (const state of STATE_CASES) {
      for (const indicator of INDICATOR_IDS) {
        for (const tool of TOOLS) {
          for (const summary of SUMMARY_CASES) {
            for (const requiresReview of FLAGS) {
              for (const outwardWrite of FLAGS) {
                for (const ownerProposal of [false, true]) {
                  const spec: CardSpec = { state, indicator, tool, summary, requiresReview, outwardWrite, ownerProposal };
                  checkCard(buildInteraction(spec), specLabel(spec), stats);
                }
              }
            }
          }
        }
      }
    }
    // The finite product is the full planned grid and every branch of the contract was actually exercised.
    expect(stats.product).toBe(STATE_CASES.length * INDICATOR_IDS.length * TOOLS.length * SUMMARY_CASES.length * FLAGS.length * FLAGS.length * 2);
    expect(stats.declaredAllowedComplete).toBeGreaterThan(0);
    expect(stats.blankSummaryDowngraded).toBeGreaterThan(0);
    expect(stats.rule1BlockedComplete).toBeGreaterThan(0);
    expect(stats.declaredFlippedQuickAllow).toBeGreaterThan(0);
    expect(stats.declaredBlockedQuickAllow).toBe(stats.declaredCards);
    expect(stats.declaredBlockedNotificationAllow).toBe(stats.declaredBlockedQuickAllow);
    expect(stats.declaredBlockedAttentionAllow).toBe(stats.declaredBlockedQuickAllow);
    expect(stats.legacyNullAllowed).toBeGreaterThan(0);
    expect(stats.legacyBlocked).toBeGreaterThan(0);
    checkAttentionSignatures();
  });

  it("treats all eight outward message channels as Rule 1 indicators over a declared complete operation", () => {
    for (const tool of OUTWARD_CHANNELS) {
      const ix: Interaction = {
        id: "p1", machine_id: "m", session_id: "s", kind: "permission", tool_name: tool, outward_write: true,
        summary: "Send the update", outbound_review_state: "external_operation_complete",
      };
      const review = outboundBodyReview(ix);
      expect(review?.blocked, tool).toBe(true);
      expect(review?.reasonKey, tool).toBe("approval-action.message_preview_missing");
      expect(outboundApprovalAllowed(ix), tool).toBe(false);
    }
  });
});

// ── seeded migration traces: refresh, downgrade and reissue ──────────────────────────────────────────────────────

function mulberry32(seed: number) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const STRICT_STATES: StateCase[] = [
  { id: "valid:external_operation_incomplete", present: true, value: "external_operation_incomplete" },
  { id: "valid:opaque_agent_proxy", present: true, value: "opaque_agent_proxy" },
  { id: "valid:unknown", present: true, value: "unknown" },
  { id: "unknown-string-vendor", present: true, value: "vendor_future" },
  { id: "null", present: true, value: null },
];

type MigrationOp =
  | { kind: "downgrade_state"; state: StateCase }
  | { kind: "blank_summary" }
  | { kind: "truncate_preview" }
  | { kind: "weaken_preview_or_draft" }
  | { kind: "add_gated" }
  | { kind: "drop_declaration" }
  | { kind: "redeclare"; state: StateCase }
  | { kind: "reissue"; spec: CardSpec }
  | { kind: "restore_complete" }
  | { kind: "upgrade_preview_complete" };

function randomSpec(rng: () => number): CardSpec {
  const pick = <T,>(list: readonly T[]): T => list[Math.floor(rng() * list.length)]!;
  return {
    state: pick(STATE_CASES),
    indicator: pick(INDICATOR_IDS),
    tool: pick(TOOLS),
    summary: pick(SUMMARY_CASES),
    requiresReview: pick(FLAGS),
    outwardWrite: pick(FLAGS),
    ownerProposal: rng() < 0.5,
  };
}

/** Whether an operation can only tighten the card toward denial (fail-closed monotonicity domain). */
function isTightening(op: MigrationOp): boolean {
  return op.kind === "downgrade_state" || op.kind === "blank_summary" || op.kind === "truncate_preview"
    || op.kind === "weaken_preview_or_draft";
}

function applyOp(spec: CardSpec, op: MigrationOp): CardSpec {
  const next: CardSpec = { ...spec };
  switch (op.kind) {
    case "downgrade_state":
      next.state = op.state;
      return next;
    case "blank_summary":
      next.summary = { id: "blank", present: true, value: "  \n\t" };
      return next;
    case "truncate_preview":
      next.indicator = "preview_truncated";
      return next;
    case "weaken_preview_or_draft":
      if (next.indicator === "preview_complete") next.indicator = "preview_blank";
      else if (next.indicator === "editable_draft") next.indicator = "editable_blank";
      return next;
    case "add_gated":
      next.indicator = "gated";
      return next;
    case "drop_declaration":
      next.state = { id: "absent", present: false, value: undefined };
      return next;
    case "redeclare":
      next.state = op.state;
      return next;
    case "reissue":
      return { ...op.spec };
    case "restore_complete":
      next.state = { id: "valid:external_operation_complete", present: true, value: "external_operation_complete" };
      next.summary = { id: "nonblank", present: true, value: "Create item in board 7\nTitle: Ship the release" };
      return next;
    case "upgrade_preview_complete":
      next.indicator = "preview_complete";
      return next;
  }
}

function genMigrationOps(seed: number): MigrationOp[] {
  const rng = mulberry32(seed);
  const pick = <T,>(list: readonly T[]): T => list[Math.floor(rng() * list.length)]!;
  const length = 3 + Math.floor(rng() * 3); // 3..5 refresh/downgrade/reissue steps per trace
  const ops: MigrationOp[] = [];
  for (let i = 0; i < length; i++) {
    const r = rng();
    if (r < 0.14) ops.push({ kind: "downgrade_state", state: pick(STRICT_STATES) });
    else if (r < 0.24) ops.push({ kind: "blank_summary" });
    else if (r < 0.34) ops.push({ kind: "truncate_preview" });
    else if (r < 0.44) ops.push({ kind: "weaken_preview_or_draft" });
    else if (r < 0.52) ops.push({ kind: "add_gated" });
    else if (r < 0.60) ops.push({ kind: "drop_declaration" });
    else if (r < 0.70) ops.push({ kind: "redeclare", state: pick(STATE_CASES) });
    else if (r < 0.84) ops.push({ kind: "reissue", spec: randomSpec(rng) });
    else if (r < 0.92) ops.push({ kind: "restore_complete" });
    else ops.push({ kind: "upgrade_preview_complete" });
  }
  return ops;
}

describe("outbound review state contract: seeded card migration traces", () => {
  it("keeps fail-closed monotonicity, Rule 1 priority, entry-point guards and legacy U1-V7 behavior across 2,600 traces", () => {
    const stats: Stats = {
      product: 0, declaredAllowedComplete: 0, blankSummaryDowngraded: 0, rule1BlockedComplete: 0,
      declaredFlippedQuickAllow: 0, declaredBlockedQuickAllow: 0, declaredBlockedNotificationAllow: 0,
      declaredBlockedAttentionAllow: 0, declaredCards: 0, legacyNullAllowed: 0, legacyBlocked: 0,
    };
    const traces = 2_600;
    let blockedTightened = 0;
    let allowedStayedAllowed = 0;
    let legacySteps = 0;
    let declaredSteps = 0;
    let rule1CompleteSteps = 0;
    const seeds = new Set<number>();
    for (let t = 0; t < traces; t++) {
      const seed = 0x52151 + t * 7919;
      seeds.add(seed);
      let spec = randomSpec(mulberry32(seed));
      let previous = checkCard(buildInteraction(spec), `trace=${t} seed=${seed} step=0`, stats);
      const ops = genMigrationOps(seed ^ 0x9e3779b9);
      for (let s = 0; s < ops.length; s++) {
        const op = ops[s]!;
        spec = applyOp(spec, op);
        const label = `trace=${t} seed=${seed} step=${s + 1} op=${op.kind}`;
        const next = checkCard(buildInteraction(spec), label, stats);
        if (isTightening(op)) {
          if (!previous.allowed && next.allowed) {
            throw new Error(`${label}: fail-closed monotonicity broken (blocked became allowed)`);
          }
          if (!previous.allowed && !next.allowed) blockedTightened++;
          if (previous.allowed && next.allowed) allowedStayedAllowed++;
        }
        const wire = oracleUnmarshal(buildInteraction(spec).outbound_review_state);
        if (wire === "") legacySteps++; else declaredSteps++;
        const ix = buildInteraction(spec);
        if (wire === "external_operation_complete" && ((hasGated(ix) && ix.outward_write === true) || isChannelTool(ix.tool_name)
          || hasPreview(ix) || hasWebMessageMetadata(ix))) rule1CompleteSteps++;
        previous = next;
      }
    }
    expect(seeds.size).toBe(traces);
    expect(stats.product).toBeGreaterThan(traces); // every trace evaluated at least its initial step
    expect(blockedTightened).toBeGreaterThan(0);
    expect(allowedStayedAllowed).toBeGreaterThan(0);
    expect(legacySteps).toBeGreaterThan(0);
    expect(declaredSteps).toBeGreaterThan(0);
    expect(rule1CompleteSteps).toBeGreaterThan(0);
    expect(stats.declaredFlippedQuickAllow).toBeGreaterThan(0);
    expect(stats.declaredAllowedComplete).toBeGreaterThan(0);
    expect(stats.blankSummaryDowngraded).toBeGreaterThan(0);
    expect(stats.legacyNullAllowed).toBeGreaterThan(0);
    checkAttentionSignatures();
  });

  it("keeps declared-state quick and notification guards with confirmation enabled", () => {
    setConfirmationEnabled(true);
    try {
      for (const state of ["external_operation_complete", "external_operation_incomplete", "opaque_agent_proxy", "unknown", "message", null, "vendor_future"] as unknown[]) {
        const ix: Interaction = {
          id: "p_confirm", machine_id: "m", session_id: "s", kind: "permission", tool_name: "monday_create_item",
          summary: "Create item in board 7\nTitle: Ship the release", outbound_review_state: state as Interaction["outbound_review_state"],
        };
        expect(quickAnswers(ix)?.map((c) => c.key)).toEqual(["deny"]);
        expect(planClick({ type: NOTE_MESSAGE, action: "allow", ix: ix.id, url: "/s/m/a", until: 2_000 }, [ix], 1_000)).toBeUndefined();
        const driven = driveAttentionReview(ix);
        expect(driven).toBe(true);
      }
    } finally {
      setConfirmationEnabled(false);
    }
  });
});
