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

/** Two identical rows are deleted one after another; the first edit's stale snapshot is still in flight. */
it("keeps real ids through two sequential deletes when an older snapshot interleaves", () => {
  const h = renderHook(useHook);
  h.rerender({ s: S(["SS", "SS"]), p: twoSends });
  h.rerender({ s: S(["SS", "SS"]), p: none });
  let finishFirst!: (ok: boolean) => void;
  act(() => { finishFirst = h.result.current.planEdit([0]); });
  h.rerender({ s: S(["SS"]), p: none });
  act(() => finishFirst(true));
  h.rerender({ s: S(["SS", "SS"]), p: none });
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
