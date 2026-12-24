// What the hub's receipt of a sent message (GET /api/v1/ops/{id}) means for its bubble, and which messages the hub took
// after it. Loaded when a message waits on its receipt, to stay off the first screen; without it the bubble just stays.
import { t } from "../i18n";
import { api, ApiError, credentialOwner, sessionPath } from "./api";
import type { Seen } from "./echo";
import { isUUID } from "./format";
import { clearFailure, CLOCK_SLACK_MS, failureDetails, inDoubtReason, isFastSettleCommand, outboxKey, type ClientOperation, type OutboxCheck, type OutboxEntry } from "./outbox";
import { timeNs, timeOrNaN } from "./times";
import { isKept, type KeptReply } from "./undelivered";

// The hub retains client operations for 30 days. Give recent sends room for clock skew.
const MISSING_OP_RETRY_MS = 24 * 60 * 60 * 1000;

/** Whether the model read the message, as the hub's receipt says: the one place that knows the field. A hub that does
 *  not say, or a computer that cannot tell, leaves it unconfirmed. */
const modelInput = (op: ClientOperation): "read" | "cancelled" | "unconfirmed" =>
  op.model_input === "read" || op.model_input === "cancelled" ? op.model_input : "unconfirmed";

function messageOperation(op: ClientOperation, mid: string, sid: string, id: string): boolean {
  // Go stores r.URL.Path, already decoded once. Compare the raw ids directly: decoding the receipt again would turn a
  // literal "%2F" in an id into a slash. Also accept the previously encoded form for compatibility.
  const decoded = `/api/v1/sessions/${mid}/${sid}/messages`, encoded = `/api/v1${sessionPath(mid, sid)}/messages`;
  return typeof op?.id === "string" && op.id.toLowerCase() === id.toLowerCase() && op.kind === "message" &&
    (op.target?.path === decoded || op.target?.path === encoded);
}

/** The saved HTTP outcome, when the hub recorded one. A recovered operation may have no result. */
function operationOutcome(op: ClientOperation): ApiError | undefined {
  const saved = op.result;
  if (!saved?.body || typeof saved.status !== "number") return;
  try {
    const bytes = Uint8Array.from(atob(saved.body), (c) => c.charCodeAt(0));
    const body = JSON.parse(new TextDecoder().decode(bytes)) as Record<string, unknown>;
    const message = typeof body.error === "string" && body.error ? body.error : `HTTP ${saved.status}`;
    return new ApiError(saved.status, message, body);
  } catch {
    // Missing or unreadable results have only the operation's state.
  }
}

interface Verdict {
  result: OutboxCheck;
  patch?: Partial<OutboxEntry>;
  /** The model read it: the bubble goes. */
  gone?: true;
}

/** What a receipt settles; undefined when it settles nothing. `missing`: the hub says it has no such operation. */
export function judge(op: ClientOperation | undefined, missing: boolean, entry: OutboxEntry, mid: string, sid: string): Verdict | undefined {
  const settled = { clearable: undefined, checkFailed: undefined, unconfirmedEcho: undefined };
  const receipt = op && messageOperation(op, mid, sid, entry.id) ? op : undefined;
  const outcome = receipt && operationOutcome(receipt);
  const delivered = receipt?.state === "failed" || receipt?.state === "unknown" ? outcome?.body.delivered : undefined;
  if (receipt && (receipt.state === "done" || delivered === "yes")) {
    // "later": the hub keeps it to send by itself, which is no delivery yet. A command never reaches the model.
    if (isKept(outcome?.body as KeptReply | undefined) || isFastSettleCommand(entry)) {
      return { result: "applied", patch: { ...clearFailure, ...settled, state: "sent", newId: undefined, inDoubt: undefined,
        acceptedAt: entry.state === "sent" ? entry.acceptedAt : Date.now() } };
    }
    const read = modelInput(receipt);
    if (read === "read") return { result: "applied", gone: true };
    const cancelled = read === "cancelled" ? true : undefined;
    if (entry.delivered && entry.cancelled === cancelled) return { result: "unread" };
    return { result: "unread", patch: { ...clearFailure, ...settled, state: "failed", inDoubt: true, unconfirmedEcho: true, checkFailed: cancelled ? undefined : true, newId: false,
      delivered: true, cancelled, takenAt: receipt.created_at, error: t(cancelled ? "lib-outbox.cancelled" : "lib-outbox.delivered_unread") } };
  }
  if (entry.state === "sent") return undefined;
  if (receipt?.state === "failed" || delivered === "none") {
    const failure = outcome ? failureDetails(outcome) : { ...clearFailure, error: t("lib-outbox.delivery_failed") };
    return { result: "not_applied", patch: { ...failure, inDoubt: false, newId: true, checkFailed: undefined, unconfirmedEcho: undefined } };
  }
  const age = Date.now() - entry.at;
  if (missing && isUUID(entry.id) && age >= 0 && age < MISSING_OP_RETRY_MS && !entry.lostImages && !inDoubtReason(entry.code, entry.relay)) {
    // The hub claims UUID operations before sending. Reuse the ID so that a concurrent original send still wins once.
    return { result: "not_applied", patch: { ...clearFailure, error: t("lib-outbox.delivery_not_recorded"), inDoubt: false, newId: false, checkFailed: undefined, unconfirmedEcho: undefined } };
  }
  return undefined;
}

/** One read per id: a receipt's time never changes. */
const taken = new Map<string, Promise<string | undefined>>();

function takenAt(mid: string, sid: string, id: string): Promise<string | undefined> {
  const key = `${credentialOwner()}/${outboxKey(mid, sid)}/${id}`;
  let read = taken.get(key);
  if (!read) {
    if (taken.size >= 200) taken.delete(taken.keys().next().value!);
    taken.set(key, read = api<ClientOperation>(`/ops/${encodeURIComponent(id)}`)
      .then((op) => messageOperation(op, mid, sid, id) ? op.created_at : undefined)
      .catch((err: unknown) => {
        if (!(err instanceof ApiError && err.status === 404)) taken.delete(key); // no answer now: ask again later
        return undefined;
      }));
  }
  return read;
}

/** The client_msg_ids, among the messages sent within the clocks' slack of `e`, that the hub took after it; undefined
 *  when none is that near. At most eight are asked about. */
export async function takenAfter(mid: string, sid: string, e: Pick<OutboxEntry, "id" | "at" | "takenAt">, users: Seen[]): Promise<string[] | undefined> {
  const near = [...new Set(users.flatMap((u) => u.client_msg_id && u.client_msg_id !== e.id && isUUID(u.client_msg_id)
    && Math.abs(timeOrNaN(u.ts) - e.at) <= CLOCK_SLACK_MS ? [u.client_msg_id] : []))].slice(-8);
  if (!near.length) return undefined;
  const times = await Promise.all(near.map((id) => takenAt(mid, sid, id)));
  const mine = timeNs(e.takenAt);
  return near.filter((_, i) => {
    const other = timeNs(times[i]);
    return mine !== null && other !== null && other > mine;
  });
}
