// The startup chunk only carries the observable stall phase; readiness and timing live in the async engine.

export type FirstScreenPhase = "lazy_route" | "ws_not_open" | "ws_open_no_hello" | "initial_data_pending";

let currentStall: FirstScreenPhase | null = null;
const stallListeners = new Set<() => void>();

export function firstScreenStallSnapshot(): FirstScreenPhase | null {
  return currentStall;
}

export function subscribeFirstScreenStall(listener: () => void): () => void {
  stallListeners.add(listener);
  return () => { stallListeners.delete(listener); };
}

export function setFirstScreenStall(phase: FirstScreenPhase | null): void {
  currentStall = phase;
  stallListeners.forEach((listener) => listener());
}
