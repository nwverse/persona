// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "./feed";
import { dropAnswered, frontLaneAnswer, takeBack } from "./front-lane";
import { list, outboxKey, retryOutbox, write, type OutboxEntry } from "./outbox";

const notice = (front_lane: unknown, kind = "notice") => ({ id: "f1", conversation: "main", at: "2027-01-01T09:00:00Z", kind, body: { text: "You asked: q\n\na", front_lane } }) as FeedItem;
const entry = (id: string) => ({ id, text: "q", images: [], at: 1, state: "sent" }) as OutboxEntry;

describe("front lane answers", () => {
  afterEach(() => {
    write(outboxKey("m", "main"), []);
    vi.unstubAllGlobals();
  });

  it("reads a whole answer and nothing less", () => {
    const whole = { client_msg_id: "m1", said: "q", answer: "a" };
    expect(frontLaneAnswer(notice(whole))).toEqual(whole);
    expect(frontLaneAnswer(notice(undefined))).toBeUndefined();
    expect(frontLaneAnswer(notice({ ...whole, answer: "" }))).toBeUndefined();
    expect(frontLaneAnswer(notice({ said: "q", answer: "a" }))).toBeUndefined();
    expect(frontLaneAnswer(notice(whole, "routed"))).toBeUndefined();
  });

  it("knows one of two requests in a message", () => {
    expect(frontLaneAnswer(notice({ client_msg_id: "m1", part: 1, said: "q", answer: "a" }))?.part).toBe(1);
  });

  it("drops the sent message it answers, and no other", () => {
    const key = outboxKey("m", "main");
    write(key, [entry("m1"), entry("m2")]);
    dropAnswered("m", "main", "m1");
    dropAnswered("m", "main", "m3");
    expect(list(key).map((e) => e.id)).toEqual(["m2"]);
  });

  it("reads the lead a message went to, and a state it does not know as none", () => {
    const lead = { id: "lead-1", title: "Website", state: "waiting", waits: "busy" };
    const handed = { client_msg_id: "m1", said: "q", lead };
    expect(frontLaneAnswer(notice(handed))).toEqual({ ...handed, answer: "" });
    expect(frontLaneAnswer(notice({ ...handed, lead: { ...lead, state: "handed" } }))?.lead).toEqual({ ...lead, state: "handed", waits: undefined });
    expect(frontLaneAnswer(notice({ ...handed, lead: { ...lead, state: "later" } }))?.lead).toEqual({ ...lead, state: undefined, waits: undefined });
    expect(frontLaneAnswer(notice({ ...handed, lead: { title: "Website" } }))).toBeUndefined();
  });

  it("takes a message back as a new one that names it, and a retry names it too", async () => {
    const key = outboxKey("m", "main"), sent: Record<string, unknown>[] = [];
    const answers = [
      new Response(JSON.stringify({ error: "no", code: "not_sent", delivered: "none", retryable: false }), { status: 409, headers: { "Content-Type": "application/json" } }),
      new Response(JSON.stringify({ ok: true, delivered: "now" }), { headers: { "Content-Type": "application/json" } }),
    ];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (!String(url).endsWith("/messages")) return new Response("{}", { headers: { "Content-Type": "application/json" } });
      sent.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
      return answers.shift()!;
    }));
    const message = { client_msg_id: "m1", part: 1, said: "Move the button", answer: "", lead: { id: "lead-1", title: "Website", state: "waiting" as const } };
    const first = takeBack("m", "main", message);
    expect(await takeBack("m", "main", message)).toBe(false); // a second press
    expect(sent[0]).toMatchObject({ front_lane_back: "m1", front_lane_back_part: 1 });
    await first;
    expect(list(key)).toMatchObject([{ state: "failed", text: "Move the button", frontLaneBack: "m1" }]);
    write(key, list(key).map((e) => ({ ...e, inDoubt: undefined })));
    await retryOutbox("m", "main", list(key)[0].id);
    expect(sent).toHaveLength(2);
    for (const body of sent) expect(body).toMatchObject({ text: "Move the button", front_lane_back: "m1" });
    expect(sent[0].client_msg_id).not.toBe("m1");
  });

  it("leaves nothing behind when the lead has the message", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => new Response(JSON.stringify(String(url).endsWith("/messages") ? { ok: true, front_lane: "answer" } : {}), { headers: { "Content-Type": "application/json" } })));
    expect(await takeBack("m", "main", { client_msg_id: "m1", said: "q", answer: "", lead: { id: "lead-1", title: "Website" } })).toBe(true);
    expect(list(outboxKey("m", "main"))).toEqual([]);
  });
});
