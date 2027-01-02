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

  it("measures system wake-notice boundaries instead of failing closed on wake-only histories", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 70; turn++) {
      const seq = turn * 3 + 1;
      rows.push(item(`wake-notice-${turn}`, seq, { role: "system", kind: "notice", wake: true }));
      rows.push(item(`tool-${turn}`, seq + 1, { kind: "tool_use", tool_name: "Read" }));
      rows.push(item(`reply-${turn}`, seq + 2));
    }
    const down: Record<string, number> = { "wake-notice-30": 1, "wake-notice-69": 3 };
    const start = followingWindowStart(rows, emptyExpanded, (block) => down[block], {
      contentHeight: 4200, viewportHeight: 800, viewUnit: 1400,
    });
    expect(start).toBe(90);
    expect(rows[start].wake).toBe(true);
    expect(rows[start].role).toBe("system");
  });

  it("skips cuts inside a large folded group and keeps the group start without quadratic scans", () => {
    const rows: Item[] = [];
    for (let i = 0; i < 70; i++) rows.push(item(`prefix-${i}`, i + 1));
    for (let turn = 0; turn < 600; turn++) {
      const seq = 100 + turn * 2;
      rows.push(userInput(`fold-ask-${turn}`, seq));
      rows.push(item(`fold-say-${turn}`, seq));
    }
    rows.push(userInput("newest", 2000));
    const down: Record<string, number> = { newest: 2 };
    for (let turn = 0; turn < 600; turn++) down[`fold-ask-${turn}`] = 1;
    const start = followingWindowStart(rows, emptyExpanded, (block) => down[block], {
      contentHeight: 4200, viewportHeight: 800, viewUnit: 1400,
    });
    expect(start).toBe(70);
    expect(rows[start].id).toBe("fold-ask-0");
  });

  it("rejects a compact folded tail whose measured height is below two viewport heights", () => {
    const rows: Item[] = [];
    for (let i = 0; i < 5; i++) rows.push(item(`tall-${i}`, i + 1));
    rows.push(userInput("tail-start", 100));
    for (let i = 0; i < 190; i++) rows.push(item(`compact-${i}`, 101));
    rows.push(userInput("tail-newest", 102));
    // A row-count ratio over the 192-row tail would look like ~4093 px and approve the cut, but the real measured
    // offset puts the tail at 1400 px, below the 2 x 800 px viewport height requirement.
    const down: Record<string, number> = { "tail-start": 2, "tail-newest": 3 };
    const viewsDown = (block: string) => down[block];
    expect(followingWindowStart(rows, emptyExpanded, viewsDown, {
      contentHeight: 4200, viewportHeight: 800, viewUnit: 1400,
    })).toBe(0);
  });

  it("skips a cut inside one visual fold group and keeps the group start", () => {
    const rows: Item[] = [];
    for (let i = 0; i < 70; i++) rows.push(item(`prefix-${i}`, i + 1));
    rows.push(userInput("group-start", 100));
    for (let i = 0; i < 60; i++) rows.push(item(`between-${i}`, 101));
    rows.push(userInput("group-middle", 102));
    for (let i = 0; i < 70; i++) rows.push(item(`after-middle-${i}`, 103));
    rows.push(userInput("newest", 104));
    for (let i = 0; i < 10; i++) rows.push(item(`end-${i}`, 105));
    // The middle and start rows share one visual fold offset; cutting at the middle row is inside that group.
    const down: Record<string, number> = { "group-start": 1, "group-middle": 1, newest: 2 };
    const start = followingWindowStart(rows, emptyExpanded, (block) => down[block], {
      contentHeight: 4200, viewportHeight: 800, viewUnit: 1400,
    });
    expect(start).toBe(70);
    expect(rows[start].id).toBe("group-start");
  });

  it("keeps the hard item cap on a measured long turn using real row offsets", () => {
    const rows = Array.from({ length: 2100 }, (_, index) => item(`long-${index}`, index + 1, {
      kind: "tool_use", tool_name: "Read",
    }));
    const start = followingWindowStart(rows, emptyExpanded, (id) => Number(id.split("-")[1]) * 0.001, {
      contentHeight: 4000, viewportHeight: 800, viewUnit: 1400,
    });
    expect(start).toBe(1260);
    expect(rows.length - start).toBeGreaterThanOrEqual(128);
  });

  it("skips a measured hard-cap cut covered by an expanded fold and lands on an earlier measured boundary", () => {
    const rows = Array.from({ length: 2100 }, (_, index) => item(`long-${index}`, index + 1, {
      kind: "tool_use", tool_name: "Read",
    }));
    const expanded = new Map([["fold-1", { seq: 1250, through_seq: 1265 }]]);
    const start = followingWindowStart(rows, expanded, (id) => Number(id.split("-")[1]) * 0.001, {
      contentHeight: 4000, viewportHeight: 800, viewUnit: 1400,
    });
    expect(start).toBe(1249);
  });

  it("refuses the measured hard-cap cut when an expanded fold covers every measured candidate", () => {
    const rows = Array.from({ length: 2100 }, (_, index) => item(`long-${index}`, index + 1, {
      kind: "tool_use", tool_name: "Read",
    }));
    const expanded = new Map([["fold-all", { seq: 1, through_seq: 2100 }]]);
    expect(followingWindowStart(rows, expanded, (id) => Number(id.split("-")[1]) * 0.001, {
      contentHeight: 4000, viewportHeight: 800, viewUnit: 1400,
    })).toBe(0);
  });

  it("refuses the measured hard-cap cut when no row measurement is available", () => {
    const rows = Array.from({ length: 2100 }, (_, index) => item(`long-${index}`, index + 1, {
      kind: "tool_use", tool_name: "Read",
    }));
    expect(followingWindowStart(rows, emptyExpanded, () => undefined, {
      contentHeight: 4000, viewportHeight: 800, viewUnit: 1400,
    })).toBe(0);
  });

  it("skips a measured hard-cap cut that shares a visual row with an older measurable row", () => {
    const rows = Array.from({ length: 2100 }, (_, index) => item(`long-${index}`, index + 1, {
      kind: "tool_use", tool_name: "Read",
    }));
    const start = followingWindowStart(rows, emptyExpanded, (id) => {
      const index = Number(id.split("-")[1]);
      if (index >= 1199) return 1;
      return index * 0.0005;
    }, {
      contentHeight: 4000, viewportHeight: 800, viewUnit: 1400,
    });
    expect(start).toBe(1199);
  });

  it("fails closed when the measured tail has no measurable rendered row", () => {
    const rows: Item[] = [];
    for (let turn = 0; turn < 140; turn++) {
      rows.push(userInput(`ask-${turn}`, turn * 2 + 1));
      rows.push(item(`say-${turn}`, turn * 2 + 1));
    }
    expect(followingWindowStart(rows, emptyExpanded, () => undefined, {
      contentHeight: 4000, viewportHeight: 800, viewUnit: 1400,
    })).toBe(0);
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
