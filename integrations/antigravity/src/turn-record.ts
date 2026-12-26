import { comparablePromptText } from "./prompt-session.js";
import type { TurnStep } from "./turn-lifecycle.js";

/** A message that went out with a turn. */
interface SentMessage { id?: string; text: string }

/** read: Antigravity took it. unread: it never did. unknown: nobody can say. */
export type Taken = "read" | "unread" | "unknown";

/** What Antigravity's record says about the messages of a turn that it answered as cancelled, in the order they went out.
 *  - recorded: the inputs in the record past the turn's start.
 *  - before: messages of the turn before that its own record did not have yet. Their late record says nothing about sent.
 *  - work: the turn showed words, a thought, a tool or a card. After a cut these can still come from the turn before.
 *  - settled: Antigravity is idle, and its record is complete.
 *  - afterCut: it began right after another turn was cut.
 *  A recorded input that reads like none of them stands for the first message without one: Antigravity can write a
 *  message another way than it was sent, and one it read must never come back. After a cut it can also be a late record. */
export function takenMessages(sent: readonly SentMessage[], recorded: readonly TurnStep[], { before = [], work = false, afterCut = false, settled = false }: {
  before?: readonly SentMessage[]; work?: boolean; afterCut?: boolean; settled?: boolean;
} = {}): Taken[] {
  const words = (message: SentMessage) => comparablePromptText(message.text);
  const left = recorded.map(step => ({ id: (step as { client_msg_id?: string }).client_msg_id, text: comparablePromptText(step.content) }));
  const take = (match: (step: { id?: string; text: string }) => boolean) => {
    const at = left.findIndex(match);
    return at >= 0 && left.splice(at, 1).length > 0;
  };
  const read = sent.map(message => !!message.id && take(step => step.id === message.id));
  for (const { id } of before) if (id) take(step => step.id === id);
  // The same words went out with both turns and one record is missing: it can be either's.
  const contested = new Set<string>();
  for (const message of [...before, ...sent]) {
    const text = words(message), sends = [...before, ...sent.filter((_, i) => !read[i])].filter(other => words(other) === text);
    const found = left.filter(step => !step.id && step.text === text).length;
    if (found && found < sends.length && before.some(other => words(other) === text)) contested.add(text);
  }
  sent.forEach((message, i) => { read[i] ||= !contested.has(words(message)) && take(step => !step.id && step.text === words(message)); });
  for (const message of before) take(step => !step.id && step.text === words(message));
  if (work && !afterCut && read.length) read[0] = true;
  let others = left.filter(step => !contested.has(step.text)).length;
  return sent.map((message, i) => {
    if (read[i]) return "read";
    if (others > 0 && others--) return afterCut ? "unknown" : "read";
    return !settled || contested.has(words(message)) || i === 0 && work ? "unknown" : "unread";
  });
}
