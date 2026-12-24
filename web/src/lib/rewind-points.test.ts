import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { evaluateRewindPoint, previewRewind, rewindToPoint, rewindTurns, type RewindPoint, type RewindPointInput } from "./rewind-points";
import type { Item } from "./types";

const fixture = JSON.parse(readFileSync(resolve(__dirname, "../../../spec/fixtures/rewind-edit/rewind_points.json"), "utf8")) as {
  version: number;
  cases: { name: string; input: RewindPointInput; expected: RewindPoint }[];
};

describe("spec/fixtures/rewind-edit/rewind_points.json", () => {
  it("is version 1", () => {
    expect(fixture.version).toBe(1);
    expect(fixture.cases.length).toBeGreaterThanOrEqual(20);
  });
  for (const tc of fixture.cases) it(tc.name, () => expect(evaluateRewindPoint(tc.input)).toEqual(tc.expected));
});

const item = (id: string, seq: number, over: Partial<Item>): Item => ({ id, seq, role: "user", kind: "text", ts: "2026-12-24T08:00:00Z", ...over }) as Item;

describe("rewindTurns", () => {
  it("lists every turn whoever started it, with its source, a line of words and the reply before it", () => {
    const turns = rewindTurns([
      item("u1#0", 1, { text: "first\nquestion" }),
      item("a1#0", 2, { role: "assistant", text: "an answer" }),
      item("u2#0", 3, { text: "raw words for the model", source: { kind: "supervision", title: "Fix the build" } }),
      item("a2#0", 4, { role: "assistant", text: "done" }),
      item("u3#0", 5, { text: "please look", source: { kind: "conversation", title: "Other", conversation_id: "c2" } }),
      item("u4#0", 6, { text: "daily", source: { kind: "patrol", title: "Morning check" } }),
      item("n1#0", 7, { role: "system", kind: "notice", text: "Build finished", wake: true }),
      item("t1#0", 8, { role: "user", kind: "tool_result", text: "ok" }),
    ]);
    expect(turns.map((x) => [x.id, x.source, x.preview, x.replyBefore])).toEqual([
      ["u1#0", "you", "first question", undefined],
      ["u2#0", "supervision", "Fix the build", "a1#0"],
      ["u3#0", "conversation", "please look", "a2#0"],
      ["u4#0", "scheduled", "Morning check", "a2#0"],
      ["n1#0", "background", "Build finished", "a2#0"],
    ]);
    expect(turns.filter((x) => x.text).map((x) => x.id)).toEqual(["u1#0"]);
  });

  it("starts no turn at a message taken in midway or taken back, and keeps the blocks of one message together", () => {
    const turns = rewindTurns([
      item("u1#0", 1, { kind: "image" }),
      item("u1#1", 1, { text: "with a picture" }),
      item("q#0", 2, { text: "typed while it worked", queued: true }),
      item("w#0", 3, { text: "taken back", withdrawn: true }),
    ]);
    expect(turns.map((x) => [x.id, x.preview, x.text, x.item.image_only])).toEqual([["u1#1", "with a picture", "with a picture", false]]);
  });
});

describe("the calls", () => {
  afterEach(() => vi.unstubAllGlobals());
  const capture = (status = 200, body: unknown = {}) => {
    const sent: { url: string; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit) => {
      sent.push({ url: String(url), body: JSON.parse(String(init.body)) as Record<string, unknown> });
      return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    }));
    return sent;
  };

  it("asks for a preview with a value an older hub refuses, never with a field it would skip", async () => {
    const sent = capture(200, { target_item_id: "u2#0", turns: 1 });
    await previewRewind("m1", "s1", "u2#0");
    expect(sent[0].body).toEqual({ target_item_id: "u2#0", restore: "preview" });
  });

  it("names the point by its id alone and asks to stop only a running turn", async () => {
    const sent = capture();
    await rewindToPoint("m1", "s1", "u2#0", { stop: false, history: "h1" });
    await rewindToPoint("m1", "s1", "u2#0", { stop: true });
    expect(sent.map((s) => s.body)).toEqual([
      { target_item_id: "u2#0", restore: "conversation", reason: "rewind", expected_history: "h1" },
      { target_item_id: "u2#0", restore: "conversation", reason: "rewind", stop: true },
    ]);
  });

  it("says that the chat changed when the point moved or a turn began", async () => {
    capture(409, { code: "rewind_busy", error: "busy" });
    await expect(rewindToPoint("m1", "s1", "u2#0", { stop: false })).rejects.toThrow(t("chat-rewind-list.error_changed"));
  });
});
