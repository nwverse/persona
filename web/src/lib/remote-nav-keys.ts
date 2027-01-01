// Which key events are the six keys. Remotes, presenters and TV browsers send different names for the same button
// (docs in the RFC's key table); anything with a modifier, and anything an input method is composing, is not ours.
import type { RemoteKey } from "./remote-nav-model";

export interface KeyLike {
  key: string;
  code?: string;
  keyCode?: number;
  isComposing?: boolean;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}

const KEYS: Record<string, RemoteKey> = {
  ArrowUp: "up", ArrowDown: "down", ArrowLeft: "left", ArrowRight: "right",
  Enter: "confirm", Select: "confirm", Accept: "confirm",
  Escape: "back", BrowserBack: "back", GoBack: "back", Backspace: "back",
};
/** TV browsers that name no key: Back on webOS (461) and Tizen (10009). */
const CODES: Record<number, RemoteKey> = { 461: "back", 10009: "back" };

export function remoteKey(e: KeyLike): RemoteKey | null {
  if (e.isComposing || e.keyCode === 229 || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return null;
  if (Object.hasOwn(KEYS, e.key)) return KEYS[e.key]!;
  if (e.code === "NumpadEnter") return "confirm";
  return e.keyCode === undefined ? null : CODES[e.keyCode] ?? null;
}
