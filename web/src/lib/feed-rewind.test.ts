import { describe, expect, it } from "vitest";
import type { FeedItem } from "./feed";
import { cardsBack, cardsTaken, rowsTakenBack } from "./feed-rewind";
import type { Item } from "./types";

const at = (minute: number) => new Date(Date.UTC(2026, 10, 1, 8, minute)).toISOString();
const row = (n: number, over: Partial<Item> = {}): Item => ({ id: `r${n}`, seq: n, role: "user", kind: "text", text: `Message ${n}`, ts: at(n * 2), ...over } as Item);
const rows = (...ns: number[]) => ns.map((n) => row(n));
const taken = (before: Item[], now: Item[], history = ["h", "h"], hasMore = true) => [...rowsTakenBack({ history: history[0], items: before }, { history: history[1], items: now, hasMore })].join(" ");
const card = (id: string, after?: string, turn?: string) => ({ id, conversation: "c", at: "", kind: "notice", after_item_id: after, turn_id: turn } as FeedItem);

describe("the rows a change took back", () => {
  it.each([
    ["nothing changed", rows(1, 2, 3), rows(1, 2, 3), ""],
    ["the chat went on", rows(1, 2, 3), rows(1, 2, 3, 4), ""],
    ["an older page came", rows(3, 4), rows(1, 2, 3, 4), ""],
    ["the newest page took the place of older rows", rows(1, 2, 3), rows(3, 4), ""],
    ["the newest page begins after all of them", rows(1, 2, 3), rows(5, 6), ""],
    ["a rewind", rows(1, 2, 3), rows(1, 2), "r3"],
    ["a rewind that went on otherwise", rows(1, 2, 3, 4), rows(1, 2, 5), "r3 r4"],
    ["a rewind read as a newest page of its own", rows(1, 2, 3, 4), rows(2, 5), "r3 r4"],
    ["a rewind to before everything loaded", rows(5, 6), rows(1, 2), "r5 r6"],
    ["a row in the middle went", rows(1, 2, 3), rows(1, 3), ""],
    ["everything went", rows(1, 2), [], "r1 r2"],
  ])("%s", (_, before, now, want) => {
    expect(taken(before, now)).toBe(want);
    expect(taken(before, now, ["h", "h2"])).toBe(want); // a new history token alone changes nothing
  });

  it("counts every row that is gone when nothing is left to load", () => {
    expect(taken(rows(1, 2, 3), rows(5, 6), ["h", "h2"], false)).toBe("r1 r2 r3");
    expect(taken(rows(1, 2, 3), rows(5, 6), ["h", "h"], false)).toBe("r1 r2 r3");
    expect(taken(rows(1, 2, 3), rows(3, 4), ["h", "h"], false)).toBe("");
  });

  it("knows the rows of a rewritten history by their times, whatever their numbers", () => {
    const renumbered = (...ns: number[]) => ns.map((n) => ({ ...row(n), id: `r${n + 1}`, seq: n + 1 }));
    expect(taken(rows(1, 2, 3, 4), renumbered(1, 2, 3, 4), ["h", "h2"])).toBe("");
    expect(taken(rows(1, 2, 3, 4), renumbered(3, 4, 5), ["h", "h2"])).toBe("");
    expect(taken(rows(1, 2, 3, 4), renumbered(1, 2), ["h", "h2"])).toBe("r3 r4");
    expect(taken(rows(3, 4), renumbered(1, 2), ["h", "h2"])).toBe("r3 r4");
  });

  it("does not take steps for cut that are folded now", () => {
    const fold = row(2, { kind: "fold", fold: { items: 2, tools: 2, thoughts: 0, through_seq: 3, until: at(6) } });
    for (const token of ["h", "h2"]) {
      expect(taken(rows(1, 2, 3), [row(1), fold], ["h", token])).toBe("");
      expect(taken(rows(1, 2, 3, 4), [row(1), fold], ["h", token])).toBe("r4");
    }
    // the turn written after a rewind has the old numbers, not the old times
    expect(taken(rows(1, 2, 3), [row(1), { ...fold, ts: at(16), fold: { ...fold.fold!, until: at(18) } }], ["h", "h2"])).toBe("r2 r3");
  });

  // One turn: the message, two steps and the reply, as they come live and as the Agent records them.
  const turn = (n: number, form = "live", over: Partial<Item> = {}): Item[] => ["", "use", "out", "reply"].map((part, i) => row(n * 10 + i, {
    id: `${form}-${n}${part}`, text: part || `Message ${n}`, role: part === "use" || part === "reply" ? "assistant" : "user", kind: part === "out" ? "tool_result" : part === "use" ? "tool_use" : "text", ts: at(n * 5), ...over }));

  it("knows a turn that is recorded with other ids, numbers and times", () => {
    const live = [...turn(1), ...turn(2)], recorded = turn(2, "rec", { ts: at(2 * 5 + 1) });
    for (const token of ["h", "h2"]) {
      expect(taken(live, [...turn(1), ...recorded], ["h", token])).toBe("");
      expect(taken(live, [...turn(1), turn(2)[0], ...recorded.slice(1)], ["h", token]), "its message as it was").toBe("");
      expect(taken(live, [...turn(1), ...recorded, ...turn(3)], ["h", token]), "and the next turn").toBe("");
      expect(taken(live.slice(4), recorded, ["h", token]), "the only turn on the page").toBe("");
      expect(taken([...live, ...turn(3)], [...turn(1), ...recorded], ["h", token]), "the turn after it was cut").toBe("live-3 live-3use live-3out live-3reply");
    }
    const sent = (id: string, form: string, over: Partial<Item> = {}) => row(30, { id: `${form}-4`, text: "Go on", client_msg_id: id, ...over });
    expect(taken([row(1), sent("m1", "live")], [row(1), sent("m1", "rec", { ts: at(400) })])).toBe("");
    expect(taken([row(1), sent("m1", "live")], [row(1), sent("m2", "rec")]), "the same words, sent again").toBe("live-4");
    expect(taken([row(1), row(2, { text: "Go on" })], [row(1), row(9, { text: "Go on" })]), "the same words, later").toBe("r2");
  });

  it("takes the end of a turn that was cut in the middle", () => {
    expect(taken([...turn(1), ...turn(2)], [...turn(1), ...turn(2).slice(0, 3)])).toBe("live-2reply");
    expect(taken([...turn(1), ...turn(2)], [...turn(1), ...turn(2).slice(0, 3), ...turn(3)])).toBe("live-2reply");
  });

  // Any window of a chat that only goes on, folds and all, against any later window of it; then any cut.
  it("never takes a row of a chat that only went on, and takes exactly what a rewind cut", () => {
    let state = 7;
    const pick = (n: number) => (state = (state * 48271) % 2147483647) % n;
    for (let round = 0; round < 4000; round++) {
      const token = pick(2) ? "h" : "h2", old = 2 + pick(12), end = old + pick(8), from = 1 + pick(old), till = from + pick(old - from + 1), start = 1 + pick(end);
      const all = rows(...Array.from({ length: end }, (_, i) => i + 1));
      const before = all.slice(from - 1, till);
      expect(taken(before, all.slice(start - 1), ["h", token], start > 1), `rows ${from}-${till}, then ${start}-${end}, ${token}`).toBe("");
      const cut = 1 + pick(till), rest = [...all.slice(0, cut), row(100), row(101)].slice(-(1 + pick(cut + 2)));
      if (rest[0].seq >= 100) continue; // nothing of what is left is on the page: nobody can tell that from a chat that went on
      expect(taken(before, rest, ["h", token]), `rows ${from}-${till}, cut after ${cut}, page from ${rest[0].id}, ${token}`).toBe(before.filter(({ seq }) => seq > cut).map(({ id }) => id).join(" "));
    }
  });
});

it("takes the cards of the rows that went, and gives one back with its row", () => {
  const cards = [card("kept", "r1"), card("cut", "r3"), card("in a fold", "step9", "r3"), card("not loaded", "r0", "r0"), card("no row"), card("new branch", "r5", "r3")];
  const went = cardsTaken(cards, new Set(["r3", "r4"]), rows(1, 2, 5));
  expect(went.map((one) => [one.card.id, one.row])).toEqual([["cut", "r3"], ["in a fold", "r3"]]);
  expect(cardsBack(went, rows(1, 2, 5))).toEqual([]);
  expect(cardsBack(went, rows(1, 2, 3)).map((one) => one.card.id)).toEqual(["cut", "in a fold"]);
});
