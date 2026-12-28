// Tiny first-screen-safe recovery flag bus (#45541). The timers and classification live in lazy modules; the tray and
// the Agents page subscribe here, so neither the store nor SessionList carries recovery state in its snapshot.
export const todosRecoveryKey = {};
const flags = new Map<object, boolean>();
const listeners = new Map<object, Set<() => void>>();

export function setRecoveryFlag(key: object, value: boolean): void {
  if (flags.get(key) === value) return;
  flags.set(key, value);
  listeners.get(key)?.forEach((listener) => listener());
}

export function getRecoveryFlag(key: object): boolean {
  return flags.get(key) === true;
}

export function subscribeRecoveryFlag(key: object, listener: () => void): () => void {
  let set = listeners.get(key);
  if (!set) {
    set = new Set();
    listeners.set(key, set);
  }
  set.add(listener);
  return () => set!.delete(listener);
}
