import { isSpaceProGateway } from "./spacepro-session";

export function canOpenSpaceProWindow(): boolean {
  return isSpaceProGateway() && window === window.top;
}

/** The Android container intercepts this same-origin navigation from a user gesture
 * and opens the paired machine or agent alongside its existing Web panel. */
export function openSpaceProWindow(machine: string, session?: string): boolean {
  if (!canOpenSpaceProWindow()) return false;
  const params = new URLSearchParams({ type: session === undefined ? "screen" : "agent", machine });
  if (session !== undefined) params.set("session", session);
  window.location.assign(`/_spacepro/window?${params}`);
  return true;
}
