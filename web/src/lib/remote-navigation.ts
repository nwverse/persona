// Whether the six-key remote control mode is on (Settings › Labs › Remote control). Local to this browser, off by
// default: the remote is paired with this screen, which the hub cannot see. app-after-render.ts reads it after the first
// screen and loads this and remote-nav-controller.ts only when it is on; nothing else changes while it is off.
import { storePreference, subscribePreference } from "./labs";

export const REMOTE_NAVIGATION_KEY = "persona.labs.remote_navigation";

const listeners = new Set<() => void>();

export function remoteNavigationLab(): boolean {
  try {
    return localStorage.getItem(REMOTE_NAVIGATION_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeRemoteNavigationLab(on: boolean | null): boolean {
  const saved = storePreference(REMOTE_NAVIGATION_KEY, on ? "1" : null, listeners);
  if (saved && on) startRemoteNavigation();
  return saved;
}

export function subscribeRemoteNavigationLab(listener: () => void): () => void {
  return subscribePreference(REMOTE_NAVIGATION_KEY, listeners, listener);
}

let started = false;

/** Loads the mode while it is on and takes it away when it is turned off, here or in another tab. Called once the app is
 *  drawn when the switch is already on, and by the switch itself. */
export function startRemoteNavigation(): void {
  if (started) return;
  started = true;
  let stop: (() => void) | null = null;
  let turn = 0;
  const sync = () => {
    const mine = ++turn;
    if (!remoteNavigationLab()) {
      stop?.();
      stop = null;
    } else if (!stop) {
      void import("./remote-nav-controller").then((m) => {
        if (mine === turn && !stop) stop = m.startRemote();
      }).catch(() => {});
    }
  };
  subscribeRemoteNavigationLab(sync);
  sync();
}
