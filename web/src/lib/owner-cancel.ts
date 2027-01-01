// Direct cancellation or deletion of a received investigation follow-up requires a server-verified
// owner decision. Reuse the latest active owner card answer when one is in force, or mint a
// scope-bound cardless owner_cancel_intent decision after explicit confirmation on a full device.
import { t } from "../i18n";
import { askConfirm } from "../ui/confirm";
import { api, ApiError, credentialOwner, enc } from "./api";
import { invalidateDomainDetailCache } from "./domain-detail-cache";
import { taskOwnerHeaders } from "./task-twin";
import type { TodoDecision } from "./todos";

type FollowUp = { id: string; title: string; manager?: string; state_revision?: number };
type DecisionRecord = TodoDecision & { ask_id?: string };
type MintedIntent = { decision?: { id?: string }; expected_owner_decision_id?: string };
type OwnerDecisionSnapshot = {
  latestOwnerId?: string;
  latestActiveOwnerId?: string;
  latestOwnerSuperseded: boolean;
  latestOwnerReusableCard: boolean;
};

const OWNER_CANCEL_INTENT_PREFIX = "owner-cancel-intent:";
const OWNER_CANCEL_SCOPE_MARKER = ":scope:";
// i18n-ignore: exact legacy server 400 error text on hubs predating #49243
const LEGACY_MISSING_MANUAL_TEXT = "question and choice cannot be empty";

const isOwnerSource = (source: string) => source === "card" || source === "manual" || source === "thread";

function collectSuperseded(decisions: readonly DecisionRecord[], todoId: string): Set<string> {
  const superseded = new Set<string>();
  for (const d of decisions) {
    if (d.todo_id !== todoId) continue;
    if (d.superseded_by) superseded.add(d.id);
    if (d.supersedes_id) superseded.add(d.supersedes_id);
  }
  return superseded;
}

function isReusableCard(d: DecisionRecord | undefined, todoId: string, superseded: ReadonlySet<string>): d is DecisionRecord {
  return Boolean(
    d &&
    d.source === "card" &&
    d.todo_id === todoId &&
    d.id &&
    !d.superseded_by &&
    !superseded.has(d.id) &&
    d.ask_id &&
    d.source_message &&
    d.choice.trim(),
  );
}

function isOwnerCancelIntent(d: DecisionRecord | undefined, todoId: string, superseded: ReadonlySet<string>): d is DecisionRecord {
  return Boolean(
    d &&
    d.todo_id === todoId &&
    d.id &&
    !d.superseded_by &&
    !superseded.has(d.id) &&
    d.source === "manual" &&
    !d.source_machine &&
    !d.source_session &&
    !d.ask_id &&
    d.source_message.startsWith(`${OWNER_CANCEL_INTENT_PREFIX}${d.id}${OWNER_CANCEL_SCOPE_MARKER}`),
  );
}

function ownerDecisionSnapshot(decisions: readonly DecisionRecord[], todoId: string): OwnerDecisionSnapshot {
  const superseded = collectSuperseded(decisions, todoId);
  const latestOwner = decisions.findLast((d) => isOwnerSource(d.source));
  const latestActiveOwner = decisions.findLast((d) => d.todo_id === todoId && !superseded.has(d.id) && isOwnerSource(d.source));
  return {
    latestOwnerId: latestOwner?.id,
    latestActiveOwnerId: latestActiveOwner?.id,
    latestOwnerSuperseded: Boolean(latestOwner && (latestOwner.superseded_by || superseded.has(latestOwner.id))),
    latestOwnerReusableCard: isReusableCard(latestOwner, todoId, superseded),
  };
}

function sameOwnerDecisionSnapshot(a: OwnerDecisionSnapshot, b: OwnerDecisionSnapshot): boolean {
  return (
    a.latestOwnerId === b.latestOwnerId &&
    a.latestActiveOwnerId === b.latestActiveOwnerId &&
    a.latestOwnerSuperseded === b.latestOwnerSuperseded &&
    a.latestOwnerReusableCard === b.latestOwnerReusableCard
  );
}

function isStateConflict(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409 && err.code === "state_conflict";
}

function isLegacyNoIntentSupport(err: unknown): boolean {
  return err instanceof ApiError && err.status === 400 && (err.body.error ?? err.message) === LEGACY_MISSING_MANUAL_TEXT;
}

// Stops before writing anything when the owner's decision changed while the dialog was open. This read is only an early
// exit: mintOwnerCancelIntent names the same decision, and the server compares it under the lock every writer takes.
async function verifyOwnerDecisionUnchanged(
  path: string,
  headers: Record<string, string> | undefined,
  todoId: string,
  owner: string,
  expected: OwnerDecisionSnapshot,
  conflictError?: unknown,
): Promise<boolean> {
  const { decisions = [] } = await api<{ decisions?: DecisionRecord[] }>(`${path}/decisions?all=1`, { headers });
  if (owner !== credentialOwner()) return false;
  if (!sameOwnerDecisionSnapshot(expected, ownerDecisionSnapshot(decisions, todoId))) {
    throw conflictError ?? new ApiError(409, t("assistant-taskpanel.close_guard_investigation_handoff"), { code: "state_conflict" });
  }
  return true;
}

async function mintOwnerCancelIntent(
  path: string,
  headers: Record<string, string> | undefined,
  expectedVersion: number | undefined,
  owner: string,
  expectedOwnerDecisionId: string,
  supersedesId?: string,
): Promise<string | undefined> {
  const request = (supersede?: string) =>
    api<MintedIntent>(`${path}/decisions`, {
      method: "POST",
      headers,
      json: {
        owner_cancel_intent: true,
        expected_version: expectedVersion,
        expected_owner_decision_id: expectedOwnerDecisionId,
        ...(supersede ? { supersedes_id: supersede } : {}),
      },
    });
  let res: MintedIntent;
  try {
    res = await request();
  } catch (err) {
    if (supersedesId && isStateConflict(err)) {
      if (owner !== credentialOwner()) return undefined;
      res = await request(supersedesId);
    } else {
      throw err;
    }
  }
  if (owner !== credentialOwner()) return undefined;
  const decisionId = res?.decision?.id?.trim();
  // A hub that predates expected_owner_decision_id ignores it and does not echo it: never cancel on an unchecked intent.
  if (!decisionId || res.expected_owner_decision_id !== expectedOwnerDecisionId) {
    throw new Error(t("assistant-taskpanel.close_guard_investigation_handoff"));
  }
  return decisionId;
}

export async function cancelFollowUp(task: FollowUp, method: "POST" | "PATCH" | "DELETE", manager = task.manager): Promise<boolean> {
  const owner = credentialOwner();
  const id = enc(task.id);
  const headers = taskOwnerHeaders(id, manager);
  const path = `/tasks/${id}`;
  const expectedVersion = typeof task.state_revision === "number" && Number.isInteger(task.state_revision) && task.state_revision >= 0
    ? task.state_revision
    : undefined;
  const { decisions = [] } = await api<{ decisions?: DecisionRecord[] }>(`${path}/decisions?all=1`, { headers });
  if (owner !== credentialOwner()) return false;

  const initialSnapshot = ownerDecisionSnapshot(decisions, task.id);
  const superseded = collectSuperseded(decisions, task.id);
  const latestOwner = decisions.findLast((d) => isOwnerSource(d.source));
  const card = isReusableCard(latestOwner, task.id, superseded) ? latestOwner : undefined;
  const latestActiveOwner = decisions.findLast((d) => d.todo_id === task.id && !superseded.has(d.id) && isOwnerSource(d.source));
  const activeIntentId = !card && isOwnerCancelIntent(latestActiveOwner, task.id, superseded) ? latestActiveOwner.id : undefined;

  const confirmDirect = () =>
    askConfirm({
      title: t("tasks-core.cancel_follow_up_title", { title: task.title }),
      message: t(method === "DELETE" ? "tasks-core.delete_follow_up_direct_effect" : "tasks-core.cancel_follow_up_direct_effect"),
      confirmLabel: t(method === "DELETE" ? "tasks-core.action_delete" : "tasks-core.cancel_follow_up"),
      destructive: true,
    });

  const confirmed = card
    ? await askConfirm({
        title: t("tasks-core.cancel_follow_up_title", { title: task.title }),
        message: t("tasks-core.cancel_follow_up_effect", { question: card.question, choice: card.choice }),
        confirmLabel: t(method === "DELETE" ? "tasks-core.action_delete" : "tasks-core.cancel_follow_up"),
        destructive: true,
      })
    : await confirmDirect();
  if (!confirmed || owner !== credentialOwner()) return false;

  const writeCancel = (decisionId: string) =>
    api(method === "POST" ? `${path}/cancel` : path, {
      method,
      headers,
      json: {
        ...(method === "PATCH" ? { done: true } : {}),
        owner_cancel_decision_id: decisionId,
        expected_version: expectedVersion,
      },
    });

  if (card) {
    try {
      await writeCancel(card.id);
    } catch (err) {
      if (!isStateConflict(err)) throw err;
      if (owner !== credentialOwner()) return false;
      // Re-fetch decisions before considering a cardless fallback: a concurrent decision on
      // another device (e.g. a manual "Keep" entry) does not advance state_revision, so we must
      // fail closed instead of silently overriding a newer owner decision.
      let freshDecisions: DecisionRecord[];
      try {
        ({ decisions: freshDecisions = [] } = await api<{ decisions?: DecisionRecord[] }>(`${path}/decisions?all=1`, { headers }));
      } catch {
        throw err;
      }
      if (owner !== credentialOwner()) return false;
      const freshSnapshot = ownerDecisionSnapshot(freshDecisions, task.id);
      if (freshSnapshot.latestOwnerId !== card.id || !freshSnapshot.latestOwnerReusableCard) {
        throw err;
      }
      // The same card is still latest, so the server rejected the card itself (e.g. stale or
      // already-handled ask). Require an explicit cardless re-confirmation, then verify again
      // immediately before minting so a decision added while the second dialog was open is never overridden.
      const reconfirmed = await confirmDirect();
      if (!reconfirmed || owner !== credentialOwner()) return false;
      if (!await verifyOwnerDecisionUnchanged(path, headers, task.id, owner, freshSnapshot, err)) return false;
      let mintedId: string | undefined;
      try {
        mintedId = await mintOwnerCancelIntent(path, headers, expectedVersion, owner, freshSnapshot.latestActiveOwnerId ?? "");
      } catch (mintErr) {
        if (isLegacyNoIntentSupport(mintErr)) throw err;
        throw mintErr;
      }
      if (!mintedId || owner !== credentialOwner()) return false;
      await writeCancel(mintedId);
    }
  } else {
    // Re-check latest owner decision right before minting so a Keep decision or new card recorded
    // on another device while the confirmation dialog was open is never overridden.
    if (!await verifyOwnerDecisionUnchanged(path, headers, task.id, owner, initialSnapshot)) return false;
    let mintedId: string | undefined;
    try {
      mintedId = await mintOwnerCancelIntent(path, headers, expectedVersion, owner, initialSnapshot.latestActiveOwnerId ?? "", activeIntentId);
    } catch (err) {
      if (isLegacyNoIntentSupport(err)) throw new Error(t("assistant-taskpanel.close_guard_investigation_handoff"));
      throw err;
    }
    if (!mintedId || owner !== credentialOwner()) return false;
    await writeCancel(mintedId);
  }

  if (owner !== credentialOwner()) return false;
  invalidateDomainDetailCache(task.id);
  return true;
}
