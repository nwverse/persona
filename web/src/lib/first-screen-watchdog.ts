// The startup chunk only carries the observable stall state; readiness and timing live in the async engine.

export type FirstScreenPhase = "lazy_route" | "ws_not_open" | "ws_open_no_hello" | "initial_data_pending";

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

export function setFirstScreenStall(stall: FirstScreenStallState | null): void {
  currentStall = stall;
  stallListeners.forEach((listener) => listener());
}
