// Delayed-write stop and receipt evidence checks (#52403). Loaded lazily on backoff retries, mode-switch waits,
// compaction waiters, and receipt reconciliation so stop-code tables stay off the first screen.
import { ApiError, credentialOwner, getToken, isWriteBlockedByCompat } from "./api";
import { accountRestrictedError, errorObjectHasAccountRestriction, parseRetryAPIError, safeguardsError, unrecoverableError } from "./api-errors";
import { conversationDeleted } from "./conversation-deleted";
import { sameMessage } from "./echo";
import { activityOf } from "./format";
import { currentSendScope, unknownWriteError, type beginMessageSend } from "./message-send";
import { acceptOutgoing, forgetOutgoing } from "./outbox";
import { getSession } from "./store";
import type { Session } from "./types";

export type DelayedWriteVerdict = "ok" | "retired" | "settled" | "queued" | "stopped";

export interface FlightRecord {
  mid: string;
  sid: string;
  id: string;
  text?: string;
  tied?: boolean;
  withdrawn?: boolean;
  queuedAccepted?: boolean;
  receipt?: string;
  stopped?: boolean;
  settled?: boolean;
  queued: string[];
  work?: string;
  baseline?: Session;
}

export interface WriteEvidenceSnapshot {
  flight: FlightRecord;
  alive: boolean;
  obsDone: boolean;
  end(): void;
}

const SESSION_STOP_CODES = new Set([
  "safeguards_refusal",
  "safeguards",
  "account_hold",
  "account_restricted",
  "compaction_sealed",
  "runtime_retry_stopped",
  "model_fallback_unavailable",
  "foreground_unconfirmed",
  "not_logged_in",
  "auth_failed",
  "model_route",
  "images_too_large",
  "media_budget_exceeded",
  "context_too_long",
  "context_stalled",
]);

const SESSION_STOP_KINDS = new Set([
  "stopped",
  "user_stopped",
  "unrecoverable",
  "model_refusal",
  "usage_limit",
  "user",
]);

function matchSession(mid: string, sid: string, row: Session | undefined): Session | undefined {
  if (!row) return undefined;
  if ((row.machine_id && row.machine_id !== mid) || (row.session_id && row.session_id !== sid)) return undefined;
  return row;
}

/** Whether a session row currently carries a terminal/policy/completed-work stop that forbids automatic resubmission. */
export function sessionHasStop(row: Session | undefined): boolean {
  if (!row) return false;
  if (row.deleted || row.updates_paused || row.turn_error_after_work || row.bot?.blocked) return true;
  const code = row.turn_error_code?.trim().toLowerCase();
  if (code && (SESSION_STOP_CODES.has(code) || errorObjectHasAccountRestriction({ code }))) return true;
  const kind = row.turn_error_kind?.trim().toLowerCase();
  if (kind && SESSION_STOP_KINDS.has(kind)) return true;
  if (row.turn_error && (safeguardsError(row.turn_error) || accountRestrictedError(row.turn_error)
    || unrecoverableError(row.turn_error) || parseRetryAPIError(row.turn_error)?.transient === false)) {
    return true;
  }
  if (row.model_fallback?.recovery_exhausted || row.model_fallback?.category === "safeguards_refusal") return true;
  return false;
}

/** Whether `row` shows a stop or newly-completed work compared to `base` that must halt a delayed write. */
export function sessionStopsDelayedWrite(
  row: Session | undefined,
  base: Session | undefined,
  opts?: { allowCompletedTurn?: boolean },
): boolean {
  if (!row) return Boolean(base);
  if (sessionHasStop(row)) return true;
  if (row.failure_reason && row.failure_reason !== base?.failure_reason) return true;
  if (row.turn_error_code && row.turn_error_code !== base?.turn_error_code) return true;
  if (row.turn_error_kind && row.turn_error_kind !== base?.turn_error_kind) return true;
  if (row.turn_error && row.turn_error !== base?.turn_error) return true;
  if (row.model_fallback && !base?.model_fallback) return true;
  const state = activityOf(row);
  if (base && activityOf(base) !== "offline" && state === "offline") return true;
  if ((row.status === "interrupted" || row.status === "stopped") && row.status !== base?.status) return true;
  if (!opts?.allowCompletedTurn) {
    if (row.work?.phase === "done" && (base?.work?.phase !== "done" || (Boolean(row.work.turn_at) && row.work.turn_at !== base?.work?.turn_at))) return true;
    if (row.work?.just_finished && !base?.work?.just_finished) return true;
  }
  return false;
}

/** Rechecks originating owner, manager generation, session, receipt, and stop state immediately before a delayed write. */
export function evaluateDelayedWrite(
  evidence: WriteEvidenceSnapshot,
  session: Session | undefined,
  opts: { allowCompletedTurn: boolean },
): DelayedWriteVerdict {
  if (!evidence.alive) return "retired";
  const f = evidence.flight;
  if (conversationDeleted(f.mid, f.sid)) return "stopped";
  const row = matchSession(f.mid, f.sid, session);
  const base = matchSession(f.mid, f.sid, f.baseline);
  const withdrawnByRow = Boolean(row?.withdrawn_queued_ids?.some((wid) => wid.trim().toLowerCase() === f.id.toLowerCase()));
  if (f.tied || f.withdrawn || evidence.obsDone || withdrawnByRow) {
    if (withdrawnByRow) {
      f.withdrawn = f.tied = f.stopped = f.settled = true;
      evidence.end();
    }
    return "settled";
  }
  const baseQueued = f.queued;
  const queuedGrew = Boolean(row && f.text
    && (row.queued ?? []).filter((q) => sameMessage(q, f.text!)).length > baseQueued.filter((q) => sameMessage(q, f.text!)).length);
  if (f.queuedAccepted || queuedGrew) {
    f.queuedAccepted = true;
    return "queued";
  }
  if (f.receipt || f.stopped) return "stopped";
  const baseState = base ? activityOf(base) : undefined;
  if (!opts.allowCompletedTurn && row && baseState !== "working") {
    const state = activityOf(row);
    const fresh = row.state_since !== base?.state_since || state !== baseState;
    if (fresh && (state === "working" || state === "needs_you" || state === "unread")) return "stopped";
  }
  if (sessionStopsDelayedWrite(row, base, { allowCompletedTurn: opts.allowCompletedTurn })) return "stopped";
  return "ok";
}

/** Converts a delayed-write recheck into the `untilDelivered` `beforeRetry` return value (`undefined` = retry). */
export function retryGuardResult(
  evidence: WriteEvidenceSnapshot,
  session: Session | undefined,
  lastError: unknown,
  entryOk = true,
): unknown {
  if (isWriteBlockedByCompat() || !entryOk) return unknownWriteError(lastError);
  const verdict = evaluateDelayedWrite(evidence, session, { allowCompletedTurn: false });
  if (verdict === "ok") return undefined;
  if (verdict === "retired" || verdict === "settled" || verdict === "queued") {
    return new DOMException(`Stopped retry (${verdict})`, "AbortError");
  }
  return unknownWriteError(lastError);
}

/** Polls until a session's queued ultracode change finishes, stopping early on owner/manager/session/stop changes. */
export function waitUltracodeQueue(
  mid: string,
  sid: string,
  originScope: string,
  originToken: string,
  initial: Session | undefined,
  start: number,
  { minMs = 1500, maxMs = 30 * 60_000, every = 1000 }: { minMs?: number; maxMs?: number; every?: number } = {},
): Promise<boolean> {
  const baseline = initial ? { ...initial, queued: initial.queued ? [...initial.queued] : undefined, work: initial.work ? { ...initial.work } : undefined } : undefined;
  return new Promise((resolve) => {
    const tick = setInterval(() => {
      const s = getSession(mid, sid);
      const waited = Date.now() - start;
      const retired = currentSendScope() !== originScope || getToken() !== originToken || isWriteBlockedByCompat()
        || conversationDeleted(mid, sid);
      const done = !s || retired || waited >= maxMs || sessionStopsDelayedWrite(s, baseline, { allowCompletedTurn: true })
        ? false
        : waited >= minMs && !s.ultracode_pending ? true : undefined;
      if (done === undefined) return;
      clearInterval(tick);
      resolve(done);
    }, every);
  });
}

export type UltracodeResumeDecision =
  | { action: "settled" | "queued" | "ignore" | "resend" }
  | { action: "fail"; error: ApiError };

/** Decides what `ChatView` should do once an `ultracode_pending` wait resolves. */
export function decideUltracodeResume(args: {
  through: boolean;
  verdict: DelayedWriteVerdict;
  stillMounted: boolean;
  sameOwner: boolean;
  latest: Session | undefined;
  canSendOrResume: boolean;
  held: ApiError;
  hasReceipt: boolean;
}): UltracodeResumeDecision {
  if (args.verdict === "settled") return { action: "settled" };
  if (args.verdict === "queued") return { action: "queued" };
  if (!args.sameOwner) return { action: "ignore" };
  const blocked = !args.through || !args.stillMounted || args.verdict !== "ok" || isWriteBlockedByCompat()
    || Boolean(args.latest?.ultracode_pending) || Boolean(args.latest && !args.canSendOrResume);
  if (!blocked) return { action: "resend" };
  const error = args.through
    ? new ApiError(args.held.status, args.held.message, {
        ...args.held.body,
        retryable: false,
        ...(args.hasReceipt ? { delivered: "unknown" } : {}),
      })
    : args.held;
  return { action: "fail", error };
}

/** Executes the post-wait ultracode decision and state updates for `ChatView`. */
export function finishUltracodeWait(
  through: boolean,
  mid: string,
  sid: string,
  id: string,
  key: string,
  held: ApiError,
  flight: ReturnType<typeof beginMessageSend>,
  stillMounted: () => boolean,
  canSendOrResume: (s: Session) => boolean,
  onQueued: () => void,
  onDropPending: () => void,
  onResend: () => void,
  onFail: (error: ApiError) => void,
): void {
  const latest = getSession(mid, sid);
  const verdict = evaluateDelayedWrite(flight.snapshot(), latest, { allowCompletedTurn: true });
  const mounted = stillMounted();
  const decision = decideUltracodeResume({
    through,
    verdict,
    stillMounted: mounted,
    sameOwner: flight.request.tokenOwner === credentialOwner(),
    latest,
    canSendOrResume: Boolean(latest && canSendOrResume(latest)),
    held,
    hasReceipt: flight.hasReceipt(),
  });
  if (decision.action === "queued") {
    acceptOutgoing(key, id, Date.now(), { queued: true });
    if (mounted) onQueued();
    return;
  }
  if (mounted) onDropPending();
  if (decision.action === "settled" || decision.action === "resend") forgetOutgoing(key, id);
  if (decision.action === "resend") onResend();
  else if (decision.action === "fail") onFail(decision.error);
}
