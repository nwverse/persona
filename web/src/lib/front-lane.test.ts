// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import type { FeedItem } from "./feed";
import { dropAnswered, frontLaneAnswer } from "./front-lane";
import { list, outboxKey, write, type OutboxEntry } from "./outbox";

const notice = (front_lane: unknown, kind = "notice") => ({ id: "f1", conversation: "main", at: "2027-01-01T09:00:00Z", kind, body: { text: "You asked: q\n\na", front_lane } }) as FeedItem;
const entry = (id: string) => ({ id, text: "q", images: [], at: 1, state: "sent" }) as OutboxEntry;

describe("front lane answers", () => {
  afterEach(() => write(outboxKey("m", "main"), []));

  it("reads a whole answer and nothing less", () => {
    const whole = { client_msg_id: "m1", said: "q", answer: "a" };
    expect(frontLaneAnswer(notice(whole))).toEqual(whole);
    expect(frontLaneAnswer(notice(undefined))).toBeUndefined();
    expect(frontLaneAnswer(notice({ ...whole, answer: "" }))).toBeUndefined();
    expect(frontLaneAnswer(notice({ said: "q", answer: "a" }))).toBeUndefined();
    expect(frontLaneAnswer(notice(whole, "routed"))).toBeUndefined();
  });

  it("drops the sent message it answers, and no other", () => {
    const key = outboxKey("m", "main");
    write(key, [entry("m1"), entry("m2")]);
    dropAnswered("m", "main", "m1");
    dropAnswered("m", "main", "m3");
    expect(list(key).map((e) => e.id)).toEqual(["m2"]);
  });
});
