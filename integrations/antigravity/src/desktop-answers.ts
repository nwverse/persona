// What becomes of an answer to a Desktop card that Desktop did not take: the card says so once more, then only to read.

/** `again`: the answer never left, so it can be given once more. `there`: only Desktop can take it now. */
export type Undelivered = "again" | "there";

interface Question {
  question: string;
}
interface Card {
  kind: string;
  plan?: string;
  questions?: Question[];
}
interface Reply {
  answers?: Record<string, unknown>;
}

const notices: Record<Undelivered, Record<string, string>> = {
  again: {
    en: "The last answer did not reach Antigravity Desktop. Please choose again.",
    zh: "上次的答复没送到 Antigravity 桌面版，请再选一次。",
    ja: "前回の回答は Antigravity デスクトップに届きませんでした。もう一度選んでください。",
  },
  there: {
    en: "Antigravity Desktop did not take the answer. Answer it in Antigravity Desktop on your computer.",
    zh: "Antigravity 桌面版没有接受这次答复。请在电脑上的 Antigravity 桌面版里回答。",
    ja: "Antigravity デスクトップは回答を受け付けませんでした。コンピューターの Antigravity デスクトップで回答してください。",
  },
};

export function undeliveredNotice(kind: Undelivered, locale = process.env.PERSONA_LANG || Intl.DateTimeFormat().resolvedOptions().locale): string {
  return notices[kind][locale.slice(0, 2).toLowerCase()] ?? notices[kind].en!;
}

/** What failing once more leaves of a request: one more try where nothing was sent, none where Desktop got the answer. */
export const afterFailure = (before: Undelivered | undefined, sent: boolean): Undelivered => (sent || before ? "there" : "again");

/**
 * The card for a request whose last answer Desktop did not take, saying so where its kind has room for it: only a
 * permission card shows a reason. `restore` gives a reply the words of the first card back, since a question is answered by its text.
 */
export function cardAfter<C extends Card>(card: C, state: Undelivered | undefined) {
  const same = <R extends Reply>(reply: R): R => reply;
  if (!state) return { card, restore: same };
  const note = undeliveredNotice(state);
  const locked = state === "there" ? { terminal_only: true } : {};
  const first = card.questions?.[0];
  if (card.kind === "question" && first) {
    const asked = `${note}\n${first.question}`;
    return {
      card: { ...card, ...locked, questions: [{ ...first, question: asked }, ...card.questions!.slice(1)] },
      restore: <R extends Reply>(reply: R): R => {
        if (!reply?.answers || !Object.hasOwn(reply.answers, asked)) return reply;
        const { [asked]: answer, ...rest } = reply.answers;
        return { ...reply, answers: { ...rest, [first.question]: answer } };
      },
    };
  }
  if (card.kind === "plan") return { card: { ...card, ...locked, plan: `> ${note}\n\n${card.plan ?? ""}` }, restore: same };
  return { card: { ...card, ...locked, reason: note }, restore: same };
}

/**
 * Whether a conversation that says it is running can still be waiting for this answer. Desktop keeps the whole turn
 * running while a step waits for the user, on the trajectory and the conversation alike. A card first seen while the
 * trajectory was at rest is not such a turn: there, running means that Desktop has moved on.
 */
export const heldByTurn = (runState: unknown, trajStatus: unknown, wasNonRunning: boolean): boolean =>
  runState === "RUN_STATE_RUNNING" && trajStatus === "CASCADE_RUN_STATUS_RUNNING" && !wasNonRunning;

/**
 * Whether Desktop took an answer it accepted without an error: it says so too for one it ignores. `waiting` reads the
 * step back, true while it still waits for this very request. Undefined when no read said either way.
 */
export async function answerTaken(waiting: () => Promise<boolean>, opts: { ms: number; everyMs: number; signal: AbortSignal }): Promise<boolean | undefined> {
  const end = performance.now() + opts.ms;
  let seen: boolean | undefined;
  while (!opts.signal.aborted) {
    try {
      if (!(await waiting())) return true;
      seen = false;
    } catch {
      seen = undefined; // Desktop did not answer: not a word on the step
    }
    if (performance.now() >= end) return seen;
    await new Promise((resolve) => setTimeout(resolve, opts.everyMs));
  }
  return undefined;
}
