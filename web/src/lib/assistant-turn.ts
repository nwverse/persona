// Interactive sends load this on demand. A 202 is a durable receipt. Poll it
// without posting a second turn while the runtime starts or delivery settles.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, ApiError, credentialOwner, getToken, isTransient } from "./api";
import { errorObjectHasTerminalStop } from "./api-errors";
import { START_OPS_FEATURE, type StartRetry } from "./assistant-start";
import { uuid } from "./format";
import { apiOp, untilDelivered } from "./ops";
import { navigate } from "./router";
import { getState } from "./store";
import { isPreHandlerRouteAbsent } from "./task-twin";
import type { Session } from "./types";

type TurnReceipt = {
  operation_id?: string;
  state?: "queued" | "running" | "recording" | "done" | "failed" | "unknown" | "pending";
  session?: Session;
  launcher_note?: string;
  error?: Record<string, unknown>;
};

type Started = { session: Session; launcher_note?: string };

function receiptMessage(error: Record<string, unknown> | undefined, fallback: string): string {
  for (const value of [error?.user_message, error?.error, error?.detail]) {
    if (typeof value === "string" && value.trim()) return value.trim();
  }
  if (error?.code === "node_unreachable") {
    return t(error.delivered === "none" || error.operation_state === "failed" ? "lib-api.computer_offline" : "lib-api.computer_dropped");
  }
  return fallback;
}

function uncertain(receiptError?: Record<string, unknown>, post?: ApiError): ApiError {
  const body: Record<string, unknown> = { ...receiptError, code: "assistant_in_doubt", delivered: "unknown" };
  if (receiptError?.code === "node_unreachable" && !body.action) body.action = "wake_computer";
  const message = receiptMessage(receiptError, t("lib-api.turn_outcome_uncertain"));
  // Keep the admission response for diagnostics when the receipt cannot settle it.
  if (post) return new ApiError(post.status, message, body, false, post.requestId, post.requestPath, post.retryAfter, true);
  return new ApiError(502, message, body);
}

function scopedTurnRequest(headers?: HeadersInit) {
  const token = getToken(), tokenOwner = credentialOwner();
  const current = () => getToken() === token && credentialOwner() === tokenOwner;
  const check = () => { if (!current()) throw new DOMException("Retired conversation request", "AbortError"); };
  const init = { headers, token, tokenOwner, isAuthContextCurrent: current, skipManagerSelection: true };
  const read = async (id: string) => {
    check();
    const receipt = await api<TurnReceipt>(`/assistant/turns/${id}`, init);
    check();
    if (receipt?.operation_id !== id) throw uncertain();
    return receipt;
  };
  const recover = (id: string, failure: ApiError) => untilDelivered(() => read(id)).catch(() => {
    check();
    throw failure;
  });
  return { init, read, recover, check };
}

async function waitForAssistantTurn(first: TurnReceipt, id: string, request: ReturnType<typeof scopedTurnRequest>): Promise<Started> {
  let receipt = first;
  const deadline = Date.now() + 4 * 60_000;
  for (;;) {
    request.check();
    if (receipt.state === "failed") {
      const error: Record<string, unknown> = {
        ...(receipt.error?.code === "node_unreachable" ? { delivered: "none" } : {}),
        ...receipt.error,
        operation_state: "failed",
      };
      throw new ApiError(409, receiptMessage(error, t("lib-api.turn_failed")), error);
    }
    if (receipt.session && receipt.state !== "unknown") {
      showLauncherNote(`${receipt.session.machine_id}/${receipt.session.session_id}`, receipt.launcher_note);
      return receipt as Started;
    }
    if (receipt.state === "unknown" && receipt.operation_id) throw uncertain(receipt.error);
    if (!id || Date.now() >= deadline) throw uncertain();
    await new Promise((resolve) => setTimeout(resolve, 600));
    try {
      receipt = await request.read(id);
    } catch (e) {
      request.check();
      if (e instanceof ApiError && e.code === "assistant_in_doubt") throw e;
      if (!isTransient(e) && !(e instanceof ApiError && [502, 503, 504].includes(e.status))) throw uncertain();
    }
  }
}

export async function startConversation(json: unknown, headers?: HeadersInit, opId?: string, retry?: StartRetry): Promise<Started> {
  if (!retry || !opId) return requestStart(json, headers, opId);
  const signature = JSON.stringify([[...new Headers(headers)], json]);
  const id = retry.current?.signature === signature ? retry.current.id : opId;
  try {
    const started = await requestStart(json, headers, id);
    retry.current = null;
    return started;
  } catch (e) {
    if (isTransient(e) || (e instanceof ApiError && e.code === "assistant_in_doubt")) {
      retry.current = { signature, id };
    } else if (e instanceof ApiError && e.body.operation_state === "failed") {
      retry.current = { signature, id: uuid() }; // the manager confirmed it sent nothing
    } else {
      retry.current = null;
    }
    throw e;
  }
}

async function requestStart(json: unknown, headers?: HeadersInit, opId?: string): Promise<Started> {
  const request = scopedTurnRequest(headers);
  const receipts = getState().features.includes(START_OPS_FEATURE);
  const path = "/assistant/conversations";
  const query = receipts && opId ? { defer_start: opId } : undefined;
  const init = { ...request.init, method: "POST", json, skipManagerSelection: Boolean(query) };
  let first: TurnReceipt;
  try {
    first = receipts ? await apiOp<TurnReceipt>(path, { ...init, opId, query }) : await api<TurnReceipt>(path, init);
  } catch (e) {
    if (!(e instanceof ApiError)) throw e;
    const failure = e.bodyReadFailed && e.body.delivered === "unknown" ? uncertain({ operation_id: opId ?? e.body.operation_id }, e) : e;
    if (!query || failure.code !== "assistant_in_doubt") throw failure;
    // The hub can lose its POST reply after the manager committed admission.
    first = await request.recover(query.defer_start, failure);
  }
  return waitForAssistantTurn(first, opId ?? "", request);
}

const notesShown = new Set<string>();

export function showLauncherNote(conversation: string, note?: string) {
  if (!note || notesShown.has(`${conversation}\n${note}`)) return;
  notesShown.add(`${conversation}\n${note}`);
  toast(note, "info", { label: t("lib-readiness.action_main_chat_model"), run: () => navigate("/settings?tab=models#settings-model-config") });
}

export function isInboxHandoffRouteAbsent(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 404 || error.status === 405)
    && !error.bodyReadFailed && isPreHandlerRouteAbsent(error)
    && error.body.delivered === undefined && !errorObjectHasTerminalStop(error.body);
}

/** Older managers have no queue endpoint. Its 404/405 is the only fallback
 *  because a response lost after admission may already represent a real turn. */
export async function enqueueInboxTurn(path: string, input: unknown, id: string, headers?: HeadersInit, accepted?: () => void, uncertainBefore = false): Promise<Started | undefined> {
  const request = scopedTurnRequest(headers);
  let first: TurnReceipt;
  let mayBeAccepted = uncertainBefore;
  try {
    first = await untilDelivered(async () => {
      try {
        request.check();
        return await api<TurnReceipt>(path, { ...request.init, method: "POST", json: input });
      } catch (e) {
        mayBeAccepted ||= isTransient(e) || (e instanceof ApiError && e.code === "assistant_in_doubt");
        throw e;
      }
    });
  } catch (e) {
    const lost = e instanceof ApiError && e.bodyReadFailed && (e.body.delivered === "unknown" || e.status === 404 || e.status === 405 || e.status === 409);
    if (!mayBeAccepted && !lost) {
      if (isInboxHandoffRouteAbsent(e)) return undefined;
      throw e;
    }
    first = await request.recover(id, lost ? uncertain({ operation_id: id }, e) : uncertain());
  }
  request.check();
  if (first?.operation_id !== id) throw uncertain();
  if (first.state !== "failed" && first.state !== "unknown") accepted?.();
  return waitForAssistantTurn(first, id, request);
}
