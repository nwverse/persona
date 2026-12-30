// First-screen readiness is one loading episode at the main route boundary. The phase names the current blocker;
// the clock and its engine load separately to keep the startup bundle small.

export const FIRST_SCREEN_STALL_MS = 15_000;

export type FirstScreenPhase = "lazy_route" | "ws_not_open" | "ws_open_no_hello" | "initial_data_pending";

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
  currentStall = stall;
  stallListeners.forEach((listener) => listener());
}

export function clearFirstScreenStall(): void {
  if (!currentStall) return;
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
