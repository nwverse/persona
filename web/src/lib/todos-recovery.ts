// Bounded automatic retry for a to-do read that failed in a hub restart gap (#45541).
//
// This module is dynamically imported by the store on a gap failure, so its timer/backoff code stays out of the
// first-screen closure. The store owns the state and the refresh call; this module only owns the timer and cap.
import { jitteredDelay } from "./api";

const MAX_ATTEMPTS = 5;
const BASE_MS = 1_000;
const MAX_MS = 10_000;

let timer: ReturnType<typeof setTimeout> | undefined;
let attempts = 0;

export function resetTodosRecovery(): void {
  if (timer !== undefined) {
    clearTimeout(timer);
    timer = undefined;
  }
  attempts = 0;
}

export interface TodosRecoveryHooks {
  /** Re-read the list while rows are still held. */
  retry: () => void;
  /** The cap was reached: publish the error and leave the rows on screen. */
  onCap: () => void;
}

export function scheduleTodosRecovery(hooks: TodosRecoveryHooks): void {
  if (timer !== undefined) return;
  if (attempts >= MAX_ATTEMPTS) {
    attempts = 0;
    hooks.onCap();
    return;
  }
  const delay = jitteredDelay(Math.min(MAX_MS, BASE_MS * 2 ** attempts));
  attempts += 1;
  timer = setTimeout(() => {
    timer = undefined;
    hooks.retry();
  }, delay);
}
