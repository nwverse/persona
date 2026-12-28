// Bounded automatic retry and recovery state for a to-do read that fails in a hub restart gap (#45541).
//
// This module is lazy and prefetched after the first screen. The tray subscribes to the tiny flag bus in
// recovery-state.ts; the store only calls noteTodosGap / resetTodosRecovery, so the timer and cap stay off the
// first-screen chunk.
import { jitteredDelay } from "./api";
import { setRecoveryFlag, todosRecoveryKey } from "./recovery-state";

const MAX_ATTEMPTS = 5;
const BASE_MS = 1_000;
const MAX_MS = 10_000;

let timer: ReturnType<typeof setTimeout> | undefined;
let attempts = 0;
let generation = 0;
let refresh: (() => void) | undefined;

/** Register the read to retry; called by the idle prefetch and again on the first gap. */
export function attachTodosRefresh(fn: () => void): void {
  refresh = fn;
}

/** A successful read, invalidation or logout cancels any pending recovery and its state. */
export function resetTodosRecovery(): void {
  generation += 1;
  if (timer !== undefined) {
    clearTimeout(timer);
    timer = undefined;
  }
  attempts = 0;
  setRecoveryFlag(todosRecoveryKey, false);
}

/**
 * A restart-gap failure while rows are held. Keeps the recovering state until the bounded retries succeed or the cap
 * is reached; at the cap the caller publishes the error and the state drops. `rowsHeld` decides whether the gap is a
 * recoverable refresh or a first load that must show its error.
 */
export function noteTodosGap(reason: unknown, rowsHeld: boolean, onCap: (reason: unknown) => void): void {
  const gen = generation;
  if (!rowsHeld) {
    resetTodosRecovery();
    return;
  }
  setRecoveryFlag(todosRecoveryKey, true);
  if (timer !== undefined) return;
  if (attempts >= MAX_ATTEMPTS) {
    attempts = 0;
    setRecoveryFlag(todosRecoveryKey, false);
    if (gen === generation) onCap(reason);
    return;
  }
  const delay = jitteredDelay(Math.min(MAX_MS, BASE_MS * 2 ** attempts));
  attempts += 1;
  timer = setTimeout(() => {
    timer = undefined;
    if (gen !== generation) return;
    refresh?.();
  }, delay);
}
