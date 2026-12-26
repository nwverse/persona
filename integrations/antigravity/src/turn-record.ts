import { comparablePromptText } from "./prompt-session.js";
import type { TurnStep } from "./turn-lifecycle.js";

/** A message that went out with a turn. */
interface SentMessage { id?: string; text: string }

/** read: Antigravity took it. unread: it never did. unknown: nobody can say. */
export type Taken = "read" | "unread" | "unknown";

const flat = (text: string) => comparablePromptText(text).replace(/\s+/g, " ");
/** With its quote after it, or without its middle. */
const isRewritten = (text: string, sent: string) => {
  const parts = text.split(/ ?<truncated \d+ bytes> ?/);
  return text.startsWith(sent) || parts.length > 1 && parts.every(part => sent.includes(part));
};

/** What Antigravity's record says about the messages of a turn that it answered as cancelled, in the order they went out.
 *  - recorded: the inputs in the record past the turn's start.
 *  - before: messages of the turn before that its own record did not have yet. Their late record says nothing about sent.
 *    Undefined: a turn was cut just before, and nobody knows what of it is still to come.
 *  - work: "sure": the turn showed words, a thought, a tool or a card. Anything else: a sign that can be the cut turn's.
 *  - settled: Antigravity is idle, and its record is complete.
 *  Antigravity can write a message another way than it was sent: with its quotes after it, or without the middle of a long
 *  one. An input that reads like that is the message, unless a late record can still come. Any other one leaves it open:
 *  what may have been read must never go out again. */
export function takenMessages(sent: readonly SentMessage[], recorded: readonly TurnStep[], { before, work, settled }: {
  before?: readonly SentMessage[]; work?: unknown; settled?: unknown;
} = {}): Taken[] {
  const words = (message: SentMessage) => comparablePromptText(message.text), earlier = before ?? [];
  const left = recorded.map(step => ({ id: (step as { client_msg_id?: string }).client_msg_id, text: comparablePromptText(step.content) }));
  const take = (match: (step: { id?: string; text: string }) => boolean) => {
    const at = left.findIndex(match);
    return at >= 0 && left.splice(at, 1).length > 0;
  };
  const byId = ({ id }: SentMessage) => !!id && take(step => step.id === id);
  const read = sent.map(byId), late = earlier.map(byId);
  // The same words went out with both turns and one record is missing: it can be either's.
  const contested = new Set<string>();
  for (const text of new Set(earlier.map(words))) {
    const sends = [...earlier.filter((_, i) => !late[i]), ...sent.filter((_, i) => !read[i])].filter(other => words(other) === text);
    const found = left.filter(step => !step.id && step.text === text).length;
    if (found && found < sends.length) contested.add(text);
  }
  const byWords = (message: SentMessage) => !contested.has(words(message)) && take(step => !step.id && step.text === words(message));
  sent.forEach((message, i) => { read[i] ||= byWords(message); });
  earlier.forEach((message, i) => { late[i] ||= byWords(message); });
  if (work === "sure" && read.length) read[0] = true;
  const others = left.filter(step => !contested.has(step.text));
  return sent.map((message, i) => {
    if (read[i]) return "read";
    const other = others.shift(), one = flat(message.text);
    if (other) return before && late.every(Boolean) && one && isRewritten(flat(other.text), one) ? "read" : "unknown";
    return !settled || contested.has(words(message)) || i === 0 && work ? "unknown" : "unread";
  });
}
