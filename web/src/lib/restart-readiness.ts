// Readiness gate for an automatic new-build reload (#45541).
//
// A new web shell can be served while the new hub slot's task contracts and session index are still coming back.
// The version checker lazy-imports this module. It deliberately uses global fetch (like the shell check) instead of
// the shared api client, so this probe adds no import edge into the first-screen chunks and does not move their
// minified export aliases.
import { BASE } from "./base";
import { recordReloadReason } from "./chunk-recovery";
import type { Calm } from "./new-version";

/** How long one automatic-reload readiness window waits for the new slot's lists. When it expires the page is NOT
 *  force-reloaded: it keeps its held rows and retries on the next window; the manual Reload button always bypasses. */
export const READY_MAX_MS = 60_000;
/** Short probe timeout: the new slot answers fast once its managers and indexes are back. */
const PROBE_TIMEOUT_MS = 5_000;

/** Coded refusals that mean the new slot's manager/index is still coming up. */
const STARTING_CODES = new Set([
  "tasks_contracts_unavailable",
  "task_revision_unavailable",
  "revision_expired",
  "cursor_expired",
  // The session window token/history is stale after the slot switch (409 history_changed): a fresh first page is safe.
  "history_changed",
  "assistant_offline",
]);

/** Statuses that mean the caller must re-authenticate or the content is gone; a reload is the right recovery and must
 *  not be held behind the readiness wait. */
const GONE_OR_AUTH = new Set([401, 403, 404]);

/** True when the answer means the list is still unavailable (retry later). A 2xx, an auth/content refusal or any
 *  other 4xx is a definite answer: the hub is serving and the reload may proceed. */
export function probeStillStarting(error: unknown): boolean {
  if (typeof error !== "object" || error === null) return true;
  const e = error as { status?: number; code?: unknown };
  if (typeof e.code === "string" && STARTING_CODES.has(e.code)) return true;
  if (typeof e.status === "number") {
    if (GONE_OR_AUTH.has(e.status)) return false;
    // 409 without a known code is a stale epoch/window conflict from the switch; the index has not converged yet.
    if (e.status === 409) return true;
    if ([425, 429, 500, 502, 503, 504].includes(e.status)) return true;
    return false;
  }
  return true; // network failure / timeout / abort
}

async function probe(path: string): Promise<{ status: number; code?: string }> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), PROBE_TIMEOUT_MS);
  try {
    const r = await fetch(`${BASE}/api/v1${path}`, {
      credentials: "same-origin",
      cache: "no-store",
      signal: controller.signal,
    });
    if (r.ok) return { status: r.status };
    // The hub writes a JSON code on refusals; read only a small prefix to classify without pulling the body graph.
    const text = await r.text().catch(() => "");
    let code: string | undefined;
    try {
      const parsed = JSON.parse(text) as { code?: unknown };
      if (typeof parsed.code === "string") code = parsed.code;
    } catch {
      code = undefined;
    }
    return { status: r.status, code };
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Probe the exact first-screen reads the held lists will need after reload.
 *
 * The bare `/sessions?limit=1` and `/tasks/revision` probes answered 200 while the real federation queries were still
 * cold: the sidebar reads sessions with cross-machine hierarchy/roots/counts, the task page reads its filtered list,
 * and the Assistant task bar reads `/assistant/tasks` (observed ~10 s after the new slot served). Use the same
 * aggregation flags with one row so the probe exercises the manager fan-out without pulling the full pages, and
 * include the Assistant task bar endpoint (#45542 live test 2026-12-29).
 */
const READINESS_PATHS = [
  "/tasks?limit=1",
  "/sessions?limit=1&cross_machine_hierarchy=1&roots=1&summary=1&with_counts=1",
  "/assistant/tasks",
] as const;

export async function listsRecovered(): Promise<boolean> {
  const results = await Promise.allSettled(READINESS_PATHS.map((path) => probe(path)));
  return results.every((r) =>
    r.status === "fulfilled" ? !probeStillStarting(r.value) : !probeStillStarting(r.reason));
}

/**
 * Bounded readiness windows with an in-flight probe lock. The checker calls it on every tick with the current calm
 * state; while busy it restarts the window and never probes. At the cap it returns `false` and opens the next window:
 * the old page and its rows stay mounted until the lists genuinely answer, instead of reloading into a Loading shell.
 */
export function createReadinessGate(now: () => number, probeFn: () => Promise<boolean> = listsRecovered) {
  let deadline = 0;
  let probing = false;
  let windows = 0;
  return {
    windows: () => windows,
    async gate(calm: Calm): Promise<boolean> {
      if (!calm.hidden && (calm.draft || calm.overlay || calm.held)) {
        deadline = 0;
        return false;
      }
      if (!deadline) {
        deadline = now() + READY_MAX_MS;
        windows += 1;
      }
      if (now() >= deadline) {
        // Cap reached: keep the old page, start a fresh window and probe again on the next tick. Never force-reload.
        deadline = 0;
        recordReloadReason("readiness-cap-hold", `window=${windows}`);
        return false;
      }
      if (probing) return false;
      probing = true;
      try {
        return await probeFn();
      } catch {
        return false;
      } finally {
        probing = false;
      }
    },
  };
}

let gate: ReturnType<typeof createReadinessGate> | undefined;

/**
 * Production gate loaded lazily by the version checker. The checker passes its reload action, which re-checks calm at
 * callback time, so a page that became busy during the up-to-5 s probe is never reloaded underneath the user. The gate
 * calls reload only once both list endpoints are ready; the checker's own deadline does not force a navigation.
 */
export function readinessGate(calm: Calm, reload: () => void): void {
  gate ??= createReadinessGate(() => Date.now());
  void gate.gate(calm).then((ready) => {
    if (ready) reload();
  });
}
