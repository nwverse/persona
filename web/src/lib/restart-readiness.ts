// Readiness gate for an automatic new-build reload (#45541).
//
// A new web shell can be served while the new hub slot's task contracts and session index are still coming back.
// The version checker lazy-imports this module. It deliberately uses global fetch (like the shell check) instead of
// the shared api client, so this probe adds no import edge into the first-screen chunks and does not move their
// minified export aliases.
import { BASE } from "./base";
import type { Calm } from "./new-version";

/** How long an automatic reload waits for the new slot's list contracts to answer before reloading anyway. The
 *  bounded wait must never keep an open tab on the old build forever; the manual Reload button bypasses it. */
export const READY_MAX_MS = 60_000;
/** Short probe timeout: the new slot answers fast once its contracts are registered. */
const PROBE_TIMEOUT_MS = 5_000;

/** Coded refusals that mean the new slot's manager/index is still coming up. */
const STARTING_CODES = new Set([
  "tasks_contracts_unavailable",
  "task_revision_unavailable",
  "revision_expired",
  "cursor_expired",
  "assistant_offline",
]);

/** True for a restart-gap refusal or a transient 5xx/network failure. Any other answer (including an ordinary 4xx)
 *  means the hub is serving and must not hold the build forever. */
export function probeStillStarting(error: unknown): boolean {
  if (typeof error !== "object" || error === null) return true;
  const e = error as { status?: number; code?: unknown; isJson?: boolean };
  if (typeof e.code === "string" && STARTING_CODES.has(e.code)) return true;
  if (typeof e.status === "number" && [502, 503, 504].includes(e.status) && !e.code) return true;
  return e.status === undefined; // network failure / timeout / abort
}

async function probe(path: string): Promise<unknown> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), PROBE_TIMEOUT_MS);
  try {
    const r = await fetch(`${BASE}/api/v1${path}`, {
      credentials: "same-origin",
      cache: "no-store",
      signal: controller.signal,
    });
    if (r.ok) return r;
    // The hub writes a JSON code on refusals; read only a small prefix to classify without pulling the body graph.
    const text = await r.text().catch(() => "");
    let code: unknown;
    try {
      code = (JSON.parse(text) as { code?: unknown }).code;
    } catch {
      code = undefined;
    }
    const status = r.status;
    return { status, code };
  } finally {
    clearTimeout(timer);
  }
}

/** Probe the two list layers an automatic reload would read first: the Core task revision and a fresh first-page
 *  session query (no stale epoch token). A restart gap on either keeps the old page and its in-memory rows alive. */
async function listsRecovered(): Promise<boolean> {
  const results = await Promise.allSettled([
    probe("/tasks/revision"),
    probe("/sessions?limit=1"),
  ]);
  return results.every((r) => r.status === "fulfilled" ? !probeStillStarting(r.value) : !probeStillStarting(r.reason));
}

/**
 * Bounded deadline and in-flight probe lock. The checker calls it on every tick with the current calm state; while
 * busy it restarts the deadline and never probes, so the cap cannot expire during typing or recording.
 */
export function createReadinessGate(now: () => number, probeFn: () => Promise<boolean> = listsRecovered) {
  let deadline = 0;
  let probing = false;
  return async (calm: Calm): Promise<boolean> => {
    if (!calm.hidden && (calm.draft || calm.overlay || calm.held)) {
      deadline = 0;
      return false;
    }
    if (!deadline) deadline = now() + READY_MAX_MS;
    if (now() >= deadline) return true;
    if (probing) return false;
    probing = true;
    try {
      return await probeFn();
    } catch {
      return false;
    } finally {
      probing = false;
    }
  };
}

let gate: ((calm: Calm) => Promise<boolean>) | undefined;

/**
 * Production gate loaded lazily by the version checker. The checker passes the reload action; once the probe
 * succeeds (or the bounded cap elapses) the gate re-checks calm itself before calling it, so a page that became busy
 * during the up-to-5 s probe is never reloaded underneath the user.
 */
export function readinessGate(calm: Calm, reload: () => void): void {
  gate ??= createReadinessGate(() => Date.now());
  void gate(calm).then((ready) => {
    if (ready) reload();
  });
}
