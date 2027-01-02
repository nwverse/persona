// The front lane (#52083): a message to a busy main conversation that Persona answered beside it, or handed to a direction's
// lead. The message is not in the transcript. The conversation's feed has it, with what became of it, in one notice.
import type { FeedItem } from "./feed";
import { forgetOutgoing, list, outboxKey, write, type OutboxEntry } from "./outbox";
import { queueToSession } from "./outbox-ask";

/** waiting: the lead did not take it yet. returned: the main chat got it instead. refused: the lead cannot take it, and the
 *  main chat has the words. */
const LEAD_STATES = ["waiting", "handed", "answered", "returned", "refused"] as const;

export interface FrontLaneLead {
  id: string;
  title: string;
  state?: (typeof LEAD_STATES)[number];
  waits?: "busy" | "offline";
}

export interface FrontLaneAnswer {
  client_msg_id: string;
  /** Set when the message held two requests and something else has the first: `said` is then one of them, and the message
   *  itself goes on with the rest. */
  part?: number;
  said: string;
  answer: string;
  lead?: FrontLaneLead;
}

function leadOf(value: unknown): FrontLaneLead | undefined {
  const it = value as Partial<FrontLaneLead> | undefined;
  if (!it || typeof it.id !== "string" || !it.id || typeof it.title !== "string") return undefined;
  const state = LEAD_STATES.find((s) => s === it.state);
  return { id: it.id, title: it.title, state, waits: state === "waiting" && (it.waits === "busy" || it.waits === "offline") ? it.waits : undefined };
}

/** The message a notice carries, and its answer or the lead it went to; undefined for any other item. */
export function frontLaneAnswer(item: FeedItem): FrontLaneAnswer | undefined {
  const it = item.kind === "notice" ? (item.body?.front_lane as Partial<FrontLaneAnswer> | undefined) : undefined;
  if (!it || typeof it.client_msg_id !== "string" || typeof it.said !== "string") return undefined;
  const lead = leadOf(it.lead), answer = typeof it.answer === "string" ? it.answer : "";
  return answer || lead ? { client_msg_id: it.client_msg_id, part: it.part || undefined, said: it.said, answer, lead } : undefined;
}

/** Drops a sent message that the feed has, whether or not the page heard how its send ended. */
export function dropAnswered(mid: string, sid: string, id: string) {
  const key = outboxKey(mid, sid);
  forgetOutgoing(key, id);
  if (list(key).some((e) => e.id === id)) write(key, list(key).filter((e) => e.id !== id));
}

/** Whether an outbox has this message, or this one of its two requests, on its way back to the main chat. */
export const goingBack = (entries: readonly OutboxEntry[] | undefined, a: Pick<FrontLaneAnswer, "client_msg_id" | "part">): boolean =>
  Boolean(entries?.some((e) => e.frontLaneBack === a.client_msg_id && e.frontLaneBackPart === a.part));

/** Sends the message to the main chat after all, unless its lead has it by now. It is an ordinary message of its own from
 *  here, so a failure keeps its words, with Retry. */
export function takeBack(mid: string, sid: string, a: FrontLaneAnswer): Promise<boolean> {
  if (goingBack(list(outboxKey(mid, sid)), a)) return Promise.resolve(false);
  return queueToSession(mid, sid, { text: a.said }, { frontLaneBack: a.client_msg_id, frontLaneBackPart: a.part }).sent;
}
