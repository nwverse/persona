import { sameManager, shownManager } from "./manager-choice";
import { localUILabEnabled, uiLabStorageKey, type UILabId } from "./labs-catalog";
import type { AssistantInfo } from "./types";

let readProfile: () => AssistantInfo | null = () => null;
let subscribeProfile: (listener: () => void) => () => void = () => () => {};

// Feature code and the device-local fallbacks can load independently of the app store.
export function bindUILabProfile(read: typeof readProfile, subscribe: typeof subscribeProfile) {
  readProfile = read;
  subscribeProfile = subscribe;
}

export function uiLabPreference(id: UILabId) {
  const key = uiLabStorageKey(id);
  const listeners = new Set<() => void>();
  const read = () => {
    const assistant = readProfile();
    const saved = assistant && sameManager(assistant.manager, shownManager()) ? assistant[id] : undefined;
    return saved ?? localUILabEnabled(id);
  };
  const subscribeLocal = (listener: () => void) => {
    listeners.add(listener);
    const storage = (event: StorageEvent) => {
      if (event.key === key || event.key === null) listener();
    };
    window.addEventListener("storage", storage);
    return () => {
      listeners.delete(listener);
      window.removeEventListener("storage", storage);
    };
  };
  return {
    read,
    writeLocal(on: boolean): boolean {
      try {
        if (on) localStorage.setItem(key, "1");
        else localStorage.removeItem(key);
        if (localStorage.getItem(key) !== (on ? "1" : null)) return false;
      } catch {
        return false;
      }
      listeners.forEach((listener) => listener());
      return true;
    },
    subscribeLocal,
    subscribe(listener: () => void) {
      let previous = read();
      const stopHub = subscribeProfile(() => {
        const current = read();
        if (current !== previous) {
          previous = current;
          listener();
        }
      });
      const stopLocal = subscribeLocal(() => {
        previous = read();
        listener();
      });
      return () => { stopHub(); stopLocal(); };
    },
  };
}
