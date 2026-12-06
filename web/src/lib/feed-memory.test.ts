import { describe, expect, it } from "vitest";
import { capFeedItems, capPlans, feedItemChars, rememberRevision, type FeedItem, type TaskPlan } from "./feed";

const item = (id: string, text = id): FeedItem => ({ id, conversation: "c1", at: "2026-12-06T10:00:00Z", kind: "notice", body: { text } });
const plan = (id: string): TaskPlan => ({ id, conversation: "c1", tasks: [], state: "open" });

describe("feed memory bounds", () => {
  it("keeps the newest cards when the item count is over budget", () => {
    const kept = capFeedItems([item("a"), item("b"), item("c")], 2, Number.POSITIVE_INFINITY);
    expect(kept.map((it) => it.id)).toEqual(["b", "c"]);
  });

  it("evicts old cards by estimated JSON characters and always retains the newest", () => {
    const items = [item("old", "x".repeat(100)), item("new", "y".repeat(100))];
    const kept = capFeedItems(items, 10, feedItemChars(items[0]) + 1);
    expect(kept.map((it) => it.id)).toEqual(["new"]);
  });

  it("bounds plan snapshots and revision maps", () => {
    expect(Object.keys(capPlans({ a: plan("a"), b: plan("b"), c: plan("c") }, 2))).toEqual(["b", "c"]);
    const revisions = new Map<string, number>();
    rememberRevision(revisions, "a", 1, 2);
    rememberRevision(revisions, "b", 2, 2);
    rememberRevision(revisions, "a", 3, 2); // touch a: b is now the eldest
    rememberRevision(revisions, "c", 4, 2);
    expect([...revisions.keys()]).toEqual(["a", "c"]);
  });
});
