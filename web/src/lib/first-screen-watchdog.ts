// First-screen readiness is one loading episode at the main route boundary. The phase names the current blocker;
// the clock and its engine load separately to keep the startup bundle small.

export const FIRST_SCREEN_STALL_MS = 15_000;

export const FIRST_SCREEN_PHASES = [
  "lazy_route",
  "ws_not_open",
  "ws_open_no_hello",
  "initial_data_pending",
] as const;

export type FirstScreenPhase = (typeof FIRST_SCREEN_PHASES)[number];

export interface FirstScreenReadiness {
  routeReady: boolean;
  socketOpen: boolean;
  helloReceived: boolean;
  criticalDataReady: boolean;
}

export interface FirstScreenStallState {
  navigationID: string;
  phase: FirstScreenPhase;
}

/** Updated by the Shell render and content ref; the async controller polls this small bridge. */
export const firstScreenInput = {
  navigationKey: "",
  committedKey: "",
  criticalDataReady: false,
};

export function setFirstScreenNavigation(navigationKey: string, criticalDataReady: boolean): void {
  if (firstScreenInput.navigationKey !== navigationKey) {
    firstScreenInput.navigationKey = navigationKey;
    firstScreenInput.committedKey = "";
  }
  firstScreenInput.criticalDataReady = criticalDataReady;
}

export function noteFirstScreenContent(navigationKey: string): void {
  firstScreenInput.committedKey = navigationKey;
}

let currentStall: FirstScreenStallState | null = null;
const stallListeners = new Set<() => void>();

export function firstScreenStallSnapshot(): FirstScreenStallState | null {
  return currentStall;
}

export function subscribeFirstScreenStall(listener: () => void): () => void {
  stallListeners.add(listener);
  return () => { stallListeners.delete(listener); };
}

export function publishFirstScreenStall(stall: FirstScreenStallState): void {
  if (currentStall?.navigationID === stall.navigationID && currentStall.phase === stall.phase) return;
  currentStall = stall;
  stallListeners.forEach((listener) => listener());
}

export function clearFirstScreenStall(navigationID?: string): void {
  if (!currentStall || (navigationID !== undefined && currentStall.navigationID !== navigationID)) return;
  currentStall = null;
  stallListeners.forEach((listener) => listener());
}

/** Returns the visible blocker in priority order, or null once the first screen is ready. */
export function firstScreenPhase(readiness: FirstScreenReadiness): FirstScreenPhase | null {
  if (!readiness.routeReady) return "lazy_route";
  if (!readiness.socketOpen) return "ws_not_open";
  if (!readiness.helloReceived) return "ws_open_no_hello";
  if (!readiness.criticalDataReady) return "initial_data_pending";
  return null;
}

function randomPageID(): string {
  try {
    const bytes = new Uint8Array(6);
    globalThis.crypto.getRandomValues(bytes);
    return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  } catch {
    return Math.random().toString(16).slice(2, 14).padEnd(12, "0");
  }
}

let pageLoadID = "";

/** Combines one random per-page-load prefix with a fresh random token for each SPA navigation. */
export function newAnonymousNavigationID(): string {
  if (!pageLoadID) pageLoadID = randomPageID();
  return `${pageLoadID}-${randomPageID()}`;
}
