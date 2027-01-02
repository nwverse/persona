// #53191: a hint's read is not repeated once the list reached the hint's revision, and a delta that brings the same
// as the last one is a 304 instead of the whole answer again.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import { COUNTS_MATCH_HEADER, COUNTS_TAG_HEADER, LIST_REVISION_HEADER, SessionList, type ListCounts, type ListPage, type SessionListOptions } from "./session-list";
import { SectionList } from "./section-list";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));

type Row = { id: string; rank: number };
type Init = { headers?: Record<string, string>; onResponse?: (headers: Headers, status: number) => void };
type Answer = { body?: unknown; status?: number; headers?: Record<string, string> };
const row = (id: string, rank: number): Row => ({ id, rank });
const page = (revision: string, sessions: Row[] = [], patch: Partial<ListPage<Row>> = {}): ListPage<Row> =>
  ({ sessions, remove: [], added: [], has_more: false, revision, total: 2, ...patch });
const counts = (revision: string, working = 1): ListCounts => ({ total: 2, machine: { m: 2 }, project: {}, group: {}, state: { working, idle: 2 - working }, revision });
const compare = (a: Row, b: Row) => b.rank - a.rank || a.id.localeCompare(b.id);
const make = (options: SessionListOptions<Row> = { counts: false }) => new SessionList<Row>("/sessions", (r) => r.id, compare, undefined, undefined, options);
const answers = vi.fn<(path: string, init: Init) => Answer | Promise<Answer>>();
const reads = () => vi.mocked(api).mock.calls.map(([path, init]): Record<string, string | undefined> => ({
  ...Object.fromEntries(new URL(path, "https://example.com").searchParams),
  inm: (init as Init | undefined)?.headers?.["If-None-Match"],
  countsMatch: (init as Init | undefined)?.headers?.[COUNTS_MATCH_HEADER],
}));
function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((yes) => { resolve = yes; });
  return { promise, resolve };
}

beforeEach(() => {
  vi.clearAllMocks();
  vi.useFakeTimers();
  answers.mockReset().mockReturnValue({ body: page("r1", [row("a", 2), row("b", 1)]) });
  vi.mocked(api).mockImplementation((async (path: string, init: Init) => {
    const answer = await answers(path, init);
    init?.onResponse?.(new Headers(answer.headers), answer.status ?? 200);
    return answer.body ?? {};
  }) as unknown as typeof api);
});
afterEach(() => vi.useRealTimers());

describe("SessionList: a hint already read is not read again", () => {
  it("skips the trailing read when the read that was out already reached the hint's revision", async () => {
    const list = make();
    await list.load();
    const out = deferred<Answer>();
    answers.mockReturnValueOnce(out.promise);
    list.invalidate({ revision: "r2" });
    await vi.advanceTimersByTimeAsync(0);
    list.invalidate({ revision: "r3" }); // lands while that read is out
    out.resolve({ body: page("r3", [row("a", 3)]) });
    await vi.advanceTimersByTimeAsync(5_000);
    expect(reads().map((r) => r.since ?? "first")).toEqual(["first", "r1"]);
    expect(list.getSnapshot().rows.map((r) => r.rank)).toEqual([3, 1]);
  });

  it("still reads after it when the read came back short of the hint", async () => {
    const list = make();
    await list.load();
    const out = deferred<Answer>();
    answers.mockReturnValueOnce(out.promise).mockReturnValue({ body: page("r3") });
    list.invalidate({ revision: "r2" });
    await vi.advanceTimersByTimeAsync(0);
    list.invalidate({ revision: "r3" });
    out.resolve({ body: page("r2") });
    await vi.advanceTimersByTimeAsync(2_000);
    expect(reads().map((r) => r.since ?? "first")).toEqual(["first", "r1", "r2"]);
  });

  it("reads after it for an invalidation without a revision (a card, a setting), even at the hint's revision", async () => {
    const list = make();
    await list.load();
    const out = deferred<Answer>();
    answers.mockReturnValueOnce(out.promise).mockReturnValue({ body: page("r2") });
    list.invalidate({ revision: "r2" });
    await vi.advanceTimersByTimeAsync(0);
    list.invalidate();
    out.resolve({ body: page("r2") });
    await vi.advanceTimersByTimeAsync(2_000);
    expect(reads()).toHaveLength(3);
  });

  it("drops a window's read when a read someone asked for reached the hint meanwhile", async () => {
    const list = make();
    await list.load();
    list.invalidate({ revision: "r2" }); // opens a window: reads at once
    answers.mockReturnValueOnce({ body: page("r2") });
    await vi.advanceTimersByTimeAsync(0);
    list.invalidate({ revision: "r3" }); // inside the window: waits for its end
    answers.mockReturnValueOnce({ body: page("r3") });
    await list.load(); // e.g. a filter change's or a retry's read
    await vi.advanceTimersByTimeAsync(5_000);
    expect(reads()).toHaveLength(3);
  });

  it("a section's held hint reads up to the newest revision held, not the first", async () => {
    const section = new SectionList<Row>("/sessions", (r) => r.id, compare, undefined, undefined, { counts: false });
    await section.load();
    const out = deferred<Answer>();
    answers.mockReturnValueOnce(out.promise).mockReturnValue({ body: page("r4") });
    section.invalidate({ revision: "r2" }); // no since/changed: read
    await vi.advanceTimersByTimeAsync(0);
    section.invalidate({ revision: "r3" }); // held to the window's end while the read is out
    section.invalidate({ revision: "r4" });
    out.resolve({ body: page("r3") });
    await vi.advanceTimersByTimeAsync(2_000);
    expect(reads().map((r) => r.since ?? "first")).toEqual(["first", "r1", "r3"]);
    section.invalidate({ revision: "r4" }); // reached: no read
    await vi.advanceTimersByTimeAsync(5_000);
    expect(reads()).toHaveLength(3);
  });
});

describe("SessionList: a delta the same as the last one is a 304", () => {
  const withCounts = () => make({ pageCounts: () => true });

  it("sends the last delta's validator while it stands at that delta's revision, and keeps rows and counts on a 304", async () => {
    answers.mockReturnValueOnce({ body: { ...page("r1", [row("a", 2), row("b", 1)]), counts: counts("r1") } });
    const list = withCounts();
    await list.load();
    answers.mockReturnValueOnce({ body: { ...page("r2", [row("a", 3)]), counts: counts("r2") }, headers: { ETag: 'W/"sd1-a"' } });
    await list.load();
    const before = list.getSnapshot();
    const changed = vi.fn();
    list.subscribe(changed);
    answers.mockReturnValueOnce({ status: 304, headers: { ETag: 'W/"sd1-a"', [LIST_REVISION_HEADER]: "r3" } });
    list.invalidate({ revision: "r3" });
    await vi.advanceTimersByTimeAsync(0);
    expect(reads().map((r) => [r.since ?? "first", r.inm])).toEqual([["first", undefined], ["r1", undefined], ["r2", 'W/"sd1-a"']]);
    expect(reads().at(-1)).toMatchObject({ with_counts: "1" });
    expect(list.getSnapshot().rows).toBe(before.rows);
    expect(list.getSnapshot().counts).toBe(before.counts);
    // the hint the 304 reached needs no read; the next one sends the validator again, from the revision it reached
    list.invalidate({ revision: "r3" });
    await vi.advanceTimersByTimeAsync(5_000);
    expect(reads()).toHaveLength(3);
    answers.mockReturnValueOnce({ body: { ...page("r4"), counts: counts("r4", 2) }, headers: { ETag: 'W/"sd1-b"' } });
    list.invalidate({ revision: "r4" });
    await vi.advanceTimersByTimeAsync(2_000);
    expect(reads().at(-1)).toMatchObject({ since: "r3", inm: 'W/"sd1-a"' });
    expect(list.getSnapshot().counts?.state.working).toBe(2);
    expect(changed).toHaveBeenCalled();
  });

  it("a 304 without the revision header reads a fresh first page", async () => {
    const list = withCounts();
    answers.mockReturnValueOnce({ body: { ...page("r1"), counts: counts("r1") } });
    await list.load();
    answers.mockReturnValueOnce({ body: { ...page("r2"), counts: counts("r2") }, headers: { ETag: 'W/"sd1-a"' } });
    await list.load();
    answers.mockReturnValueOnce({ status: 304 }).mockReturnValueOnce({ body: { ...page("r3"), counts: counts("r3") } });
    await list.load();
    expect(reads().map((r) => [r.since ?? "first", r.inm])).toEqual([["first", undefined], ["r1", undefined], ["r2", 'W/"sd1-a"'], ["first", undefined]]);
    expect(list.getSnapshot()).toMatchObject({ error: null, loaded: true });
  });

  it("sends no validator after a delta of several pages, nor after a new baseline", async () => {
    const list = withCounts();
    answers.mockReturnValueOnce({ body: { ...page("r1"), counts: counts("r1") } });
    await list.load();
    answers.mockReturnValueOnce({ body: { ...page("r2", [], { has_more: true, next_cursor: "c" }), counts: counts("r2") }, headers: { ETag: 'W/"sd1-a"' } })
      .mockReturnValueOnce({ body: page("r2") });
    await list.load();
    answers.mockReturnValueOnce({ body: { ...page("r3"), counts: counts("r3") }, headers: { ETag: 'W/"sd1-b"' } });
    await list.load();
    expect(reads().at(-1)).toMatchObject({ since: "r2", inm: undefined });
    list.reset();
    answers.mockReturnValueOnce({ body: { ...page("r3"), counts: counts("r3") } }).mockReturnValueOnce({ body: { ...page("r4"), counts: counts("r4") } });
    await list.load();
    await list.load();
    expect(reads().at(-1)).toMatchObject({ since: "r3", inm: undefined });
  });
});

describe("SessionList: a delta leaves out counts the list already holds", () => {
  it("names the held counts' tag, keeps them when the page comes without, and takes new ones when they change", async () => {
    const list = make({ pageCounts: () => true });
    answers.mockReturnValueOnce({ body: { ...page("r1"), counts: counts("r1") }, headers: { [COUNTS_TAG_HEADER]: "c1" } });
    await list.load();
    const held = list.getSnapshot().counts;
    answers.mockReturnValueOnce({ body: page("r2", [row("a", 3)]), headers: { ETag: 'W/"d2"', [COUNTS_TAG_HEADER]: "c1" } });
    await list.load();
    expect(reads().at(-1)).toMatchObject({ since: "r1", countsMatch: "c1", with_counts: "1" });
    expect(list.getSnapshot().counts).toBe(held);
    expect(list.getSnapshot().rows.map((r) => r.rank)).toEqual([3]);
    answers.mockReturnValueOnce({ body: { ...page("r3"), counts: counts("r3", 2) }, headers: { ETag: 'W/"d3"', [COUNTS_TAG_HEADER]: "c2" } });
    await list.load();
    expect(reads().at(-1)).toMatchObject({ since: "r2", countsMatch: "c1" });
    expect(list.getSnapshot().counts?.state.working).toBe(2);
    answers.mockReturnValueOnce({ body: page("r4"), headers: { ETag: 'W/"d4"', [COUNTS_TAG_HEADER]: "c2" } });
    await list.load();
    expect(reads().at(-1)).toMatchObject({ since: "r3", countsMatch: "c2" });
    expect(list.getSnapshot().counts?.state.working).toBe(2);
  });

  it("falls back to the separate counts read when a page without counts names other counts", async () => {
    const list = make({ pageCounts: () => true });
    answers.mockReturnValueOnce({ body: { ...page("r1"), counts: counts("r1") }, headers: { [COUNTS_TAG_HEADER]: "c1" } });
    await list.load();
    answers.mockImplementation((path) => new URL(path, "https://x").searchParams.has("counts")
      ? { body: counts("r2", 2) }
      : { body: page("r2"), headers: { [COUNTS_TAG_HEADER]: "c9" } });
    await list.load();
    expect(reads().some((r) => r.counts === "1")).toBe(true);
    expect(list.getSnapshot().counts?.state.working).toBe(2);
  });

  it("sends no counts tag without one from the hub (an older hub)", async () => {
    const list = make({ pageCounts: () => true });
    answers.mockReturnValue({ body: { ...page("r1"), counts: counts("r1") } });
    await list.load();
    await list.load();
    expect(reads().map((r) => r.countsMatch)).toEqual([undefined, undefined]);
  });
});
