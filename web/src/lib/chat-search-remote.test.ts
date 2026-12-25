import { describe, expect, it } from "vitest";
import { mergeRemoteHits, remoteHits } from "./chat-search-remote";

const reply = {
  results: [
    { session_id: "s1", machine_id: "m1", more_hits: 0, hits: [
      { item_id: "line3#0", seq: 3, role: "user", snippet: "the early parser note", ranges: [[10, 16]] as [number, number][] },
      { item_id: "line9#0", seq: 9, role: "tool", snippet: "parser output", ranges: [[0, 6], [0, 99]] as [number, number][] },
      { segment: "older", role: "assistant", snippet: "parser in an older file" },
    ] },
    { session_id: "other", machine_id: "m1", hits: [{ item_id: "line1#0", seq: 1, role: "user", snippet: "parser" }] },
  ],
  computers: [{ machine_id: "m1", status: "searched" }],
};

describe("search in chat over the whole session", () => {
  it("keeps this session's landable hits and says when the answer is not the whole chat", () => {
    const got = remoteHits(reply, "m1", "s1");
    expect(got.hits.map((h) => [h.itemId, h.seq, h.category])).toEqual([["line3#0", 3, "text"], ["line9#0", 9, "tool_output"]]);
    expect(got.hits[1]!.ranges).toEqual([[0, 6]]);
    expect(got.whole).toBe(false); // the older segment cannot be opened
    expect(remoteHits({ ...reply, results: [reply.results[1]!] }, "m1", "s1")).toEqual({ hits: [], whole: true, truncated: false });
    expect(remoteHits({ ...reply, computers: [{ machine_id: "m1", status: "partial" }] }, "m1", "s1").whole).toBe(false);
  });

  it("adds the hub's hits only for items that are not loaded", () => {
    const local = { hits: [{ itemId: "line9#0", category: "tool_input" as const, snippet: "parser", ranges: [] }], truncated: false };
    const remote = remoteHits(reply, "m1", "s1");
    const merged = mergeRemoteHits(local, remote, new Set(["line9#0", "line8#0"]), 100);
    expect(merged.hits.map((h) => h.itemId)).toEqual(["line9#0", "line3#0"]);
    expect(merged.hits[0]!.category).toBe("tool_input");
    expect(mergeRemoteHits(local, remote, new Set(["line3#0", "line9#0"]), 100).hits).toHaveLength(1);
    expect(mergeRemoteHits(local, remote, new Set(), 1)).toEqual({ hits: local.hits, truncated: true });
    expect(mergeRemoteHits(local, undefined, new Set(), 100)).toBe(local);
  });
});
