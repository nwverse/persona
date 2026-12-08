// The web client reports the browser's IANA time zone to the assistant profile, as the phone does on startup.
// The hub/manager bucket token history (GET /usage/days, /usage/hours) and date-prefixed conversation titles in the
// profile's zone (server/internal/assistant/zone.go), so without this a web-only owner on a machine set to UTC sees
// the Resources curve's "Now" point and the yearly heatmap's today on the hub's UTC day while their browser is on the
// next local day (UX review G16 date prefix, G22 Resources page). The server keeps a manually picked zone
// (timezone_picked) and ignores an empty value; this is a device sync, idempotent per page session.
import { api, onCredentialChange } from "./api";

let syncedZone: string | undefined;
let inFlight: Promise<void> | undefined;
let started = false;

/** The browser's IANA zone (e.g. "Asia/Shanghai"), falling back to UTC when Intl is unavailable. */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    return "UTC";
  }
}

/** Report this browser's zone once per page session. Failures are swallowed: the page works with the hub zone. */
export function syncBrowserTimezone(): Promise<void> {
  const zone = browserTimeZone();
  if (!zone || zone === syncedZone) return Promise.resolve();
  if (inFlight) return inFlight;
  syncedZone = zone;
  inFlight = api<unknown>("/assistant", { method: "PUT", json: { timezone: zone } })
    .then(() => undefined)
    .catch(() => {
      // Allow a later startup/retry to report again after a transient failure or a not-yet-authenticated boot.
      syncedZone = undefined;
    })
    .finally(() => {
      inFlight = undefined;
    });
  return inFlight;
}

/** Start the one-time device sync from the post-render shell, and re-sync when the credential/owner changes
 *  (e.g. a fresh login after the shell first mounted). Safe to call once. */
export function startBrowserTimezoneSync(): void {
  if (started) return;
  started = true;
  void syncBrowserTimezone();
  onCredentialChange?.(() => {
    syncedZone = undefined;
    void syncBrowserTimezone();
  });
}
