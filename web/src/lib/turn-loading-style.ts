// Settings › Appearance › "Processing & working status": browser-local icon & capsule background choices.
// Defaults ("auto", "plain") write nothing so fresh installs match a clean build.
import { useSyncExternalStore } from "react";

export const TURN_LOADING_ICONS = ["auto", "persona", "arc", "ring", "grid", "pulse"] as const;
export type TurnLoadingIcon = (typeof TURN_LOADING_ICONS)[number];

export const TURN_LOADING_SURFACES = ["plain", "capsule", "glow"] as const;
export type TurnLoadingSurface = (typeof TURN_LOADING_SURFACES)[number];

export const TURN_LOADING_ICON_KEY = "persona.turn-loading-icon";
export const TURN_LOADING_SURFACE_KEY = "persona.turn-loading-surface";

const listeners = new Set<() => void>();
const notify = () => listeners.forEach((l) => l());
const subscribe = (l: () => void) => (listeners.add(l), () => void listeners.delete(l));

function localChoice<T extends string>(key: string, valid: readonly T[], def: T) {
  let mem = def;
  const get = (): T => {
    try {
      const raw = typeof localStorage === "undefined" ? null : localStorage.getItem(key);
      return raw !== null && (valid as readonly string[]).includes(raw) ? (raw as T) : def;
    } catch {
      return mem;
    }
  };
  const set = (v: T) => {
    mem = v;
    try {
      if (typeof localStorage !== "undefined") {
        if (v === def) localStorage.removeItem(key);
        else localStorage.setItem(key, v);
      }
    } catch {
      // not kept: the next page starts with the default
    }
    notify();
  };
  return [get, set, () => useSyncExternalStore(subscribe, get, get)] as const;
}

export const [turnLoadingIcon, setTurnLoadingIcon, useTurnLoadingIcon] = localChoice(TURN_LOADING_ICON_KEY, TURN_LOADING_ICONS, "auto");
export const [turnLoadingSurface, setTurnLoadingSurface, useTurnLoadingSurface] = localChoice(TURN_LOADING_SURFACE_KEY, TURN_LOADING_SURFACES, "plain");

export const resolveTurnLoadingIcon = (choice: TurnLoadingIcon, mode: "assistant" | "agents"): Exclude<TurnLoadingIcon, "auto"> =>
  choice === "auto" ? (mode === "assistant" ? "persona" : "arc") : choice;

if (typeof window !== "undefined") {
  addEventListener("storage", (e) => {
    if (e.key === null || e.key === TURN_LOADING_ICON_KEY || e.key === TURN_LOADING_SURFACE_KEY) notify();
  });
}
