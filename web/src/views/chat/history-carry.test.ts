import { afterEach, describe, expect, it, vi } from "vitest";
import type { Item, ItemsPage } from "../../lib/types";
import { chatLines, exchangeSteps, segmentIdentity } from "../../lib/turns";
import { workBlocks } from "../../lib/work-groups";
import { expandedEntries, forgetExpanded, openExpanded, openFoldRange, foldRangesFor } from "./expanded";
import { carryExpanded, carryReader, matchItems, OLDER_PAGES, reachReader, SEARCH_MS } from "./history-carry";

const SCOPE = "m/s:";
const at = (seq: number) => new Date(Date.parse("2026-11-28T08:00:00Z") + seq * 1000).toISOString();
/** `n` turns of six lines: a question, a thought, a command with its output, another command, and a reply. */
function chat(n: number): Item[] {
  let seq = 0;
  const row = (id: string, over: Partial<Item>): Item => ({ id: `${id}#0`, seq: ++seq, role: "assistant", kind: "text", text: `words of ${id}`, ts: at(seq), ...over });
  return Array.from({ length: n }, (_, i) => i + 1).flatMap((t) => [
    row(`u${t}`, { role: "user" }),
    row(`t${t}`, { kind: "thinking" }),
    row(`c${t}`, { kind: "tool_use", tool_use_id: `call-${t}`, tool_name: "Bash", tool_input: { command: `step ${t}` }, text: undefined }),
    row(`r${t}`, { role: "user", kind: "tool_result", tool_use_id: `call-${t}`, text: `output ${t}` }),
    row(`d${t}`, { kind: "tool_use", tool_use_id: `more-${t}`, tool_name: "Bash", tool_input: { command: `more ${t}` }, text: undefined }),
    row(`a${t}`, {}),
  ]);
}
/** The same words and times under other ids and line numbers. */
const renamed = (items: Item[], by = 1000) => items.map((i) => ({ ...i, id: `new-${i.id}`, seq: i.seq + by, ...(i.tool_use_id ? { tool_use_id: `new-${i.tool_use_id}` } : {}) }));
const groupKey = (items: Item[], turn: number) => {
  const line = chatLines(items).filter((l) => l.kind === "segment")[turn - 1]!;
  if (line.kind !== "segment") throw new Error("no exchange");
  const [group] = workBlocks(exchangeSteps(line.seg), { live: false, turnStart: undefined, streaming: false, identity: `${segmentIdentity(line.seg)}:work` });
  return group!.kind === "group" ? group!.id : "";
};
const ids = (map: Map<string, Item>) => Object.fromEntries([...map].map(([from, to]) => [from, to.id]));

afterEach(() => { forgetExpanded(); vi.useRealTimers(); });

describe("the same item in a history told anew", () => {
  it("is found by its id, else by its time and words, never by its line number", () => {
    const old = chat(2);
    expect(matchItems(old, renamed(old)).size).toBe(old.length);
    expect(ids(matchItems(old, old.map((i) => ({ ...i, seq: i.seq + 7 }))))).toEqual(Object.fromEntries(old.map((i) => [i.id, i.id])));
    const shifted = old.map((i, n) => ({ ...i, id: old[(n + 6) % old.length]!.id })); // ids that are positions now name others
    expect(matchItems(old, shifted).get("u1#0")).toMatchObject({ text: "words of u1" });
  });
  it("is not guessed when two say the same in the same second, or when it has no time", () => {
    const [u, , c] = chat(1) as [Item, Item, Item];
    const twice = [u, c, { ...c, id: "c1b#0", seq: 9 }];
    expect(Object.keys(ids(matchItems(twice, renamed(twice))))).toEqual(["u1#0"]);
    expect(matchItems([{ ...u, ts: undefined }], renamed([{ ...u, ts: undefined }])).size).toBe(0);
    expect(matchItems([u], renamed([{ ...u, ts: at(99) }])).size).toBe(0);
    expect(matchItems([u], renamed([{ ...u, text: "other words" }])).size).toBe(0);
  });
});

describe("the reader's item", () => {
  const old = chat(5), find = (next: Item[], id = "c3#0") => carryReader(old, next, matchItems(old, next), ["gone#0", id]);
  it("keeps its place under its new name", () => expect(find(renamed(old))).toEqual({ from: "c3#0", id: "new-c3#0", exact: true }));
  it("gives way to the nearest one before it that is still there", () => {
    const left = (gone: RegExp) => renamed(old.filter((i) => !gone.test(i.id)));
    expect(find(left(/^c3/))).toEqual({ from: "c3#0", id: "new-t3#0", exact: false });
    expect(find(left(/^[utcrda]3/))).toEqual({ from: "c3#0", id: "new-a2#0", exact: false });
  });
  it("gives way to the last one of its time or before, else to the first there is", () => {
    const other = renamed(old).map((i) => ({ ...i, text: `told otherwise ${i.id}`, tool_input: undefined }));
    expect(find(other)).toEqual({ from: "c3#0", id: "new-c3#0", exact: false });
    expect(find(other.slice(-6))).toEqual({ from: "c3#0", id: "new-u5#0", exact: false });
  });
});

describe("what the reader opened", () => {
  const old = chat(3), next = renamed(old);
  const keys = () => expandedEntries(SCOPE).filter(([, open]) => open).map(([key]) => key.slice(SCOPE.length)).sort();
  const open = (...names: string[]) => openExpanded(names.map((name) => SCOPE + name));

  it("stays open under the new names", () => {
    expect(groupKey(old, 2)).toBe("work-turn-seg:u2#0:work");
    open(groupKey(old, 2), "work-9.0", "act:c2#0", "thinking:t2#0", "task:call-2", "workflow:call-2", "review:seg:u2#0", "supervision:exchange-8", "engine-switch:other");
    openFoldRange(SCOPE, 8, 11);
    carryExpanded(SCOPE, old, matchItems(old, next));
    expect(keys()).toEqual([groupKey(next, 2), "work-1009.0", "act:new-c2#0", "thinking:new-t2#0", "task:new-call-2", "workflow:new-call-2", "review:seg:new-u2#0", "supervision:exchange-1008", "engine-switch:other"].sort());
    expect(foldRangesFor(SCOPE)).toEqual([[1008, 1011]]);
  });
  it("closes when it is gone, instead of opening what has its line number now", () => {
    open("work-9.0", "work-turn-exchange-8", "act:c2#0");
    const without = old.filter((i) => !/2#0$/.test(i.id)).map((i, n) => ({ ...i, id: `new-${i.id}`, seq: n + 1 }));
    carryExpanded(SCOPE, old, matchItems(old, without));
    expect(keys()).toEqual(["act:c2#0"]); // an id no row has
  });
  it("leaves other chats alone", () => {
    openExpanded(["m/other:act:c2#0"]);
    carryExpanded(SCOPE, old, matchItems(old, next));
    expect(expandedEntries("m/other:")).toEqual([["m/other:act:c2#0", true]]);
  });
});

describe("reading back to the reader", () => {
  const old = chat(30), next = renamed(old);
  const cut = (items: Item[], before: number, turns: number): ItemsPage => {
    const range = items.filter((i) => i.seq < before), first = range.filter((i) => i.role === "user" && i.kind === "text").at(-turns)?.seq ?? range[0]?.seq ?? 0;
    const got = range.filter((i) => i.seq >= first);
    return { history: "h2", items: got, has_more: got.length < range.length };
  };
  const search = (over: Partial<Parameters<typeof reachReader>[0]> = {}) => {
    const older = vi.fn(async (before: number) => cut(next, before, 10));
    return { older, run: () => reachReader({ prev: () => old, page: cut(next, Infinity, 2), reading: () => ["c5#0"], opened: new Map(), older, range: async () => ({ items: [] }), ...over }) };
  };
  const span = (page: ItemsPage) => [page.items![0]!.id, page.items!.length, page.has_more];

  it("stops as soon as the reader's message is there, without a line lost", async () => {
    const { older, run } = search();
    const { page } = await run();
    expect(older.mock.calls.map(([before]) => before)).toEqual([1169, 1109, 1049]);
    expect(span(page)).toEqual(["new-u1#0", 180, false]);
    expect(page.items!.map((i) => i.seq)).toEqual(next.map((i) => i.seq));
    const near = search({ reading: () => ["c25#0"] });
    await near.run();
    expect(near.older).toHaveBeenCalledTimes(1);
  });
  it("goes by what the reader looks at now, and stops when they are at the end", async () => {
    let looks = 0;
    const moved = search({ reading: () => (looks++ ? ["c20#0"] : ["c2#0"]) });
    await moved.run();
    expect(moved.older).toHaveBeenCalledTimes(1);
    const left = search({ reading: () => undefined });
    expect(span((await left.run()).page)).toEqual(["new-u29#0", 12, true]);
    expect(left.older).not.toHaveBeenCalled();
  });
  it("stops past the time of an item that is gone", async () => {
    const without = next.filter((i) => !/^new-[utcrda]25#/.test(i.id)), older = vi.fn(async (before: number) => cut(without, before, 10));
    await search({ reading: () => ["c25#0"], older }).run();
    expect(older).toHaveBeenCalledTimes(1);
  });
  it("gives up after so many pages, a failed one, another history, or 8 seconds, and keeps what it has", async () => {
    const long = chat(150), told = renamed(long), older = vi.fn(async (before: number) => cut(told, before, 10));
    const { page } = await reachReader({ prev: () => long, page: cut(told, Infinity, 2), reading: () => ["c1#0"], opened: new Map(), older, range: async () => ({ items: [] }) });
    expect(older).toHaveBeenCalledTimes(OLDER_PAGES);
    expect(span(page)).toEqual(["new-u49#0", 102 * 6, true]);
    for (const answer of [() => Promise.reject(new Error("offline")), async () => ({ ...cut(next, 1169, 10), history: "h3" }), async () => ({ history: "h2", items: [], has_more: true })]) {
      expect(span((await search({ older: vi.fn(answer) }).run()).page)).toEqual(["new-u29#0", 12, true]);
    }
    vi.useFakeTimers();
    const slow = search({ older: vi.fn(() => new Promise<ItemsPage>(() => {})) }).run();
    await vi.advanceTimersByTimeAsync(SEARCH_MS);
    expect(span((await slow).page)).toEqual(["new-u29#0", 12, true]);
  });
  it("brings the steps of the summaries the reader had opened", async () => {
    const work = (items: Item[], turn: number) => items.filter((i) => new RegExp(`(^|-)[tcrd]${turn}#`).test(i.id));
    const fold = (steps: Item[]): Item => ({ id: `fold:${steps[0]!.id}`, seq: steps[0]!.seq, role: "assistant", kind: "fold", ts: steps[0]!.ts, fold: { items: 4, tools: 2, thoughts: 1, through_seq: steps.at(-1)!.seq, through_id: steps.at(-1)!.id } } as Item);
    const folded = (items: Item[], open: number[] = []) => items.flatMap((i) => { const turn = +/\d+/.exec(i.id)![0], steps = work(items, turn); return open.includes(turn) || !steps.includes(i) ? [i] : i === steps[0] ? [fold(steps)] : []; });
    const range = vi.fn(async (from: number, through: number) => ({ history: "h2", items: next.filter((i) => i.seq >= from && i.seq <= through) }));
    const { page, opened } = await reachReader({
      prev: () => folded(old, [24, 26]), page: cut(folded(next), Infinity, 2), reading: () => ["c24#0"], range,
      opened: new Map([24, 26].map((turn) => { const f = fold(work(old, turn)); return [f.id, { ...f.fold!, seq: f.seq }]; })),
      older: async (before) => cut(folded(next), before, 10),
    });
    expect(opened.map((f) => f.id).sort()).toEqual(["fold:new-t24#0", "fold:new-t26#0"]);
    expect(range).toHaveBeenCalledTimes(2);
    expect(page.items!.map((i) => i.id)).toEqual(folded(next, [24, 26]).filter((i) => i.seq >= page.items![0]!.seq).map((i) => i.id));
    expect(matchItems(folded(old, [24, 26]), page.items!).get("c24#0")!.id).toBe("new-c24#0");
  });
});
