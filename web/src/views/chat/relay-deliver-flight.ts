// Shared per-conversation flight tracking for POST /assistant/conversations/{id}/relays/deliver
// across QueuePanel ("Deliver now") and RefusalUpdatesPausedLine ("Resume updates") (#52050).
import { useSyncExternalStore } from "react";
import { ACCOUNT_RESTRICTED_CODE, accountRestrictedError } from "../../lib/api-errors";
import type { Session } from "../../lib/types";

export type RelayDeliverSurface = "queue" | "resume";

interface FlightEntry {
  token: number;
  surface: RelayDeliverSurface;
}

let nextFlightToken = 0;
const activeFlights = new Map<string, FlightEntry[]>();
const listeners = new Set<() => void>();

function emit() {
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function isAccountRestrictedSession(session: Pick<Session, "turn_error" | "turn_error_code">): boolean {
  return session.turn_error_code === ACCOUNT_RESTRICTED_CODE || accountRestrictedError(session.turn_error);
}

export function hasRelayDeliverFlight(sessionId: string, surface?: RelayDeliverSurface): boolean {
  const entries = activeFlights.get(sessionId);
  if (!entries || entries.length === 0) return false;
  return surface === undefined ? true : entries.some((entry) => entry.surface === surface);
}

/**
 * Reserves an in-flight `/relays/deliver` slot for `sessionId`.
 * - `"resume"` blocks if any delivery (`"queue"` or `"resume"`) is already active for `sessionId`.
 * - `"queue"` blocks if a `"resume"` delivery is active for `sessionId` (mounted queue clicks are already
 *   guarded by `QueuePanel`'s synchronous `inFlight` ref).
 * Returns a release callback on success, or `null` when blocked.
 */
export function startRelayDeliverFlight(sessionId: string, surface: RelayDeliverSurface): (() => void) | null {
  if (surface === "resume" ? hasRelayDeliverFlight(sessionId) : hasRelayDeliverFlight(sessionId, "resume")) {
    return null;
  }
  const token = ++nextFlightToken;
  const entries = activeFlights.get(sessionId);
  if (entries) entries.push({ token, surface });
  else activeFlights.set(sessionId, [{ token, surface }]);
  emit();
  let released = false;
  return () => {
    if (released) return;
    released = true;
    const current = activeFlights.get(sessionId);
    if (!current) return;
    const remaining = current.filter((entry) => entry.token !== token);
    if (remaining.length > 0) activeFlights.set(sessionId, remaining);
    else activeFlights.delete(sessionId);
    emit();
  };
}

export function useRelayDeliverInFlight(sessionId: string, surface?: RelayDeliverSurface): boolean {
  return useSyncExternalStore(
    subscribe,
    () => hasRelayDeliverFlight(sessionId, surface),
    () => false,
  );
}
