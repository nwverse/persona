// The web client reports the browser's IANA time zone to the assistant profile, as the phone does on startup.
// The hub/manager bucket token history (GET /usage/days, /usage/hours) and date-prefixed conversation titles in the
// profile's zone (server/internal/assistant/zone.go), so without this a web-only owner on a machine set to UTC sees
// the Resources curve's "Now" point and the yearly heatmap's today on the hub's UTC day while their browser is on the
// next local day (UX review G16 date prefix, G22 Resources page). The server keeps a manually picked zone
// (timezone_picked) and ignores an empty value; this is a device sync, idempotent per page session.
import { api, getToken, isTemporaryViewSession, onCredentialChange } from "./api";

let syncedZone: string | undefined;
let inFlight: Promise<void> | undefined;
let started = false;
// The sync promise usage reads await. It is replaced on every new credentialed attempt (the on-demand
// startup sync, a credential/owner change, or a retry), so a usage read after an owner switch waits
// for the NEW owner's zone write instead of the first owner's settled promise (independent review
// round 2, finding 1). The promise never rejects: a failed write is swallowed and clears syncedZone.
let currentSync: Promise<void> | null = null;

/** The browser's IANA zone (e.g. "Asia/Shanghai"), falling back to UTC when Intl is unavailable. */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

/** A credential exists for an authenticated-style profile write; temporary/read-only sessions must not write. */
function hasCredential(): boolean {
  try {
    return Boolean(getToken()) && !isTemporaryViewSession();
  } catch {
    return Boolean(getToken());
  }
}

/**
 * Ordering gate for usage history reads: resolves once the current credentialed timezone sync has
 * settled. Starts the sync on demand when the shell's post-render starter has not run yet — a lazy
 * Resources/Token Calendar chunk can issue its first usage read before `app-after-render` loads
 * (`main.tsx` renders App first and dynamically imports the post-render module afterwards).
 */
export function ensureBrowserTimezoneSynced(): Promise<void> {
  return currentSync ?? syncBrowserTimezone();
}

/** Readiness gate kept for existing callers/tests; delegates to the on-demand ensure. */
export function timezoneSyncReady(): Promise<void> {
  return ensureBrowserTimezoneSynced();
}

/** Report this browser's zone. Failures are swallowed: the page works with the hub zone. With no token
 *  (or a temporary/read-only session) it sends nothing and settles the gate so usage reads take their own
 *  auth path; the credential listener retries after login. Joins an in-flight write before the zone
 *  early-return because `syncedZone` is marked before the PUT starts. */
export function syncBrowserTimezone(): Promise<void> {
  const zone = browserTimeZone();
  if (!zone || !hasCredential()) {
    currentSync = Promise.resolve();
    return currentSync;
  }
  if (inFlight) return inFlight;
  if (zone === syncedZone && currentSync) return currentSync;
  syncedZone = zone;
  const p = api<unknown>("/assistant", { method: "PUT", json: { timezone: zone } })
    .then(() => undefined)
    .catch(() => {
      // Allow a later startup/credential/retry attempt to report again after a transient failure.
      syncedZone = undefined;
    })
    .finally(() => {
      inFlight = undefined;
    });
  inFlight = p;
  currentSync = p; // the catch above makes p never reject
  return p;
}

/** Start the one-time device sync from the post-render shell, and re-sync when the credential/owner changes
 *  (e.g. a fresh login after the shell first mounted, or sign-out/sign-in). Safe to call once; an on-demand
 *  sync already started by a usage read is joined rather than duplicated. */
export function startBrowserTimezoneSync(): void {
  if (started) return;
  started = true;
  void syncBrowserTimezone();
  onCredentialChange?.(() => {
    syncedZone = undefined;
    void syncBrowserTimezone();
  });
}
