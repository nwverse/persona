// A call pressed where there is no conversation yet (docs/assistant/voice.md 6.14, docs/web/web.md "Voice chat"): the
// new-conversation page, and the main page before there is a main conversation. The press makes the call's audio (a
// browser starts audio only from a gesture), the page opens the conversation (core `starter.trailingAction` `open`) and
// moves to it, and the conversation's page starts the call with that audio once it can (lib/voice-request.ts, taken in
// chat/VoiceParts.tsx). The request is made when the conversation is open, for DIALING_TAKE_MS from then: however long
// opening it took, the conversation's page gets its full time. "Calling…" shows from the press: on the
// new-conversation page while the conversation opens, then over the conversation's composer until its call starts.
// One at a time: a new press, Cancel, a refused start or the time running out ends the one before.
import { useSyncExternalStore } from "react";
import { requestVoiceCall, takeVoiceCall } from "../../lib/voice-request";
import { closeContexts, openContexts, type VoiceContexts } from "./audio-contexts";
import { DEFAULT_OUTPUT_RATE } from "./wire";

/** How long the conversation's page has to start the call once the conversation is open: more than a hand-off's usual
 *  20 s (lib/voice-request.ts), since that page still has to read the new conversation's row. */
export const DIALING_TAKE_MS = 30_000;

/** A call on its way to a conversation being opened for it. */
export interface Dialing {
  /** Who it calls, in words. */
  label: string;
  /** The conversation, once it is open (the page has moved to it). */
  mid?: string;
  sid?: string;
  /** When it was pressed (ms). */
  since: number;
  contexts: VoiceContexts;
}

let dialing: Dialing | null = null;
let timer: ReturnType<typeof setTimeout> | undefined;
const listeners = new Set<() => void>();

function set(next: Dialing | null, close: boolean) {
  clearTimeout(timer);
  if (close && dialing && dialing.contexts !== next?.contexts) closeContexts(dialing.contexts);
  dialing = next;
  listeners.forEach((l) => l());
}

/** Starts a call to a conversation `open` makes, inside the click: its audio now, Calling… until its page takes it. */
export function dial(label: string, open: (wanted: () => boolean) => Promise<{ machine_id: string; session_id: string } | null>, contexts = () => openContexts(DEFAULT_OUTPUT_RATE)): Dialing {
  const d: Dialing = { label, since: Date.now(), contexts: contexts() };
  set(d, true);
  open(() => dialing === d).then(
    (c) => (c && dialing === d ? opened(d, c.machine_id, c.session_id) : hangUp(d)),
    () => hangUp(d),
  );
  return d;
}

function opened(d: Dialing, mid: string, sid: string) {
  const next = { ...d, mid, sid };
  set(next, false);
  requestVoiceCall(mid, sid, DIALING_TAKE_MS);
  timer = setTimeout(() => hangUp(next), DIALING_TAKE_MS);
}

/** Ends the call on its way (Cancel, or `d` is done with): its audio is closed, Calling… goes, and its request is
 *  taken back, so its page does not start it later. */
export function hangUp(d: Dialing | null = dialing): void {
  if (!d || d !== dialing) return;
  if (d.sid) takeVoiceCall(d.mid!, d.sid);
  set(null, true);
}

/** The page of conversation mid/sid starts its call: the audio the press made, which the call owns from now on
 *  (undefined when no call was pressed for it). */
export function takeDialing(mid: string, sid: string): VoiceContexts | undefined {
  const d = dialing;
  if (!d || d.mid !== mid || d.sid !== sid) return undefined;
  set(null, false);
  return d.contexts;
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => void listeners.delete(l);
}

/** The call on its way that this page shows: the new-conversation page's (no `sid`) while its conversation opens, or
 *  conversation mid/sid's until its call starts. */
export function useDialing(mid?: string, sid?: string): Dialing | null {
  const get = () => (dialing && (sid ? dialing.mid === mid && dialing.sid === sid : !dialing.sid) ? dialing : null);
  return useSyncExternalStore(subscribe, get, get);
}
