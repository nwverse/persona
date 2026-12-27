import { afterEach, expect, it, vi } from "vitest";
import { credentialOwner } from "./api";
import {
  applyDraftReceipt, applyFeedBranchRewind, draftManager, extendFeedBranchRewindTranscript,
  feedItemChars, getFeedState, loadFeed, mergeInto,
  receiveFeedItems, retainFeedConversation, setFeedClearFloor, type FeedItem,
} from "./feed";

const message = (conversation: string, id: string, draft = id, second = 0): FeedItem => ({
  id, conversation, kind: "message", at: new Date(Date.UTC(2026, 0, 1, 0, 0, second)).toISOString(), body: { draft },
});
const list = (conversation: string) => getFeedState().feeds[conversation];

afterEach(() => vi.unstubAllGlobals());

it("merges unsorted, overlapping pages independently across conversations and clear boundaries", () => {
  const first = message("left", "a"), other = message("right", "a");
  const later = message("left", "b", "later", 1);
  receiveFeedItems([first, other, later]);
  setFeedClearFloor("left", first.at);
  const last = message("right", "a", "updated");
  const tied = message("left", "a", "again", 1);
  receiveFeedItems([later, message("right", "a", "intermediate"), first, tied, last]);
  expect(list("left")).toEqual([tied, later]);
  expect(list("left")[1]).toBe(later);
  expect(list("right")).toEqual([last]);
  expect(list("right")[0]).toBe(last);
});

it("keeps the first old duplicate for ownership and the last for body comparison", () => {
  const first = message("duplicates", "a", "first"), last = message("duplicates", "a", "last");
  // Ordinary pages already deduplicate their IDs. Seed an old list with both copies.
  const prior = [first, last];
  getFeedState().feeds[first.conversation] = prior;
  applyDraftReceipt(first, first.body, { ...last }, "source");
  expect(draftManager(first)).toBe("source");
  expect(list(first.conversation)).toBe(prior);
});

it("still compares each standalone merge input with the original list", () => {
  const old = message("direct", "a"), changed = message("direct", "a", "edited");
  const fresh = message("direct", "b"), again = message("direct", "b", "again");
  expect(mergeInto([old], [changed, old, fresh, again])).toEqual([changed, fresh, again]);
});

it("records an intermediate revision even if the final copy matches the original", async () => {
  vi.stubGlobal("localStorage", { getItem: () => "test" });
  credentialOwner();
  const old = message("replay", "a");
  receiveFeedItems([old]);
  const prior = list("replay");
  let reply!: (response: Response) => void;
  const pending = new Promise<Response>((resolve) => { reply = resolve; });
  const fetcher = vi.fn(() => pending);
  vi.stubGlobal("fetch", fetcher);
  const reading = loadFeed("replay");
  await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(1));
  receiveFeedItems([message("replay", "a", "edited"), { ...old }]);
  const added = message("replay", "b");
  reply(Response.json({ items: [message("replay", "a", "stale"), added], next_cursor: "" }));
  await reading;
  expect(list("replay")).toEqual([old, added]);
  expect(list("replay")[0]).toBe(prior[0]);
  expect(fetcher).toHaveBeenCalledTimes(1);
});

it("subtracts the replaced body at the exact character limit before clipping one character over", () => {
  const old = message("budget", "a"), latest = message("budget", "b", "", 1);
  receiveFeedItems([old, latest]);
  const draft = "x".repeat(4_000_000 - feedItemChars(old) - feedItemChars(latest));
  receiveFeedItems([message("budget", "b", draft, 1)]);
  expect(list("budget")).toHaveLength(2);
  const larger = message("budget", "b", draft + "x", 1);
  receiveFeedItems([larger]);
  expect(list("budget")).toHaveLength(1);
  expect(list("budget")[0]).toBe(larger);
});

it("bounds old ID reads on an unchanged page and when the last reader releases it", () => {
  const release = retainFeedConversation("indexed");
  const page = Array.from({ length: 128 }, (_, i) => message("indexed", String(i), "draft", i));
  let reads = 0;
  receiveFeedItems(page.map((row) => ({ ...row, get id() { reads++; return row.id; } })));
  const prior = list("indexed");
  reads = 0;
  receiveFeedItems(page.slice().reverse());
  const pageReads = reads;
  reads = 0;
  release();
  // On release the incoming and existing items are the same objects, so both sides count.
  expect(reads).toBeLessThan(12 * page.length);
  expect(pageReads).toBeLessThanOrEqual(2 * page.length);
  expect(list("indexed")).toBe(prior);
});

it("replaces a replayed card when only its causal metadata changes", () => {
  const original: FeedItem = {
    ...message("anchors", "card"),
    turn_id: "turn-1", after_item_id: "first", causal_seq: 1, causal_epoch: 1,
  };
  receiveFeedItems([original]);
  let current = original;
  for (const change of [{ turn_id: "turn-2" }, { after_item_id: "second" }, { causal_seq: 2 }, { causal_epoch: 2 }]) {
    const updated = { ...current, ...change };
    expect(mergeInto([current], [updated])[0]).toBe(updated);
    receiveFeedItems([updated]);
    expect(list("anchors")[0]).toBe(updated);
    current = updated;
  }
  const saved = list("anchors");
  receiveFeedItems([{ ...current }]);
  expect(list("anchors")).toBe(saved);
});

it("orders fresh cards by nanoseconds, breaks ties by ID and puts unknown times last", () => {
  const card = (id: string, at: string) => ({ ...message("ordering", id), at });
  const unknown = card("a", "");
  const later = card("b", "2026-01-01T00:00:00.000000002Z");
  const first = card("c", "2026-01-01T00:00:00.000000001Z");
  const tied = card("d", "2026-01-01T01:00:00.000000001+01:00");
  receiveFeedItems([unknown, later]);
  receiveFeedItems([tied, first]);
  expect(list("ordering")).toEqual([first, tied, later, unknown]);
});

it("admits a same-ID replacement when an aligned clear fence drops the buffered copy", () => {
  const c = "aligned";
  const buffered = { ...message(c, "a"), causal_seq: 3, causal_epoch: 2 };
  const next = { ...buffered, causal_epoch: 3 };
  const later = { ...message(c, "b", "later", 1), causal_seq: 4, causal_epoch: 4 };
  setFeedClearFloor(c, buffered.at);
  // Seed the provisional window before the first eligible batch fixes its generation.
  getFeedState().feeds[c] = [buffered];
  receiveFeedItems([later, next, { ...buffered, causal_epoch: 1 }]);
  expect(list(c)).toEqual([next, later]);
  expect(list(c)[0]).toBe(next);
  receiveFeedItems([buffered]);
  expect(list(c)[0]).toBe(next);
});

it("keeps active cards when an unknown rewind anchor arrives in the same or a later batch", () => {
  const conversation = "rewind-batch";
  applyFeedBranchRewind(conversation, { toTurn: 1, visibleItemIds: new Set(["visible"]) });
  const previous = { ...message(conversation, "a"), after_item_id: "visible" };
  const active = { ...message(conversation, "b", "current", 1), after_item_id: "visible" };
  const late = { ...message(conversation, "c", "later", 2), after_item_id: "late" };
  const stale = (id: string) => ({ ...message(conversation, id, "stale"), after_item_id: "late" });
  receiveFeedItems([previous]);
  receiveFeedItems([active, stale("b"), stale("a"), late]);
  expect(list(conversation)).toEqual([previous, active]);

  extendFeedBranchRewindTranscript(conversation, [{ id: "late", seq: 1 }], false);
  expect(list(conversation)).toEqual([previous, active, late]);
  expect(list(conversation)[1]).toBe(active);
});
