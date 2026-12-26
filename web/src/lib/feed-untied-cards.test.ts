import { describe, expect, it } from "vitest";
import { displayLines, type FeedItem } from "./feed";
import { chatLines } from "./turns";
import type { Item } from "./types";

function msgItem(id: string, seq: number, role: "user" | "assistant", text: string, ts: string): Item {
  return {
    id,
    seq,
    role,
    kind: "text",
    text,
    ts,
    causal_seq: seq,
    causal_epoch: 1,
  } as Item;
}

function untiedCard(id: string, causalSeq: number, at: string): FeedItem {
  return {
    id,
    conversation: "conv-u7-untied",
    kind: "task_note",
    at,
    body: { text: `card-${id}` },
    causal_seq: causalSeq,
    causal_epoch: 1,
  } as unknown as FeedItem;
}

describe("displayLines with untied causal cards", () => {
  it("keeps task/supervision cards without after_item_id in their own turn instead of sinking them below newer messages", () => {
    const items = [
      msgItem("u1", 1, "user", "turn 1 question", "2026-12-26T10:00:00Z"),
      msgItem("a1", 2, "assistant", "turn 1 answer", "2026-12-26T10:00:10Z"),
      msgItem("u2", 3, "user", "turn 2 question", "2026-12-26T10:05:00Z"),
      msgItem("a2", 4, "assistant", "turn 2 answer", "2026-12-26T10:05:10Z"),
    ];
    const card = untiedCard("c1", 50, "2026-12-26T10:00:15Z");
    const out = displayLines(chatLines(items), [card], Date.parse("2026-12-26T09:59:00Z"), {
      items,
      conversation: "conv-u7-untied",
      settled: true,
      hasMore: false,
    }).filter((row) => row.kind !== "day");

    expect(out.map((row) => (row.kind === "feed" ? `feed-${row.item.id}` : row.kind))).toEqual([
      "chat",
      "feed-c1",
      "chat",
    ]);
  });

  it("does not leak untied cards older than the loaded transcript window (from)", () => {
    const items = [
      msgItem("u2", 3, "user", "turn 2 question", "2026-12-26T10:05:00Z"),
      msgItem("a2", 4, "assistant", "turn 2 answer", "2026-12-26T10:05:10Z"),
    ];
    const oldCard = untiedCard("c-old", 10, "2026-12-26T09:00:00Z");
    const out = displayLines(chatLines(items), [oldCard], Date.parse("2026-12-26T10:05:00Z"), {
      items,
      conversation: "conv-u7-untied",
      settled: true,
      hasMore: true,
    }).filter((row) => row.kind !== "day");

    expect(out.filter((row) => row.kind === "feed")).toEqual([]);
  });
});
