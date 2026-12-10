// @vitest-environment jsdom
// The sidebar's Recent count (#5146) and its new default of 5 (#6228): an untouched browser gets 5, a value chosen in
// Settings still wins, and Show more's count is kept until Show less.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { RECENT_COUNTS, RECENT_DEFAULT, recentCount, recentMore, recentRows, setRecentCount, setRecentMore } from "./sidebar-recent";

beforeEach(() => localStorage.clear());
afterEach(() => localStorage.clear());

describe("the Recent count", () => {
  it("defaults to 5, the same number iOS and Android list, with nothing stored", () => {
    expect(RECENT_DEFAULT).toBe(5);
    expect(RECENT_COUNTS).toContain(5);
    expect(recentCount()).toBe(5);
  });

  it("keeps a count chosen in Settings and treats a broken stored value as the default", () => {
    setRecentCount(10);
    expect(recentCount()).toBe(10);
    setRecentCount(RECENT_DEFAULT); // the default stores nothing
    expect(localStorage.getItem("persona.sidebar-recent")).toBeNull();
    expect(recentCount()).toBe(5);
    localStorage.setItem("persona.sidebar-recent", "99");
    expect(recentCount()).toBe(5);
  });

  it("remembers how often Show more was pressed, only while it is a positive integer", () => {
    expect(recentMore()).toBe(0);
    setRecentMore(2);
    expect(recentMore()).toBe(2);
    setRecentMore(0);
    expect(localStorage.getItem("persona.sidebar-recent.more")).toBeNull();
    expect(recentMore()).toBe(0);
  });
});

// #28535: Recent's working and unread chats are listed wherever they sit and take none of the count's places
describe("Recent's rows", () => {
  type Row = { id: string; unread?: boolean; working?: boolean };
  const always = (r: Row) => Boolean(r.unread || r.working);
  const ids = (rows: Row[]) => rows.map((r) => r.id);
  const list = (marks: Record<string, Omit<Row, "id">> = {}): Row[] =>
    Array.from({ length: 12 }, (_, i) => `r${i + 1}`).map((id) => ({ id, ...marks[id] }));

  it("are the first n, as before, while nothing works or is unread", () => {
    expect(ids(recentRows(list(), 5, always))).toEqual(["r1", "r2", "r3", "r4", "r5"]);
    expect(ids(recentRows(list().slice(0, 3), 5, always))).toEqual(["r1", "r2", "r3"]);
    expect(recentRows([], 5, always)).toEqual([]);
  });

  it("keep every working or unread one in its place, and the first n of the others", () => {
    const rows = list({ r2: { unread: true }, r7: { working: true }, r11: { unread: true } });
    expect(ids(recentRows(rows, 5, always))).toEqual(["r1", "r2", "r3", "r4", "r5", "r6", "r7", "r11"]);
  });

  it("keep them all when more work or are unread than n", () => {
    const rows = list(Object.fromEntries(["r5", "r6", "r7", "r8", "r9", "r10", "r11"].map((id) => [id, { working: true }])));
    expect(ids(recentRows(rows, 5, always))).toEqual(["r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8", "r9", "r10", "r11", "r12"]);
    const all = list(Object.fromEntries(list().map((r) => [r.id, { unread: true }])));
    expect(ids(recentRows(all, 5, always))).toEqual(ids(list()));
  });

  it("count a chat both unread and working once, and keep the list's order", () => {
    const rows = list({ r9: { unread: true, working: true }, r3: { working: true } });
    const shown = recentRows(rows, 2, always);
    expect(ids(shown)).toEqual(["r1", "r2", "r3", "r9"]);
    expect(shown.filter((r) => r.id === "r9")).toHaveLength(1);
  });
});
