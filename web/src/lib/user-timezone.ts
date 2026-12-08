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
// Settles after the first sync attempt that had a credential. Usage history reads await it so the profile zone
// write is ordered before the first usage query (review finding 3).
let firstSync: Promise<void> | null = null;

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

/** Resolves once the first credentialed timezone sync has settled; resolves immediately when there is no
 *  credential (the usage reads then fail/empty on their own auth path). */
export function timezoneSyncReady(): Promise<void> {
  return firstSync ?? Promise.resolve();
}

/** Report this browser's zone once per page session. Failures are swallowed: the page works with the hub zone.
 *  With no token (or a temporary/read-only session) it sends nothing; the credential listener retries after login. */
export function syncBrowserTimezone(): Promise<void> {
  const zone = browserTimeZone();
  if (!zone || !hasCredential()) return Promise.resolve();
  if (zone === syncedZone) return Promise.resolve();
  if (inFlight) return inFlight;
  syncedZone = zone;
  const p = api<unknown>("/assistant", { method: "PUT", json: { timezone: zone } })
    .then(() => undefined)
    .catch(() => {
      // Allow a later startup/credential retry to report again after a transient failure.
      syncedZone = undefined;
    })
    .finally(() => {
      inFlight = undefined;
    });
  if (!firstSync) firstSync = p.catch(() => {});
  return p;
}

/** Start the one-time device sync from the post-render shell, and re-sync when the credential/owner changes
 *  (e.g. a fresh login after the shell first mounted, or sign-out/sign-in). Safe to call once. */
export function startBrowserTimezoneSync(): void {
  if (started) return;
  started = true;
  void syncBrowserTimezone();
  onCredentialChange?.(() => {
    syncedZone = undefined;
    void syncBrowserTimezone();
  });
}
