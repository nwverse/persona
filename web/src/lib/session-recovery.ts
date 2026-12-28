// Restart-gap recovery for SessionList: bounded jittered retries and the recovering flag. Prefetched after the first
// screen; the lazy Agents page subscribes here, so the flag stays out of the first-screen snapshot (#45541).
import { jitteredDelay } from "./api";

const BASE_MS = 1_000;
const MAX_MS = 10_000;
const MAX_ATTEMPTS = 5;

interface RecoveryState {
  timer?: ReturnType<typeof setTimeout>;
  attempts: number;
  recovering: boolean;
}

const states = new WeakMap<object, RecoveryState>();

function stateOf(list: object): RecoveryState {
  let state = states.get(list);
  if (!state) {
    state = { attempts: 0, recovering: false };
    states.set(list, state);
  }
  return state;
}

/** Cancel a pending retry after a successful read, reset or manual retry. */
export function cancelSessionRecovery(list: object): void {
  const state = states.get(list);
  if (!state) return;
  if (state.timer !== undefined) clearTimeout(state.timer);
  state.timer = undefined;
  state.attempts = 0;
  state.recovering = false;
}

/** Schedule one bounded retry. False once the cap is reached so the caller shows the real error. */
export function scheduleSessionRecovery(
  list: object,
  isCurrent: () => boolean,
  reload: () => void,
): boolean {
  const state = stateOf(list);
  state.recovering = true;
  if (state.attempts >= MAX_ATTEMPTS) {
    state.attempts = 0;
    state.recovering = false;
    return false;
  }
  if (state.timer !== undefined) clearTimeout(state.timer);
  const delay = jitteredDelay(Math.min(MAX_MS, BASE_MS * 2 ** state.attempts));
  state.attempts += 1;
  state.timer = setTimeout(() => {
    state.timer = undefined;
    if (isCurrent()) reload();
  }, delay);
  return true;
}
