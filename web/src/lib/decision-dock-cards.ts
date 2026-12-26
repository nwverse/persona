// What the decision dock shows and remembers (views/assistant/decision-dock.tsx, DecisionPager.tsx). It loads after the first
// screen; which cards a conversation has, and what a card is called, is in decision-pager.ts, which the first screen reads.
import { decisionKey, type DecisionCard } from "./decision-pager";
import { byTime } from "./times";
import type { Interaction } from "./types";

// Cards whose dock was actually shown in this browser, newest first. Re-entering a conversation keeps a run whose
// keys are all here folded instead of popping it open again. This is presentation memory, never decision state.
export const DECISION_SHOWN_STORAGE_KEY = "persona.decisionShown.v1";
export const DECISION_SHOWN_LIMIT = 200;

type ShownDecision = { conversation: string; key: string };

function decisionStorage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

function shownEntries(store?: Storage): ShownDecision[] {
  try {
    const raw = (store ?? decisionStorage())?.getItem(DECISION_SHOWN_STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.flatMap((entry) => {
      if (!entry || typeof entry !== "object") return [];
      const { conversation, key } = entry as Record<string, unknown>;
      return typeof conversation === "string" && conversation && typeof key === "string" && key
        ? [{ conversation, key }]
        : [];
    });
  } catch {
    return [];
  }
}

export function shownDecisionKeys(conversation: string, store?: Storage): ReadonlySet<string> {
  if (!conversation) return new Set();
  return new Set(shownEntries(store).filter((entry) => entry.conversation === conversation).map((entry) => entry.key));
}

export function rememberDecisionShown(conversation: string, key: string, store?: Storage): void {
  if (!conversation || !key) return;
  const target = store ?? decisionStorage();
  if (!target) return;
  const entries = shownEntries(target);
  const next = [{ conversation, key },
    ...entries.filter((entry) => entry.conversation !== conversation || entry.key !== key)].slice(0, DECISION_SHOWN_LIMIT);
  try {
    target.setItem(DECISION_SHOWN_STORAGE_KEY, JSON.stringify(next));
  } catch {
    // Private mode, a full quota or blocked storage only loses this convenience memory.
  }
}

/** Keep the conversation's blocking cards in their incoming order, then show the tasks' oldest cards. */
export function decisionCards(own: readonly Interaction[], tasks: readonly DecisionCard[]): DecisionCard[] {
  const seen = new Set<string>();
  const cards = [...own.map((interaction) => ({ interaction })),
    ...[...tasks].sort((a, b) => byTime(a.interaction.created_at, b.interaction.created_at))];
  return cards.filter(({ interaction }) => {
    const key = decisionKey(interaction);
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

export function decisionPosition(keys: readonly string[], current: string | undefined, previous: number): number {
  const stillThere = current === undefined ? -1 : keys.indexOf(current);
  return stillThere >= 0 ? stillThere : Math.min(Math.max(previous, 0), keys.length - 1);
}

export function decisionDots(count: number, current: number): number[] {
  const size = Math.min(7, count);
  const first = Math.min(Math.max(current - 3, 0), count - size);
  return Array.from({ length: size }, (_, offset) => first + offset);
}
