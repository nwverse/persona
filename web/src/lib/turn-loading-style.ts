// Settings › Appearance › "Processing & working status": device-local choices for the left loading indicator and
// optional capsule background kept in browser storage (same pattern as lib/agent-avatar-style.ts and ui/look.ts).
// Defaults ("auto" icon = avatar in Persona chats / amber arc in Agents, "plain" = borderless inline layout)
// store nothing so behavior matches a clean install.
import { useSyncExternalStore } from "react";

export const TURN_LOADING_ICONS = ["auto", "persona", "arc", "ring", "grid", "pulse"] as const;
export type TurnLoadingIcon = (typeof TURN_LOADING_ICONS)[number];

export const TURN_LOADING_SURFACES = ["plain", "capsule", "glow"] as const;
export type TurnLoadingSurface = (typeof TURN_LOADING_SURFACES)[number];

export const TURN_LOADING_ICON_KEY = "persona.turn-loading-icon";
export const TURN_LOADING_SURFACE_KEY = "persona.turn-loading-surface";

let fallbackIcon: TurnLoadingIcon = "auto";
let fallbackSurface: TurnLoadingSurface = "plain";

const listeners = new Set<() => void>();
const notify = () => listeners.forEach((l) => l());
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

function validChoice<T extends string>(raw: string | null, valid: readonly T[], fallback: T): T {
  return raw !== null && (valid as readonly string[]).includes(raw) ? (raw as T) : fallback;
}

export function turnLoadingIcon(): TurnLoadingIcon {
  if (typeof localStorage === "undefined") return fallbackIcon;
  try {
    return validChoice(localStorage.getItem(TURN_LOADING_ICON_KEY), TURN_LOADING_ICONS, "auto");
  } catch {
    return fallbackIcon;
  }
}

export function setTurnLoadingIcon(choice: TurnLoadingIcon) {
  fallbackIcon = choice;
  if (typeof localStorage !== "undefined") {
    try {
      if (choice === "auto") localStorage.removeItem(TURN_LOADING_ICON_KEY);
      else localStorage.setItem(TURN_LOADING_ICON_KEY, choice);
    } catch {
      // not kept: the next page starts with the default
    }
  }
  notify();
}

export function turnLoadingSurface(): TurnLoadingSurface {
  if (typeof localStorage === "undefined") return fallbackSurface;
  try {
    return validChoice(localStorage.getItem(TURN_LOADING_SURFACE_KEY), TURN_LOADING_SURFACES, "plain");
  } catch {
    return fallbackSurface;
  }
}

export function setTurnLoadingSurface(surface: TurnLoadingSurface) {
  fallbackSurface = surface;
  if (typeof localStorage !== "undefined") {
    try {
      if (surface === "plain") localStorage.removeItem(TURN_LOADING_SURFACE_KEY);
      else localStorage.setItem(TURN_LOADING_SURFACE_KEY, surface);
    } catch {
      // not kept: the next page starts with the default
    }
  }
  notify();
}

export function resolveTurnLoadingIcon(
  choice: TurnLoadingIcon,
  mode: "assistant" | "agents",
): Exclude<TurnLoadingIcon, "auto"> {
  if (choice !== "auto") return choice;
  return mode === "assistant" ? "persona" : "arc";
}

if (typeof window !== "undefined") {
  addEventListener("storage", (e) => {
    if (e.key === null || e.key === TURN_LOADING_ICON_KEY || e.key === TURN_LOADING_SURFACE_KEY) notify();
  });
}

export const useTurnLoadingIcon = () => useSyncExternalStore(subscribe, turnLoadingIcon, turnLoadingIcon);
export const useTurnLoadingSurface = () => useSyncExternalStore(subscribe, turnLoadingSurface, turnLoadingSurface);
