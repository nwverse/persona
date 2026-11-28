// Settings › Connectors › Lark › "Personal Agents in Messages" and "Show coding Agents in Messages"
// (docs/extensions/lark-migration.md "Personal Agents in Messages"): whether the Messages page lists the personal
// Agents (on by default) and active coding Agents (off by default) with the Feishu chats. Kept per browser like
// "Show messages on home" (home.ts).
import { useSyncExternalStore } from "react";

const MIX_KEY = "lark.messagesAgents";
const CODING_MIX_KEY = "lark.messagesCodingAgents";
const listeners = new Set<() => void>();
const codingListeners = new Set<() => void>();

export function getMessagesMix(): boolean {
  try {
    return localStorage.getItem(MIX_KEY) !== "0";
  } catch {
    return true;
  }
}

export function setMessagesMix(on: boolean) {
  try {
    if (on) localStorage.removeItem(MIX_KEY);
    else localStorage.setItem(MIX_KEY, "0");
  } catch {
    // storage refused (private mode): nothing to keep it in
  }
  listeners.forEach((l) => l());
}

/** Whether this browser's Messages page also lists active coding Agents (off by default). */
export function getMessagesCodingMix(): boolean {
  try {
    return localStorage.getItem(CODING_MIX_KEY) === "1";
  } catch {
    return false;
  }
}

export function setMessagesCodingMix(on: boolean) {
  try {
    if (on) localStorage.setItem(CODING_MIX_KEY, "1");
    else localStorage.removeItem(CODING_MIX_KEY);
  } catch {
    // storage refused (private mode): nothing to keep it in
  }
  codingListeners.forEach((l) => l());
}

if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === MIX_KEY || e.key === null) listeners.forEach((l) => l());
    if (e.key === CODING_MIX_KEY || e.key === null) codingListeners.forEach((l) => l());
  });
}

/** Whether this browser's Messages page lists personal Agents too (on unless turned off). */
export function useMessagesMix(): boolean {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => {
        listeners.delete(l);
      };
    },
    getMessagesMix,
    () => true,
  );
}

/** Whether this browser's Messages page lists active coding Agents too (off unless turned on). */
export function useMessagesCodingMix(): boolean {
  return useSyncExternalStore(
    (l) => {
      codingListeners.add(l);
      return () => {
        codingListeners.delete(l);
      };
    },
    getMessagesCodingMix,
    () => false,
  );
}
