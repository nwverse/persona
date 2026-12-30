// The startup chunk only reads the observable stall phase; the async controller writes it and emits the event.

export type FirstScreenPhase = "lazy_route" | "ws_not_open" | "ws_open_no_hello" | "initial_data_pending";
export const FIRST_SCREEN_STALL_EVENT = "persona:first-screen-stall";

export function firstScreenStallSnapshot(): FirstScreenPhase | null {
  return (document.documentElement.dataset.fsStall as FirstScreenPhase | undefined) ?? null;
}

export function subscribeFirstScreenStall(listener: () => void): () => void {
  window.addEventListener(FIRST_SCREEN_STALL_EVENT, listener);
  return () => window.removeEventListener(FIRST_SCREEN_STALL_EVENT, listener);
}
