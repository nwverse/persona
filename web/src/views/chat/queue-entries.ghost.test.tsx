// @vitest-environment jsdom
import { act, useRef } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { useQueueEntries, type QueueCandidate, type QueueSnapshot } from "./queue-entries";
import type { Session } from "../../lib/types";

(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type P = { s: Session; p: QueueCandidate[] };

function renderHook(use: (p: P, memory: { current?: QueueSnapshot }) => ReturnType<typeof useQueueEntries>) {
  const result = {} as { current: ReturnType<typeof useQueueEntries> };
  const C = (p: P) => {
    const memory = useRef<QueueSnapshot>(undefined);
    result.current = use(p, memory);
    return null;
  };
  const root = createRoot(document.createElement("div"));
  const rerender = (p: P) => act(() => root.render(<C {...p} />));
  return { result, rerender, root };
}

const S = (queued: string[]) => ({ queued }) as unknown as Session;
const twoSends: QueueCandidate[] = [
  { id: "one", raw: "SS", before: [] },
  { id: "two", raw: "SS", before: ["SS"] },
];
const none: QueueCandidate[] = [];
const useHook = (p: P, memory: { current?: QueueSnapshot }) => useQueueEntries(p.s, p.p, memory);

/** One delete of the second identical row (keep [0]); an old length-2 snapshot arrives after the edit push. */
function deleteSecondThenLateCopy(stale: boolean) {
  const h = renderHook(useHook);
  h.rerender({ s: S(["SS", "SS"]), p: twoSends });
  h.rerender({ s: S(["SS", "SS"]), p: none });
  const before = h.result.current.rows.map((r) => r.id);
  let finish!: (ok: boolean) => void;
  act(() => { finish = h.result.current.planEdit([0]); });
  h.rerender({ s: S(["SS"]), p: none });
  if (stale) h.rerender({ s: S(["SS", "SS"]), p: none });
  act(() => finish(true));
  h.rerender({ s: S(["SS"]), p: none });
  return { before, after: h.result.current.rows.map((r) => r.id) };
}

it("keeps the surviving id when pushes arrive in order", () =>
  expect(deleteSecondThenLateCopy(false)).toEqual({ before: ["one", "two"], after: ["one"] }));

it("does not turn the surviving row into a server placeholder when the old queue copy arrives late", () =>
  expect(deleteSecondThenLateCopy(true)).toEqual({ before: ["one", "two"], after: ["one"] }));

/** Two identical rows are deleted one after another; the first edit's stale snapshot is still in flight. The
 *  stale shape may briefly render a placeholder, but when the confirmed shape returns the real id is restored. */
it("restores the surviving id before the second delete after an older snapshot interleaves", () => {
  const h = renderHook(useHook);
  h.rerender({ s: S(["SS", "SS"]), p: twoSends });
  h.rerender({ s: S(["SS", "SS"]), p: none });
  let finishFirst!: (ok: boolean) => void;
  act(() => { finishFirst = h.result.current.planEdit([0]); });
  h.rerender({ s: S(["SS"]), p: none });
  act(() => finishFirst(true));
  // Late pre-edit copy: a placeholder may appear for the extra occurrence; the surviving row keeps "one".
  h.rerender({ s: S(["SS", "SS"]), p: none });
  expect(h.result.current.rows.map((r) => r.id)[0]).toBe("one");
  // The real post-edit push returns and must restore the kept identity (no server placeholder on that row).
  h.rerender({ s: S(["SS"]), p: none });
  expect(h.result.current.rows.map((r) => r.id)).toEqual(["one"]);
  let finishSecond!: (ok: boolean) => void;
  act(() => { finishSecond = h.result.current.planEdit([]); });
  h.rerender({ s: S([]), p: none });
  act(() => finishSecond(true));
  h.rerender({ s: S([]), p: none });
  expect(h.result.current.rows).toEqual([]);
});

/** A genuine resend of the same text after the delete carries a new candidate; it must be claimed. */
it("claims a resent identical message instead of treating it as the stale snapshot", () => {
  const h = renderHook(useHook);
  h.rerender({ s: S(["SS", "SS"]), p: twoSends });
  h.rerender({ s: S(["SS", "SS"]), p: none });
  let finish!: (ok: boolean) => void;
  act(() => { finish = h.result.current.planEdit([0]); });
  h.rerender({ s: S(["SS"]), p: none });
  const resent: QueueCandidate[] = [{ id: "three", raw: "SS", before: ["SS"] }];
  h.rerender({ s: S(["SS", "SS"]), p: resent });
  act(() => finish(true));
  expect(h.result.current.rows.map((r) => r.id)).toEqual(["one", "three"]);
  expect(h.result.current.accepted).toEqual(["three"]);
});

/** Another device sends the same text within the fence window: the real extra row must stay visible. */
it("keeps a genuine extra queue row from another device after the stale shape returns", () => {
  const h = renderHook(useHook);
  h.rerender({ s: S(["SS", "SS"]), p: twoSends });
  h.rerender({ s: S(["SS", "SS"]), p: none });
  let finish!: (ok: boolean, failed?: boolean, confirmedQueue?: string[]) => void;
  act(() => { finish = h.result.current.planEdit([0]); });
  h.rerender({ s: S(["SS"]), p: none });
  act(() => finish(true, false, ["SS"]));
  // The pre-edit shape arrives late and must render both occurrences, not be hidden.
  h.rerender({ s: S(["SS", "SS"]), p: none });
  expect(h.result.current.rows).toHaveLength(2);
  // A later session object with the same array (no new push content) must not hide the row either.
  h.rerender({ s: S(["SS", "SS"]), p: none });
  expect(h.result.current.rows).toHaveLength(2);
  // The confirmed shape returns: the surviving local row keeps its real id.
  h.rerender({ s: S(["SS"]), p: none });
  expect(h.result.current.rows.map((r) => r.id)).toEqual(["one"]);
});

/** A local resend after the stale shape is explained by its candidate and must be claimed. */
it("claims a local resend whose dispatch snapshot is the pre-edit queue", () => {
  const h = renderHook(useHook);
  h.rerender({ s: S(["SS", "SS"]), p: twoSends });
  h.rerender({ s: S(["SS", "SS"]), p: none });
  let finish!: (ok: boolean, failed?: boolean, confirmedQueue?: string[]) => void;
  act(() => { finish = h.result.current.planEdit([0]); });
  h.rerender({ s: S(["SS"]), p: none });
  act(() => finish(true, false, ["SS"]));
  h.rerender({ s: S(["SS", "SS"]), p: none }); // stale pre-edit copy
  const resent: QueueCandidate[] = [{ id: "three", raw: "SS", before: ["SS", "SS"] }];
  h.rerender({ s: S(["SS"]), p: resent });
  h.rerender({ s: S(["SS", "SS"]), p: resent });
  expect(h.result.current.rows.map((r) => r.id)).toEqual(["one", "three"]);
  expect(h.result.current.accepted).toEqual(["three"]);
});

/** A real dequeue that shortens the queue must not leave the delivered row's id on a survivor. */
it("does not pin a kept id when the queue genuinely shrinks after the edit", () => {
  const twoDistinct: QueueCandidate[] = [
    { id: "a", raw: "AA", before: [] },
    { id: "b", raw: "BB", before: [] },
    { id: "c", raw: "CC", before: ["AA", "BB"] },
  ];
  const h = renderHook(useHook);
  h.rerender({ s: S(["AA", "BB", "CC"]), p: twoDistinct });
  h.rerender({ s: S(["AA", "BB", "CC"]), p: none });
  // Delete the middle row BB: keep AA and CC.
  let finish!: (ok: boolean) => void;
  act(() => { finish = h.result.current.planEdit([0, 2]); });
  h.rerender({ s: S(["AA", "CC"]), p: none });
  act(() => finish(true));
  // The pre-edit shape arrives late, then AA is delivered and the real queue is just CC.
  h.rerender({ s: S(["AA", "BB", "CC"]), p: none });
  h.rerender({ s: S(["CC"]), p: none });
  expect(h.result.current.rows.map((r) => r.id)).toEqual(["c"]);
});

/** A refused edit rolls the fence back; the queue snapshot the server still holds is accepted again. */
it("restores the deleted row when the edit is rejected", () => {
  const h = renderHook(useHook);
  h.rerender({ s: S(["SS", "SS"]), p: twoSends });
  h.rerender({ s: S(["SS", "SS"]), p: none });
  let finish!: (ok: boolean, failed?: boolean) => void;
  act(() => { finish = h.result.current.planEdit([0]); });
  act(() => finish(false, true));
  h.rerender({ s: S(["SS", "SS"]), p: none });
  expect(h.result.current.rows.map((r) => r.id)).toEqual(["one", "two"]);
});

it("does not claim an occurrence already present at dispatch when metadata arrives late", () => {
  const root = createRoot(document.createElement("div"));
  const accepted = vi.fn();
  let session = S(["SS"]);
  let pending: QueueCandidate[] = [{ id: "new-send", raw: "SS" }];
  function Probe() {
    useQueueEntries(session, pending, undefined, accepted);
    return null;
  }
  try {
    act(() => root.render(<Probe />));
    pending = [{ ...pending[0], before: ["SS"] }];
    act(() => root.render(<Probe />));
    expect(accepted).not.toHaveBeenCalled();
  } finally {
    act(() => root.unmount());
  }
});
