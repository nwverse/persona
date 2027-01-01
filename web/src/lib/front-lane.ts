// The front lane (#52083): a message to a busy main conversation that Persona answered beside it. Neither the message nor
// the answer is in the transcript. The conversation's feed has both, in one notice.
import type { FeedItem } from "./feed";
import { forgetOutgoing, list, outboxKey, write } from "./outbox";

export interface FrontLaneAnswer {
  client_msg_id: string;
  said: string;
  answer: string;
}

/** The message and answer a notice carries; undefined for any other item. */
export function frontLaneAnswer(item: FeedItem): FrontLaneAnswer | undefined {
  const it = item.kind === "notice" ? (item.body?.front_lane as Partial<FrontLaneAnswer> | undefined) : undefined;
  return it && typeof it.client_msg_id === "string" && typeof it.said === "string" && typeof it.answer === "string" && it.answer
    ? { client_msg_id: it.client_msg_id, said: it.said, answer: it.answer }
    : undefined;
}

/** Drops a sent message whose answer the feed has, whether or not the page heard how its send ended. */
export function dropAnswered(mid: string, sid: string, id: string) {
  const key = outboxKey(mid, sid);
  forgetOutgoing(key, id);
  if (list(key).some((e) => e.id === id)) write(key, list(key).filter((e) => e.id !== id));
}
