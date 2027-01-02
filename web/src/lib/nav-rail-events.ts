// Device-local preference for surfacing visible non-silent activity events (supervision, scheduled runs, external
// events) alongside your own messages on the timeline rail when timeline_highlights is enabled. Defaults to true
// (storing nothing in localStorage until explicitly turned off) and syncs across tabs via storage events.
import { useSyncExternalStore } from "react";

export const NAV_RAIL_EVENTS_KEY = "persona.nav-rail-events";

const listeners = new Set<() => void>();
const notify = () => listeners.forEach((l) => l());
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

export function navRailShowEvents(): boolean {
  try {
    return localStorage.getItem(NAV_RAIL_EVENTS_KEY) !== "0";
  } catch {
    return true;
  }
}

export function setNavRailShowEvents(show: boolean) {
  try {
    if (show) localStorage.removeItem(NAV_RAIL_EVENTS_KEY);
    else localStorage.setItem(NAV_RAIL_EVENTS_KEY, "0");
  } catch {
    // ignore storage failures; next page starts with the default
  }
  notify();
}

if (typeof window !== "undefined") {
  addEventListener("storage", (e) => {
    if (e.key === null || e.key === NAV_RAIL_EVENTS_KEY) notify();
  });
}

export const useNavRailShowEvents = () => useSyncExternalStore(subscribe, navRailShowEvents, () => true);
