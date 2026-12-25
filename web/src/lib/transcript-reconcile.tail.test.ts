import { describe, expect, it } from "vitest";
import { reconcileHistoryTail, type ReconcileTailInput } from "./transcript-reconcile";
import type { Item, ItemsPage } from "./types";

// A history whose end changed: the rows before the change stay, and the two join without a line twice or a line lost.
const at = (seq: number) => new Date(Date.parse("2026-11-28T08:00:00Z") + seq * 1000).toISOString();
const row = (id: string, seq: number, over: Partial<Item> = {}): Item => ({ id: `${id}#0`, seq, role: "assistant", kind: "text", text: `words of ${id}`, ts: at(seq), ...over });
const user = (id: string, seq: number, over: Partial<Item> = {}) => row(id, seq, { role: "user", ...over });
const lines = (items: readonly Item[]) => items.map((i) => `${i.seq}:${i.id}`);
const fold = (work: readonly Item[]): Item => ({
  id: `fold:${work[0]!.id}`, seq: work[0]!.seq, role: "assistant", kind: "fold", ts: work[0]!.ts,
  fold: { items: work.length, tools: work.length, thoughts: 0, through_seq: work.at(-1)!.seq, through_id: work.at(-1)!.id },
} as Item);

const older = [user("u1", 1), row("a1", 2), user("u2", 3), row("a2", 4)];
const read = (prevItems: Item[], items: Item[], over: Partial<Omit<ReconcileTailInput, "page">> & { page?: Partial<ItemsPage> } = {}) => reconcileHistoryTail({
  prevItems, prevHistory: "h1", prevCommittedToSeq: undefined, prevHasMore: true, expanded: new Map(), pushes: [], ...over,
  page: { history: "h2", has_more: true, to_seq: items.at(-1)?.seq, items, ...over.page },
});

describe("a history whose end changed", () => {
  const shown = [...older, user("u3", 5), row("a3", 6), user("u4", 7), row("step", 8), row("out", 9)];

  it("keeps the loaded rows and takes the page from the first line that differs", () => {
    const res = read(shown, [user("u3", 5), row("a3", 6), user("u4", 7), row("step-2", 8), row("out-2", 9), row("a4", 10)]);
    expect(res.reconciled && lines(res.items)).toEqual([...lines(shown.slice(0, 7)), "8:step-2#0", "9:out-2#0", "10:a4#0"]);
    expect(res).toMatchObject({ reconciled: true, nextHasMore: true, overlapEnd: 7, pageFirstSeq: 5, incomingCommitted: 10 });
  });

  it("drops only what a rewind took back", () => {
    const res = read(shown, [user("u2", 3), row("a2", 4), user("u3", 5), row("a3", 6)], { prevCommittedToSeq: 9, page: { committed_to_seq: 6 } });
    expect(res.reconciled && lines(res.items)).toEqual(lines(shown.slice(0, 6)));
  });

  it("does not join at a message that differs in its id, line, time or words, or that has no time", () => {
    const page = (over: Partial<Item>) => [user("u3", 5, over), row("a3-2", 6), user("u4", 7), row("step-2", 8)];
    expect(read(shown, page({})).reconciled).toBe(true);
    for (const over of [{ id: "u3-2#0" }, { ts: at(6) }, { ts: undefined }, { text: "other words" }]) {
      expect(read(shown, page(over)).reconciled, JSON.stringify(over)).toBe(false);
    }
    const untimed = shown.map((i) => (i.seq === 5 ? { ...i, ts: undefined } : i));
    expect(read(untimed, page({ ts: undefined })).reconciled).toBe(false);
  });

  it("does not join at lines without a message of the user's among them", () => {
    const work = [...older, row("w1", 5), row("w2", 6), row("w3", 7)];
    expect(read(work, [row("w1", 5), row("w2-2", 6), row("w3", 7)]).reconciled).toBe(false);
  });

  it("does not join when a line came back under another number, or the page does not reach the end", () => {
    expect(read(shown, [user("u3", 5), row("a3-2", 6), row("a2", 8)]).reconciled).toBe(false);
    expect(read(shown, [user("u3", 5), row("a3-2", 6)], { page: { more_after: true } }).reconciled).toBe(false);
  });

  it("gives a placeholder the change falls into back to the page", () => {
    const work = [row("w1", 6), row("w2", 7), row("w3", 8)];
    const raw = [...older, user("u3", 5), ...work, row("a3", 9), user("u4", 10), row("a4", 11)];
    const grown = fold([...work.slice(0, 2), row("w3-2", 8)]);
    const res = read(raw, [user("u3", 5), grown, row("a3", 9), user("u4", 10), row("a4", 11)], { expanded: new Map([[grown.id, fold(work).fold]]) });
    expect(res.reconciled && lines(res.items)).toEqual([...lines(older), "5:u3#0", `6:${grown.id}`, "9:a3#0", "10:u4#0", "11:a4#0"]);
  });

  it("joins what was pushed after the page", () => {
    const res = read(shown, [user("u3", 5), row("a3", 6), user("u4", 7), row("step-2", 8)], { pushes: [row("out-2", 9), row("stale", 3)] });
    expect(res.reconciled && lines(res.items)).toEqual([...lines(shown.slice(0, 7)), "8:step-2#0", "9:out-2#0"]);
  });
});

describe("random histories", () => {
  /** A repeatable random source (mulberry32). */
  const random = (seed: number) => () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
  const numbered = (turns: Item[][]) => { let seq = 0; return turns.map((turn) => turn.map((i) => ({ ...i, seq: ++seq }))); };
  /** A turn as a page carries it: its work folded once it has ended. */
  const paged = (turn: Item[], last: boolean, open = false): Item[] => {
    const work = turn.slice(1, -1);
    return last || open || work.length < 2 ? turn : [turn[0]!, fold(work), turn.at(-1)!];
  };

  it("joins without a line twice or a line lost, and never across a line that is missing further up", () => {
    let joined = 0, refused = 0;
    for (let seed = 1; seed <= 3000; seed++) {
      const r = random(seed), int = (n: number) => Math.floor(r() * n);
      let n = 0;
      const message = (role: "user" | "assistant", k = ++n): Item => ({ ...row(`m${k}`, 0, { role }), ts: at(k) });
      const turns = Array.from({ length: 3 + int(6) }, () => [message("user"), ...Array.from({ length: int(5) }, () => message("assistant")), message("assistant")]);
      const before = numbered(turns);
      const open = before.map(() => r() < 0.4), from = int(before.length - 1);
      // what the page did not say but the reader opened: the raw work, and the placeholder it stood for
      const expanded = new Map<string, Item["fold"]>();
      before.forEach((turn, i) => { const [, placeholder] = paged(turn, false); if (i >= from && open[i] && placeholder?.fold) expanded.set(placeholder.id, placeholder.fold); });
      const held = before.slice(from).flatMap((turn, i, all) => paged(turn, i === all.length - 1, open[from + i]));

      const next = turns.map((turn) => [...turn]);
      const kind = int(4), last = next.at(-1)!;
      let shifted = false;
      if (kind === 0) for (let k = 1 + int(last.length - 1); k < last.length; k++) last[k] = { ...last[k]!, id: `again-${last[k]!.id}` };
      if (kind === 1) last.splice(1 + int(last.length - 1), 1 + int(2), ...Array.from({ length: int(4) }, () => message("assistant")));
      if (kind === 2) { // a rewind, to the end of a turn or into one
        next.splice(Math.max(2, next.length - 1 - int(3)));
        if (r() < 0.5) next.at(-1)!.splice(1 + int(next.at(-1)!.length - 1));
      }
      if (kind === 3) { // one line less, or more, in a turn before the page
        const early = next[int(next.length - 2)]!;
        if (r() < 0.5) early.splice(1, 1); else early.splice(1, 0, message("assistant"));
        shifted = true;
      }
      const after = numbered(next), page = after.slice(-2).flatMap((turn, i) => paged(turn, i === 1));
      const res = read(held, page, { expanded });
      if (shifted) {
        expect(res.reconciled, `seed ${seed}: joined across a missing line`).toBe(false);
        refused++;
        continue;
      }
      if (!res.reconciled) continue;
      joined++;
      // an opened turn stays opened while its lines are the same; the rest is as the page has it
      const same = (i: number) => JSON.stringify(after[i]) === JSON.stringify(before[i]);
      const want = after.slice(from).flatMap((turn, i, all) => paged(turn, i === all.length - 1, open[from + i]! && same(from + i) && from + i < before.length - 1));
      expect(lines(res.items), `seed ${seed}, change ${kind}`).toEqual(lines(want));
      expect(new Set(res.items.map((i) => i.id)).size).toBe(res.items.length);
    }
    expect(joined).toBeGreaterThan(1500);
    expect(refused).toBeGreaterThan(500);
  });
});
