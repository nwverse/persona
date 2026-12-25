// Bringing an offline cloud computer back (docs/design/machine-cloud-ops.md "The web"): every rule of the panel that
// needs no DOM. Power (what the provider says of the server) and connection (whether Persona reaches the computer) are
// two facts and never stand in for each other; what nobody said is "unknown". From both, and from the attempt this page
// made, come the one next thing to press and where the three steps stand: ask for the start, wait for the server to
// run, connect again. Unit-tested on its own (cloud-recovery.test.ts).
import { hasAction, recoveryRunning, transitional, type CloudFailure } from "./cloud-hosts";
import type { CloudInstanceState, CloudMachine } from "./extension-wire";

/** How long a Reconnect pressed here is followed before it counts as failed (the hub's own wait is as long). */
export const RECONNECT_WAIT_MS = 2 * 60_000;

/** What this page asked for and has not seen the end of, or how it ended. */
export type Attempt =
  | { kind: "start"; state: "asking" }
  | { kind: "start"; state: "refused"; failure: CloudFailure }
  | { kind: "reconnect"; state: "waiting" }
  | { kind: "reconnect"; state: "failed"; failure?: CloudFailure };

/** The server's power as the provider last said it; undefined when nobody can say (not read, or a provider problem). */
export function powerOf(cm: CloudMachine | null | undefined): CloudInstanceState | undefined {
  return cm?.bound && !cm.problem ? cm.host?.instance.state : undefined;
}

/** `cm` without a recovery that ended before the computer was last online: it says nothing about this time. */
export function currentCloud(cm: CloudMachine | null, lastSeen: string | undefined): CloudMachine | null {
  if (!cm?.recovery || recoveryRunning(cm.recovery) || !lastSeen) return cm;
  return Date.parse(lastSeen) > Date.parse(cm.recovery.started_at) ? { ...cm, recovery: undefined } : cm;
}

/** start: power it on and reconnect. reconnect: it runs, only the connection is missing. wait: it is on its way.
 *  check: its state is not known, so read it again. none: online, or nothing here can bring it back. */
export type NextAction = "start" | "reconnect" | "wait" | "check" | "none";

export function nextAction(cm: CloudMachine | null | undefined, online: boolean, attempt?: Attempt | null): NextAction {
  if (online) return "none";
  if (attempt?.state === "asking" || attempt?.state === "waiting" || recoveryRunning(cm?.recovery)) return "wait";
  const power = powerOf(cm);
  if (power === "terminated") return "none";
  if (transitional(power)) return "wait";
  if (power === "running") return "reconnect";
  return !!power && hasAction(cm?.host, "start") ? "start" : "check";
}

export const RECOVERY_STEPS = ["request", "boot", "connect"] as const;

export interface RecoveryProgress {
  /** Index in RECOVERY_STEPS of the step under way or reached; -1 before anything was asked. */
  step: number;
  outcome: "running" | "done" | "failed";
  /** Why it stopped, in the hub's words. */
  reason?: string;
  detail?: string;
}

const IDLE: RecoveryProgress = { step: -1, outcome: "running" };

export function recoveryProgress(cm: CloudMachine | null | undefined, online: boolean, attempt?: Attempt | null): RecoveryProgress {
  const rec = cm?.recovery;
  if (online) return { step: 2, outcome: "done" };
  if (attempt?.kind === "reconnect") {
    return attempt.state === "waiting"
      ? { step: 2, outcome: "running" }
      : { step: 2, outcome: "failed", reason: attempt.failure?.error, detail: attempt.failure?.detail };
  }
  if (attempt?.state === "refused") return { step: 0, outcome: "failed", reason: attempt.failure.error, detail: attempt.failure.detail };
  if (attempt?.state === "asking") return { step: 0, outcome: "running" };
  switch (rec?.phase) {
    case "starting":
      return { step: 1, outcome: "running" };
    case "reconnecting":
      return { step: 2, outcome: "running" };
    case "failed":
      // the hub says that it stopped, not where: a server that runs now got past its start
      return { step: powerOf(cm) === "running" ? 2 : 1, outcome: "failed", reason: rec.error?.trim() || undefined };
    default:
      // started elsewhere (the provider's console, another client): it is on its way without a recovery.
      return powerOf(cm) === "starting" || powerOf(cm) === "rebooting" ? { step: 1, outcome: "running" } : IDLE;
  }
}

/** The key of the sentence that says what to do next (machines-cloud.next_*). */
export type NextKey = "online" | "start" | "reconnect" | "link" | "wait" | "stopping" | "check" | "problem" | "gone";

export function nextKey(cm: CloudMachine | null | undefined, online: boolean, attempt?: Attempt | null): NextKey {
  if (online) return "online";
  const next = nextAction(cm, online, attempt);
  if (next === "wait") return powerOf(cm) === "stopping" ? "stopping" : "wait";
  if (next === "none") return "gone";
  if (next === "check") return cm?.problem ? "problem" : "check";
  // it runs and a try to connect already failed: pressing again alone may not help, so say what to look at
  if (next === "reconnect" && recoveryProgress(cm, online, attempt).outcome === "failed") return "link";
  return next;
}
