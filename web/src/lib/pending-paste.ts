// The command Put in terminal (docs/web/web.md "Put in terminal") carries to the Terminal page: set by the chat's button
// just before it opens `/shell/<machine>/<terminal id>`, taken by that page once it has control of the shell
// (views/terminal/pending-paste.ts). In memory only, one at a time: a command is never written to storage, a reload
// forgets it, and a newer one replaces it.

export interface PendingPaste {
  mid: string;
  /** The terminal it goes into ("pane:<pane>"). */
  id: string;
  text: string;
  lines: number;
  /** When it was set (Date.now()); one never taken goes after PENDING_MS. */
  at: number;
}

/** A command the page never took (the user went elsewhere before it opened) is not typed later. */
export const PENDING_MS = 60_000;

let pending: PendingPaste | null = null;
const listeners = new Set<() => void>();
const changed = () => listeners.forEach((l) => l());

export function setPendingPaste(p: PendingPaste): void {
  pending = p;
  changed();
}

/** The command waiting for this terminal, if any (the same object until it changes). */
export function pendingPasteFor(mid: string | undefined, id: string | undefined, now = Date.now()): PendingPaste | null {
  if (!pending || pending.mid !== mid || pending.id !== id || now - pending.at > PENDING_MS) return null;
  return pending;
}

/** Takes it: true for the one caller that does (it is typed or copied once). */
export function takePendingPaste(p: PendingPaste): boolean {
  if (pending !== p) return false;
  pending = null;
  changed();
  return true;
}

export function subscribePendingPaste(l: () => void): () => void {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}
