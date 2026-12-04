import { describe, expect, it } from "vitest";
import {
  availableConversationTags,
  groupConversationsByPinnedTags,
  movePinnedTag,
  pinnedConversationTags,
  tagGroupFoldedCounts,
  tagGroupFoldKey,
  togglePinnedTag,
} from "./conversation-tag-groups";
import type { Session } from "./types";

const chat = (session_id: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title: session_id,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  ...extra,
});

describe("conversation tag grouping", () => {
  it("returns no groups when pinned tags are unset (null/undefined) or empty", () => {
    const list = [chat("a", { tags: ["trip"] }), chat("b")];
    for (const chosen of [undefined, null, []]) {
      expect(pinnedConversationTags(chosen)).toEqual([]);
      const res = groupConversationsByPinnedTags(list, chosen);
      expect(res.groups).toEqual([]);
      expect(res.ungrouped.map((c) => c.session_id)).toEqual(["a", "b"]);
    }
  });

  it("assigns multi-tag conversations to only the first matching pinned tag and preserves input order", () => {
    const list = [
      chat("c1", { tags: ["trip", "planning"] }),
      chat("c2", { tags: ["trip"] }),
      chat("c3", { tags: ["planning"] }),
      chat("c4", { tags: ["other"] }),
      chat("c5"),
    ];
    const res = groupConversationsByPinnedTags(list, ["planning", "trip", "empty-tag"]);
    expect(res.groups.map((g) => [g.tag, g.items.map((c) => c.session_id)])).toEqual([
      ["planning", ["c1", "c3"]],
      ["trip", ["c2"]],
      ["empty-tag", []],
    ]);
    expect(res.ungrouped.map((c) => c.session_id)).toEqual(["c4", "c5"]);
  });

  it("normalizes duplicates/whitespace and produces collision-free fold keys for Unicode and punctuation", () => {
    const list = [chat("u1", { tags: ["travel/2026"] }), chat("u2", { tags: ["计划"] })];
    const res = groupConversationsByPinnedTags(list, ["  travel/2026 ", "计划", "travel/2026", "   "]);
    expect(res.groups.map((g) => [g.tag, g.items.map((c) => c.session_id)])).toEqual([
      ["travel/2026", ["u1"]],
      ["计划", ["u2"]],
    ]);
    expect(tagGroupFoldKey("travel/2026")).not.toBe(tagGroupFoldKey("travel:2026"));
    expect(tagGroupFoldKey("计划")).toBe(`tag-group:${encodeURIComponent("计划")}`);
  });

  it("extracts sorted distinct in-use tags and supports toggle/move helpers", () => {
    const list = [
      chat("a", { tags: ["trip", "planning"] }),
      chat("b", { tags: ["planning", " ", "notes"] }),
      chat("c"),
    ];
    expect(availableConversationTags(list)).toEqual(["notes", "planning", "trip"]);
    expect(togglePinnedTag(["planning"], "trip")).toEqual(["planning", "trip"]);
    expect(togglePinnedTag(["planning", "trip"], "planning")).toEqual(["trip"]);
    expect(togglePinnedTag(["planning"], "   ")).toEqual(["planning"]);
    expect(movePinnedTag(["planning", "trip", "notes"], "trip", -1)).toEqual(["trip", "planning", "notes"]);
    expect(movePinnedTag(["planning", "trip", "notes"], "trip", 1)).toEqual(["planning", "notes", "trip"]);
    expect(movePinnedTag(["planning", "trip"], "planning", -1)).toEqual(["planning", "trip"]);
    expect(movePinnedTag(["planning", "trip"], "trip", 1)).toEqual(["planning", "trip"]);
  });

  it("summarizes folded group counts by priority without double counting a chat", () => {
    const items = [
      chat("needs", { state: "needs_you" }),
      chat("dir-needs", { state: "idle" }),
      chat("work", { state: "working", status: "working" }),
      chat("unread", { state: "unread", status: "done" }),
      chat("idle", { state: "idle" }),
    ];
    const counts = new Map([["dir-needs", { needs_you: 1 }]]);
    expect(tagGroupFoldedCounts(items, counts, (s) => s.state === "unread")).toEqual({
      needs_you: 2,
      working: 1,
      bg_waiting: 0,
      unread: 1,
    });
  });
});
