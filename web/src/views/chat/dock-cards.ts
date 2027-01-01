// How the cards above the composer fold and follow each other, for the cards, which load on demand.
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import type { Interaction } from "../../lib/types";
import { visibleShare, type CardFold, type NextWaiting } from "./dock";

/** The answered line's list, opened (card-stack.ts): it scrolls inside past a third of what is visible. */
export const ANSWERED_LIST_MAX = visibleShare(0.3, 220);

/** Whether the answered cards (their receipts) show above the composer: not while the cards are folded to one line
 *  (typing, or a short screen not opened), which is about the room the keyboard leaves. */
export function showsAnswered({ narrow, keyboard, open, short = false }: { narrow: boolean; keyboard: boolean; open: boolean; short?: boolean }): boolean {
  return !narrow || (!keyboard && (open || !short));
}

/**
 * Which of the cards waiting on you show in full: the first, at every width, the others behind it until its "2 / 6"
 * is tapped (`open`); on a narrow screen while the keyboard is up, or on a phone on its side (`short`) until tapped,
 * none: one line in their place.
 */
export function cardFold(count: number, { narrow, keyboard, open, short = false }: { narrow: boolean; keyboard: boolean; open: boolean; short?: boolean }): CardFold {
  if (count === 0) return { full: 0, summary: null };
  if (narrow && keyboard) return { full: 0, summary: { kind: "typing", count } };
  if (open) return { full: count, summary: null };
  if (narrow && short) return { full: 0, summary: { kind: "short", count } };
  return { full: 1, summary: null };
}

/** Authoritative cards other chats wait on you with (#4091): the same list "Overview"'s "Needs you" shows, this chat's taken out. */
export function nextWaiting(all: Interaction[], mid: string, sid: string): NextWaiting | null {
  const others = all.filter((ix) => !ix.mirror_of && (ix.machine_id !== mid || ix.session_id !== sid));
  return others.length ? { ix: others[0], count: others.length } : null;
}
