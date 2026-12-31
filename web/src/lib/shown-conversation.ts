// The conversation the page shows, for a side panel opened from it (docs/web/web.md "Side panels"). The conversation's
// own header tells it. A page without a conversation leaves the last one, so a panel beside it keeps what it shows.
import { useSyncExternalStore } from "react";
import type { UIConversation } from "./extension-wire";

/** `manager`: whose conversation it is (none: the default's), never sent. */
type Shown = { at: UIConversation; manager?: string };
let shown: Shown | null = null;
const listeners = new Set<() => void>();

/** `null`: the conversation shown is not one an extension is told about. */
export function setShownConversation(at: UIConversation | null, manager?: string) {
  shown = at && { at, manager };
  for (const listener of listeners) listener();
}

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
};
const read = () => shown;

/** Whoever tells an extension of it checks `manager` first: another manager's conversation is not its to know. */
export const useShownConversation = () => useSyncExternalStore(subscribe, read, read);
