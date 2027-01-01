import { useSyncExternalStore } from "react";
import { onDemand } from "./on-demand";
import type { Session } from "./types";
import type { Todo } from "./todos";

const waitDetailMod = onDemand(() => import("./background-wait-detail"));
export const preloadWaitDetail = () => waitDetailMod.load();

export function useWaitClockTitle(enabled: boolean, session: Session | undefined, todos: readonly Todo[]): string {
  const mod = waitDetailMod.useModule(enabled);
  if (!enabled || !session || !mod) return "";
  return mod.waitClockTitle(session, todos);
}

const smartSortMod = onDemand(() => import("./smart-agent-sort"));

export function useSmartSortModule(enabled: boolean) {
  return smartSortMod.useModule(enabled);
}

export function recordSmartSessionFocusLazy(machineId: string, sessionId: string): void {
  const loaded = smartSortMod.now();
  if (loaded) {
    loaded.recordSmartSessionFocus(machineId, sessionId);
    return;
  }
  void smartSortMod.load().then((m) => m.recordSmartSessionFocus(machineId, sessionId)).catch(() => {});
}

// Keep a lightweight subscriber bridge so smart-sort revision updates re-render without statically importing smart-agent-sort.
let focusRev = 0;
const focusListeners = new Set<() => void>();
export function notifySmartFocusRevision(rev: number): void {
  focusRev = rev;
  focusListeners.forEach((l) => l());
}
const subscribeFocus = (l: () => void) => {
  focusListeners.add(l);
  return () => { focusListeners.delete(l); };
};
export function useSmartFocusRevisionLazy(): number {
  return useSyncExternalStore(subscribeFocus, () => focusRev, () => focusRev);
}
