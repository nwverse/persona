// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ItemsEvent } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import { clearMemoryPages, writeMemoryPage, feedCacheScope } from "../../lib/feed-cache";

interface Pending {
  url: string;
  resolve: (p: ItemsPage) => void;
  reject: (e: unknown) => void;
}
const calls: Pending[] = [];
const listeners = new Map<string, { items?: (e: ItemsEvent) => void; reconnected?: () => void }>();

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (url: string) => new Promise((resolve, reject) => calls.push({ url, resolve, reject })),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  listenSession: (mid: string, sid: string, h: { items?: (e: ItemsEvent) => void; reconnected?: () => void }) => {
    const k = `${mid}/${sid}`;
    listeners.set(k, h);
    return () => {
      listeners.delete(k);
    };
  },
  send: () => {},
}));

import { useTranscript, type Transcript } from "./useTranscript";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let shown: Transcript;

function Probe({ sid }: { sid: string }) {
  shown = useTranscript("m", sid);
  return null;
}

const render = (sid: string) => act(() => root.render(<Probe key={sid} sid={sid} />));
const item = (id: string, seq: number, text = id, role: Item["role"] = "assistant"): Item => ({
  id,
  seq,
  role,
  kind: "text",
  text,
});

async function answer(parts: string[], page: ItemsPage) {
  const i = calls.findIndex((c) => parts.every((p) => c.url.includes(p)));
  expect(i, `expected request matching ${parts.join(" ")}`).toBeGreaterThanOrEqual(0);
  const [c] = calls.splice(i, 1);
  await act(async () => {
    c.resolve(page);
    await vi.dynamicImportSettled();
  });
}

async function failCall(parts: string[], err = new Error("offline")) {
  const i = calls.findIndex((c) => parts.every((p) => c.url.includes(p)));
  expect(i, `expected request matching ${parts.join(" ")}`).toBeGreaterThanOrEqual(0);
  const [c] = calls.splice(i, 1);
  await act(async () => {
    c.reject(err);
    await vi.dynamicImportSettled();
  });
}

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem("persona.token", "tok");
  calls.length = 0;
  listeners.clear();
  clearMemoryPages();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearMemoryPages();
  localStorage.clear();
  vi.useRealTimers();
});

describe("useTranscript prefix-preserving tail reconciliation", () => {
  it("preserves earlier loaded pages, replaceEpoch, and contiguous WS cursor across projected tail graduation", async () => {
    render("agy-main");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      to_seq: 180,
      items: [
        item("u10#0", 175, "older visible prompt", "user"),
        item("a10#0", 176, "older visible reply"),
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(0);

    // Reader loads older history turns.
    act(() => void shown.loadEarlier());
    await answer(["before_seq=175"], {
      history: "agy:h1",
      has_more: true,
      items: [
        item("u1#0", 1, "very old prompt", "user"),
        item("a1#0", 2, "very old reply"),
      ],
    });
    expect(shown.items.map((i) => i.id)).toEqual(["u1#0", "a1#0", "u10#0", "a10#0", "u11#0", "a11#0"]);

    // Background turn streams synthetic steps 181..195 over WS under h1.
    const ws = listeners.get("m/agy-main")?.items!;
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-main",
        history: "agy:h1",
        from_seq: 180,
        to_seq: 195,
        items: [
          item("u12#0", 181, "bg prompt", "user"),
          item("syn#1", 182, "synthetic tool"),
          item("syn#2", 195, "synthetic final"),
        ],
      });
    });
    expect(shown.items.at(-1)?.seq).toBe(195);

    // Export graduates projected turn 12 to committed transcript: history rotates to agy:h2 and tail seqs shrink to 192.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-main",
        history: "agy:h2",
        from_seq: 0,
        to_seq: 192,
        items: [],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 192,
      items: [
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
        item("u12#0", 191, "bg prompt", "user"),
        item("a12#0", 192, "graduated bg answer"),
      ],
    });

    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.hasMore).toBe(true);
    expect(shown.history).toBe("agy:h2");
    expect(shown.items.map((i) => `${i.seq}:${i.id}`)).toEqual([
      "1:u1#0",
      "2:a1#0",
      "175:u10#0",
      "176:a10#0",
      "179:u11#0",
      "180:a11#0",
      "191:u12#0",
      "192:a12#0",
    ]);

    // Subsequent WS push at seq 193 must attach contiguously without gap-fill triggers because covered was reset to 192.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-main",
        history: "agy:h2",
        from_seq: 192,
        to_seq: 193,
        items: [item("u13#0", 193, "next prompt", "user")],
      });
    });
    expect(shown.items.at(-1)?.seq).toBe(193);
    expect(calls).toHaveLength(0);
  });

  it("still bumps replaceEpoch and replaces fully on a real rewind below the committed watermark", async () => {
    render("agy-rewind");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      to_seq: 180,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
        item("u11#0", 179, "turn 11", "user"),
        item("a11#0", 180, "answer 11"),
      ],
    });
    act(() => void shown.loadEarlier());
    await answer(["before_seq=175"], {
      history: "agy:h1",
      has_more: true,
      items: [item("u1#0", 1, "old prompt", "user")],
    });

    const ws = listeners.get("m/agy-rewind")?.items!;
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-rewind",
        history: "agy:h2",
        from_seq: 0,
        to_seq: 176,
        items: [],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 176,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
      ],
    });

    expect(shown.replaceEpoch).toBe(1);
    expect(shown.reconcileEpoch).toBe(0);
    expect(shown.items.map((i) => i.id)).toEqual(["u10#0", "a10#0"]);
  });

  it("drops unfolded from_seq:0 rewrite pushes and split >512KiB continuation frames without unfolding folds or leaking < pageFirstSeq items", async () => {
    render("agy-split");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      committed_to_seq: 180,
      to_seq: 180,
      items: [
        item("u10#0", 174, "older prompt", "user"),
        { id: "fold-10", seq: 175, role: "assistant", kind: "fold", fold: { items: 2, tools: 1, thoughts: 1, through_seq: 177, through_id: "tool10#0" } },
        item("a10#0", 178, "older reply"),
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
      ],
    });

    const ws = listeners.get("m/agy-split")?.items!;
    // Unfolded full-history rewrite push split across two frames (0..120 before commitPage, 120..192 arriving AFTER commitPage).
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 0,
        to_seq: 120,
        items: [
          item("unloaded#1", 1, "unloaded prompt", "user"),
          item("unloaded#2", 50, "unloaded step"),
        ],
      });
    });
    expect(calls.some((c) => c.url.includes("turns=2"))).toBe(true);

    // Also test a split continuation arriving BEFORE commitPage (0..176 skipped, 176..192 continuation with unfolded fold-10 steps).
    // Here send commitPage first so frame 2 arrives AFTER commitPage (`replacing === false`).
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      committed_to_seq: 192,
      to_seq: 192,
      items: [
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed reply"),
        item("u12#0", 191, "graduated prompt", "user"),
        item("a12#0", 192, "graduated answer"),
      ],
    });

    // Late split continuation frame arriving AFTER commitPage with < pageFirstSeq and unfolded fold-10 items: must be dropped!
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 120,
        to_seq: 192,
        items: [
          item("unloaded#3", 121, "late unloaded step"),
          { id: "thought10#0", seq: 175, role: "assistant", kind: "thinking", text: "should stay folded" },
          { id: "tool10#0", seq: 177, role: "assistant", kind: "tool_use", tool_use_id: "tu_10", text: "tool" },
          item("u12#0", 191, "graduated prompt", "user"),
          item("a12#0", 192, "graduated answer"),
        ],
      });
    });

    // Rogue non-replay frame containing < itemsRef.current[0].seq items when hasMore=true must also be rejected.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 192,
        to_seq: 192,
        items: [item("rogue-pre#0", 10, "pre-page item")],
      });
    });

    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.hasMore).toBe(true);
    expect(shown.items.map((i) => i.id)).toEqual(["u10#0", "fold-10", "a10#0", "u11#0", "a11#0", "u12#0", "a12#0"]);

    // Subsequent genuine live push after 192 attaches cleanly.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h2",
        from_seq: 192,
        to_seq: 193,
        items: [item("u13#0", 193, "new turn", "user")],
      });
    });
    expect(shown.items.at(-1)?.id).toBe("u13#0");

    // Second rotation where a split continuation arrives BEFORE commitPage alongside an in-flight genuine push (195).
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h3",
        from_seq: 0,
        to_seq: 177,
        items: [
          item("unloaded#1", 1, "unloaded", "user"),
          { id: "thought10#0", seq: 175, role: "assistant", kind: "thinking", text: "must not unfold" },
        ],
      });
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h3",
        from_seq: 177,
        to_seq: 194,
        items: [
          { id: "tool10#0", seq: 177, role: "assistant", kind: "tool_use", tool_use_id: "tu_10", text: "must not unfold" },
          item("a13#0", 194, "graduated answer 13"),
        ],
      });
      ws({
        machine_id: "m",
        session_id: "agy-split",
        history: "agy:h3",
        from_seq: 194,
        to_seq: 195,
        items: [item("u14#0", 195, "in-flight prompt", "user")],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h3",
      has_more: true,
      committed_to_seq: 194,
      to_seq: 194,
      items: [
        item("u12#0", 191, "graduated prompt", "user"),
        item("a12#0", 192, "graduated answer"),
        item("u13#0", 193, "new turn", "user"),
        item("a13#0", 194, "graduated answer 13"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(2);
    expect(shown.items.map((i) => i.id)).toEqual([
      "u10#0", "fold-10", "a10#0", "u11#0", "a11#0", "u12#0", "a12#0", "u13#0", "a13#0", "u14#0",
    ]);
  });

  it("does not inflate committedWatermark on WS replay omitting committed_to_seq, and respects explicit committed_to_seq", async () => {
    render("agy-proj");
    await answer(["turns=2"], {
      history: "agy:s1:projected:live1",
      has_more: true,
      committed_to_seq: 180,
      to_seq: 195,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed answer"),
        item("u12#0", 181, "projected prompt", "user"),
        item("syn#1", 195, "projected step"),
      ],
    });

    const ws = listeners.get("m/agy-proj")?.items!;
    // Reconnect WS backlog replay omits committed_to_seq while to_seq=195: watermark must remain 180, not inflate to 195.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-proj",
        history: "agy:s1:projected:live1",
        backlog: true,
        has_more: true,
        to_seq: 195,
        items: [
          item("u11#0", 179, "committed prompt", "user"),
          item("a11#0", 180, "committed answer"),
          item("u12#0", 181, "projected prompt", "user"),
          item("syn#1", 195, "projected step"),
        ],
      });
    });

    // Export graduates turn 12 to committed seq 192 (< 195, >= 180): must reconcile cleanly!
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-proj",
        history: "agy:s1:projected:export1",
        from_seq: 0,
        to_seq: 192,
        items: [],
      });
    });
    await answer(["turns=2"], {
      history: "agy:s1:projected:export1",
      has_more: true,
      to_seq: 192,
      items: [
        item("u11#0", 179, "committed prompt", "user"),
        item("a11#0", 180, "committed answer"),
        item("u12#0", 191, "projected prompt", "user"),
        item("a12#0", 192, "graduated answer"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.items.at(-1)?.seq).toBe(192);

    // Explicit committed_to_seq on WS replay is honored.
    act(() => {
      ws({
        machine_id: "m",
        session_id: "agy-proj",
        history: "agy:s1:projected:export1",
        backlog: true,
        has_more: true,
        committed_to_seq: 192,
        to_seq: 198,
        items: [
          item("u11#0", 179, "committed prompt", "user"),
          item("a11#0", 180, "committed answer"),
          item("u12#0", 191, "projected prompt", "user"),
          item("a12#0", 192, "graduated answer"),
          item("u13#0", 193, "next projected", "user"),
          item("syn#2", 198, "next step"),
        ],
      });
    });
    act(() => {
      ws({ machine_id: "m", session_id: "agy-proj", history: "agy:s1:projected:export2", from_seq: 0, to_seq: 194, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:s1:projected:export2",
      has_more: true,
      to_seq: 194,
      items: [
        item("u12#0", 191, "projected prompt", "user"),
        item("a12#0", 192, "graduated answer"),
        item("u13#0", 193, "next projected", "user"),
        item("a13#0", 194, "graduated 13"),
      ],
    });
    expect(shown.replaceEpoch).toBe(0);
    expect(shown.reconcileEpoch).toBe(2);
  });

  it("retains in-overlap expandFold across graduation and triggers after_seq pull on gapped WS pushes during graduation", async () => {
    vi.useFakeTimers();
    render("agy-fold");
    const foldInOverlap: Item = {
      id: "fold-11",
      seq: 179,
      role: "assistant",
      kind: "fold",
      fold: { items: 2, tools: 1, thoughts: 1, through_seq: 180, through_id: "tool11#0" },
    };
    const foldOutsideOverlap: Item = {
      id: "fold-tail",
      seq: 183,
      role: "assistant",
      kind: "fold",
      fold: { items: 1, tools: 1, thoughts: 0, through_seq: 184, through_id: "tool12#0" },
    };
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      committed_to_seq: 181,
      to_seq: 185,
      items: [
        item("u10#0", 175, "turn 10", "user"),
        item("a10#0", 176, "answer 10"),
        item("u11#0", 178, "turn 11", "user"),
        foldInOverlap,
        item("a11#0", 181, "answer 11"),
        item("u12#0", 182, "turn 12", "user"),
        foldOutsideOverlap,
        item("syn#1", 185, "live tail"),
      ],
    });

    // Expand both folds before graduation.
    const expandA = shown.expandFold(foldInOverlap);
    await answer(["from_seq=179", "through_seq=180"], {
      items: [
        { id: "thought11#0", seq: 179, role: "assistant", kind: "thinking", text: "thought 11" },
        { id: "tool11#0", seq: 180, role: "assistant", kind: "tool_use", tool_use_id: "tu_11", text: "tool 11" },
      ],
    });
    expect(await expandA).toBe(true);

    const expandB = shown.expandFold(foldOutsideOverlap);
    await answer(["from_seq=183", "through_seq=184"], {
      items: [{ id: "tool12#0", seq: 183, role: "assistant", kind: "tool_use", tool_use_id: "tu_12", text: "tool 12" }],
    });
    expect(await expandB).toBe(true);

    // Graduation starts; meanwhile an in-flight gapped WS push (from_seq=195 > pageTo=192) arrives under agy:h2.
    const ws = listeners.get("m/agy-fold")?.items!;
    act(() => {
      ws({ machine_id: "m", session_id: "agy-fold", history: "agy:h2", from_seq: 0, to_seq: 192, items: [] });
      ws({
        machine_id: "m",
        session_id: "agy-fold",
        history: "agy:h2",
        from_seq: 195,
        to_seq: 196,
        items: [item("u14#0", 196, "gapped item", "user")],
      });
    });

    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      committed_to_seq: 192,
      to_seq: 192,
      items: [
        item("u11#0", 178, "turn 11", "user"),
        foldInOverlap,
        item("a11#0", 181, "answer 11"),
        item("u12#0", 191, "turn 12", "user"),
        item("a12#0", 192, "graduated answer 12"),
      ],
    });

    // In-overlap expanded fold is preserved; out-of-overlap fold was pruned; gapped item triggers after_seq=192 pull after 1500ms.
    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.items.map((i) => i.id)).toEqual([
      "u10#0", "a10#0", "u11#0", "thought11#0", "tool11#0", "a11#0", "u12#0", "a12#0", "u14#0",
    ]);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    await answer(["after_seq=192"], {
      history: "agy:h2",
      to_seq: 196,
      more_after: false,
      items: [item("u13#0", 194, "filled gap", "user"), item("u14#0", 196, "gapped item", "user")],
    });
    expect(shown.items.some((i) => i.id === "u13#0")).toBe(true);
  });

  it("does not let stale mount-time cached bounds disable tail reconciliation once authoritative history commits", async () => {
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "agy-stale-cache",
      items: [item("cached#1", 20, "stale cached")],
      hasMore: true,
      history: "agy:h0",
    });
    render("agy-stale-cache");
    // Initial authoritative page starts at seq 25 (> cached 20).
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: true,
      to_seq: 28,
      items: [item("u2#0", 25, "turn 2", "user"), item("a2#0", 28, "reply 2")],
    });
    act(() => void shown.loadEarlier());
    await answer(["before_seq=25"], {
      history: "agy:h1",
      has_more: false,
      items: [item("u1#0", 1, "turn 1", "user")],
    });

    const ws = listeners.get("m/agy-stale-cache")?.items!;
    act(() => {
      ws({ machine_id: "m", session_id: "agy-stale-cache", history: "agy:h2", from_seq: 0, to_seq: 30, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 30,
      items: [item("u2#0", 25, "turn 2", "user"), item("a2#0", 28, "reply 2"), item("a3#0", 30, "reply 3")],
    });

    expect(shown.reconcileEpoch).toBe(1);
    expect(shown.replaceEpoch).toBe(1); // only from initial skip-cache replacement, not disabled on graduation
    expect(shown.hasMore).toBe(false);
    expect(shown.items.map((i) => i.id)).toEqual(["u1#0", "u2#0", "a2#0", "a3#0"]);
  });

  it("never reconciles against unverified cached or fallback history even after ready is true", async () => {
    // 1. Failed initial read leaving cached items with hasMore=false must NOT reconcile when real page arrives.
    writeMemoryPage(feedCacheScope(), {
      machineID: "m",
      sessionID: "agy-unverified",
      items: [item("u2#0", 10, "cached prompt", "user"), item("a2#0", 11, "cached reply")],
      hasMore: false,
      history: "agy:h1",
    });
    render("agy-unverified");
    await failCall(["turns=2"], new Error("network down"));

    const wsA = listeners.get("m/agy-unverified")?.items!;
    act(() => {
      wsA({ machine_id: "m", session_id: "agy-unverified", history: "agy:h2", from_seq: 0, to_seq: 12, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 12,
      items: [item("u2#0", 10, "cached prompt", "user"), item("a2#0", 11, "cached reply"), item("a3#0", 12, "new reply")],
    });
    expect(shown.reconcileEpoch).toBe(0);
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.hasMore).toBe(true);

    // 2. Degraded fallback initial read (has_more=false) must NOT reconcile on subsequent non-fallback history rotation.
    render("agy-fallback");
    await answer(["turns=2"], {
      history: "agy:h1",
      has_more: false,
      fallback: true,
      to_seq: 11,
      items: [item("u2#0", 10, "fallback prompt", "user"), item("a2#0", 11, "fallback reply")],
    });
    const wsB = listeners.get("m/agy-fallback")?.items!;
    act(() => {
      wsB({ machine_id: "m", session_id: "agy-fallback", history: "agy:h2", from_seq: 0, to_seq: 12, items: [] });
    });
    await answer(["turns=2"], {
      history: "agy:h2",
      has_more: true,
      to_seq: 12,
      items: [item("u2#0", 10, "fallback prompt", "user"), item("a2#0", 11, "fallback reply"), item("a3#0", 12, "real reply")],
    });
    expect(shown.reconcileEpoch).toBe(0);
    expect(shown.replaceEpoch).toBe(1);
    expect(shown.hasMore).toBe(true);
  });
});

describe("useTranscript replacing-window pendingFrames history guard", () => {
  it("drops untagged stale frames (smaller and larger seq) buffered during replacing while keeping same-history pushes and clean coverage spans", async () => {
    vi.useFakeTimers();
    render("replacing-mixed");
    await answer(["turns=2"], {
      history: "opencode:s1",
      has_more: false,
      to_seq: 400,
      items: [
        item("db-399", 399, "earlier prompt", "user"),
        item("db-400", 400, "earlier reply"),
      ],
    });

    const ws = listeners.get("m/replacing-mixed")?.items!;
    // Cross-history push triggers replacing with pendingHistory = "opencode:s1:live".
    act(() => {
      ws({
        machine_id: "m",
        session_id: "replacing-mixed",
        history: "opencode:s1:live",
        from_seq: 119,
        to_seq: 120,
        items: [item("live-120", 120, "live seq 120")],
      });
    });
    expect(shown.replacing).toBe(true);

    // Server already flipped back to "opencode:s1": conflicting history triggers rewritten() with empty pendingHistory.
    await answer(["turns=2"], {
      history: "opencode:s1",
      has_more: false,
      to_seq: 401,
      items: [
        item("db-399", 399, "earlier prompt", "user"),
        item("db-400", 400, "earlier reply"),
        item("db-401", 401, "db reply 401"),
      ],
    });
    expect(shown.replacing).toBe(true);
    expect(calls).toHaveLength(1);

    // During the replacement read, buffer both untagged stale frames (smaller seq 121 and gapped larger seq 900)
    // and a valid same-history incremental push (seq 402).
    act(() => {
      ws({
        machine_id: "m",
        session_id: "replacing-mixed",
        from_seq: 120,
        to_seq: 121,
        items: [item("stale-121", 121, "stale smaller seq")],
      });
      ws({
        machine_id: "m",
        session_id: "replacing-mixed",
        from_seq: 899,
        to_seq: 900,
        items: [item("stale-900", 900, "stale gapped seq")],
      });
      ws({
        machine_id: "m",
        session_id: "replacing-mixed",
        history: "opencode:s1",
        from_seq: 401,
        to_seq: 402,
        items: [item("db-402", 402, "valid live push")],
      });
    });

    await answer(["turns=2"], {
      history: "opencode:s1",
      has_more: false,
      to_seq: 401,
      items: [
        item("db-399", 399, "earlier prompt", "user"),
        item("db-400", 400, "earlier reply"),
        item("db-401", 401, "db reply 401"),
      ],
    });

    expect(shown.replacing).toBe(false);
    expect(shown.history).toBe("opencode:s1");
    expect(shown.items.map((i) => `${i.seq}:${i.id}`)).toEqual([
      "399:db-399",
      "400:db-400",
      "401:db-401",
      "402:db-402",
    ]);

    // Dropped stale-900 must not poison spans or trigger a spurious gap fill; next contiguous push attaches cleanly.
    await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
    expect(calls).toHaveLength(0);
    act(() => {
      ws({
        machine_id: "m",
        session_id: "replacing-mixed",
        history: "opencode:s1",
        from_seq: 402,
        to_seq: 403,
        items: [item("db-403", 403, "next contiguous push")],
      });
    });
    expect(shown.items.at(-1)?.id).toBe("db-403");
    await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
    expect(calls).toHaveLength(0);
  });

  it("drops mismatched-history pendingFrames when a replacing fallback page commits with a different history", async () => {
    render("replacing-fallback-mismatch");
    const ws = listeners.get("m/replacing-fallback-mismatch")?.items!;

    // Empty rewrite announcement arrives with :live before initial read settles (screen stays empty).
    act(() => {
      ws({
        machine_id: "m",
        session_id: "replacing-fallback-mismatch",
        history: "opencode:s1:live",
        from_seq: 0,
        to_seq: 0,
        items: [],
      });
    });

    // Initial read conflicts with pendingHistory -> enters replacing with empty screen.
    await answer(["turns=2"], {
      history: "opencode:s1",
      has_more: true,
      to_seq: 400,
      items: [item("db-399", 399, "q", "user"), item("db-400", 400, "a")],
    });
    expect(shown.replacing).toBe(true);

    // Buffer both an explicitly tagged :live frame and an untagged frame inheriting pendingHistory = ":live".
    act(() => {
      ws({
        machine_id: "m",
        session_id: "replacing-fallback-mismatch",
        history: "opencode:s1:live",
        from_seq: 120,
        to_seq: 121,
        items: [item("live-121", 121, "live 121")],
      });
      ws({
        machine_id: "m",
        session_id: "replacing-fallback-mismatch",
        from_seq: 121,
        to_seq: 122,
        items: [item("live-122", 122, "live 122")],
      });
    });

    // Replacement read degrades to a fallback page in "opencode:s1": must NOT merge ":live" pendingFrames above seq 399.
    await answer(["turns=2"], {
      history: "opencode:s1",
      has_more: true,
      to_seq: 400,
      partial: true,
      fallback: true,
      items: [
        item("db-399", 399, "earlier prompt", "user"),
        item("db-400", 400, "earlier reply"),
      ],
    });

    expect(shown.replacing).toBe(false);
    expect(shown.history).toBe("opencode:s1");
    expect(shown.items.map((i) => `${i.seq}:${i.id}`)).toEqual([
      "399:db-399",
      "400:db-400",
    ]);
  });

  it("drops untagged stale frames when a failed replacement read recovers via replacementReplay while preserving same-history pushes", async () => {
    render("replacing-replay-recovery");
    await answer(["turns=2"], {
      history: "opencode:s1",
      has_more: false,
      to_seq: 400,
      items: [item("db-399", 399, "q", "user"), item("db-400", 400, "a")],
    });

    const ws = listeners.get("m/replacing-replay-recovery")?.items!;
    act(() => {
      ws({
        machine_id: "m",
        session_id: "replacing-replay-recovery",
        history: "opencode:s1:live",
        from_seq: 119,
        to_seq: 120,
        items: [item("live-120", 120, "live 120")],
      });
    });
    await answer(["turns=2"], {
      history: "opencode:s1",
      has_more: false,
      to_seq: 400,
      items: [item("db-399", 399, "q", "user"), item("db-400", 400, "a")],
    });
    expect(shown.replacing).toBe(true);

    act(() => {
      // Stale untagged smaller-seq frame arrives before replacementReplay establishes pendingHistory.
      ws({
        machine_id: "m",
        session_id: "replacing-replay-recovery",
        from_seq: 120,
        to_seq: 121,
        items: [item("stale-121", 121, "stale smaller seq")],
      });
      // Authoritative replay for "opencode:s1" followed by a same-history live push.
      ws({
        machine_id: "m",
        session_id: "replacing-replay-recovery",
        history: "opencode:s1",
        has_more: false,
        to_seq: 400,
        items: [item("db-399", 399, "q", "user"), item("db-400", 400, "a")],
      });
      ws({
        machine_id: "m",
        session_id: "replacing-replay-recovery",
        history: "opencode:s1",
        from_seq: 400,
        to_seq: 401,
        items: [item("db-401", 401, "live after replay")],
      });
    });

    await failCall(["turns=2"]);

    expect(shown.replacing).toBe(false);
    expect(shown.history).toBe("opencode:s1");
    expect(shown.items.map((i) => `${i.seq}:${i.id}`)).toEqual([
      "399:db-399",
      "400:db-400",
      "401:db-401",
    ]);
  });

  it("keeps buffering untagged pushes for legacy backends that omit history on both pages and pushes", async () => {
    render("legacy-no-history");
    await answer(["turns=2"], {
      has_more: false,
      to_seq: 10,
      items: [item("p10", 10, "initial")],
    });

    const ws = listeners.get("m/legacy-no-history")?.items!;
    act(() => { void shown.refresh?.(); });
    act(() => {
      ws({
        machine_id: "m",
        session_id: "legacy-no-history",
        from_seq: 10,
        to_seq: 11,
        items: [item("p11", 11, "live push")],
      });
    });
    await answer(["turns=2"], {
      has_more: false,
      to_seq: 10,
      items: [item("p10", 10, "initial")],
    });

    expect(shown.items.map((i) => `${i.seq}:${i.id}`)).toEqual(["10:p10", "11:p11"]);
  });
});
