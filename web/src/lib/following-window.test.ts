import { describe, expect, it } from "vitest";
import { followingWindowStart } from "./following-window";
import type { Item } from "./types";

const item = (id: string, seq: number, patch: Partial<Item> = {}): Item => ({
  id, seq, role: "assistant", kind: "text", text: id, ...patch,
});
const wakeInput = (id: string, seq: number, patch: Partial<Item> = {}): Item => ({
  ...item(id, seq, { role: "user", kind: "text", text: id, wake: true, ...patch }),
});
const userInput = (id: string, seq: number): Item => item(id, seq, { role: "user", kind: "text", text: id });
const emptyExpanded = new Map<string, { seq: number; through_seq: number } | undefined>();

describe("followingWindowStart viewport and turn boundaries", () => {
  it("trims a wake-heavy chat at whole wake round boundaries instead of a mid-turn hard cut", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 47; turn++) {
      const seq = turn * 3 + 1;
      rows.push(wakeInput(`wake-${turn}`, seq));
      rows.push(item(`tool-${turn}`, seq + 1, { kind: "tool_use", tool_name: "Read" }));
      rows.push(item(`reply-${turn}`, seq + 2));
    }
    const start = followingWindowStart(rows, emptyExpanded);
    expect(start).toBeGreaterThan(0);
    expect(start % 3).toBe(0);
    expect(rows[start].wake).toBe(true);
    expect(rows.length - start).toBeGreaterThanOrEqual(64);
    // A hard cut at rows.length - 128 would have started inside a wake round.
    expect(start).not.toBe(rows.length - 128);
  });

  it("treats a system wake notice as a turn boundary", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 47; turn++) {
      const seq = turn * 3 + 1;
      rows.push(item(`wake-notice-${turn}`, seq, { role: "system", kind: "notice", wake: true }));
      rows.push(item(`tool-${turn}`, seq + 1, { kind: "tool_use", tool_name: "Read" }));
      rows.push(item(`reply-${turn}`, seq + 2));
    }
    const start = followingWindowStart(rows, emptyExpanded);
    expect(start).toBeGreaterThan(0);
    expect(start % 3).toBe(0);
    expect(rows[start].wake).toBe(true);
    expect(rows[start].role).toBe("system");
  });

  it("treats supervision and background rounds as safe turn boundaries", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 45; turn++) {
      const seq = turn * 3 + 1;
      rows.push(wakeInput(`sup-${turn}`, seq, {
        source: { kind: "supervision" },
        injected: { kind: "system", state: "supervise", line: "Supervision" },
      }));
      rows.push(item(`step-${turn}`, seq + 1, { kind: "thinking", text: "checking" }));
      rows.push(item(`done-${turn}`, seq + 2));
    }
    const start = followingWindowStart(rows, emptyExpanded, () => undefined);
    expect(start).toBeGreaterThan(0);
    expect(start % 3).toBe(0);
    expect(rows[start].source?.kind).toBe("supervision");
  });

  it("falls back to turn counting when viewsDown cannot measure grouped rows", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 80; turn++) {
      const seq = turn * 2 + 1;
      rows.push(userInput(`ask-${turn}`, seq));
      rows.push(item(`say-${turn}`, seq));
    }
    const start = followingWindowStart(rows, emptyExpanded, () => undefined);
    expect(start).toBeGreaterThan(0);
    expect(start % 2).toBe(0);
    expect(rows[start].role).toBe("user");
  });

  it("never trims while rendered content is below 2.5 viewport heights", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 80; turn++) {
      rows.push(userInput(`ask-${turn}`, turn * 2 + 1));
      rows.push(item(`say-${turn}`, turn * 2 + 1));
    }
    // 1600 px of content in an 800 px viewport is only 2 screens, below the 2.5-screen floor.
    expect(followingWindowStart(rows, emptyExpanded, undefined, { contentHeight: 1600, viewportHeight: 800 })).toBe(0);
    expect(followingWindowStart(rows, emptyExpanded, undefined, { contentHeight: 1999, viewportHeight: 800 })).toBe(0);
    expect(followingWindowStart(rows, emptyExpanded, undefined, { contentHeight: 4000, viewportHeight: 800 })).toBeGreaterThan(0);
  });

  it("keeps a tail of at least two viewport heights when the default window would under-fill", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 70; turn++) {
      rows.push(userInput(`ask-${turn}`, turn * 2 + 1));
      rows.push(item(`say-${turn}`, turn * 2 + 1));
    }
    // At 2000 px content over 140 rows the average row is ~14.3 px; the old 64-row window (~914 px) would drop
    // below 2 x 800. The trim must keep enough rows to cover two viewport heights instead.
    const start = followingWindowStart(rows, emptyExpanded, undefined, { contentHeight: 2000, viewportHeight: 800 });
    expect(start).toBeGreaterThan(0);
    const tail = rows.length - start;
    expect(tail).toBeGreaterThanOrEqual(128);
    expect(2000 * tail / rows.length).toBeGreaterThanOrEqual(1600);
  });

  it("raises the hard-cut item floor for a tool-heavy single turn so it never trims away the screen", () => {
    const rows = Array.from({ length: 300 }, (_, index) => item(`step-${index}`, index + 1, {
      kind: "tool_use", tool_name: "Read",
    }));
    // No turn boundary exists; the hard cut keeps enough rows to cover two viewport heights (160 of 300 rows).
    const start = followingWindowStart(rows, emptyExpanded, undefined, { contentHeight: 3000, viewportHeight: 800 });
    expect(start).toBeGreaterThan(0);
    expect(rows.length - start).toBeGreaterThanOrEqual(160);
    expect(rows.length - start).toBeGreaterThan(128);
  });
});
