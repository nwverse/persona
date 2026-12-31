import { describe, expect, it } from "vitest";
import {
  initialPreviewRemotePrivateState,
  reducePreviewRemotePrivateState,
  type PreviewRemotePrivateAction,
  type PreviewRemotePrivateState,
  type RemotePrivateNeed,
} from "./preview-remote-state";

const NAV_A: RemotePrivateNeed = { kind: "navigate", url: "http://10.0.0.5/a" };
const NAV_B: RemotePrivateNeed = { kind: "navigate", url: "http://10.0.0.5/b" };
const RECONNECT: RemotePrivateNeed = { kind: "reconnect" };

describe("preview remote private authorization state machine", () => {
  it("keeps the initial gate until confirmed and rejects a stale confirm after cancellation", () => {
    let state = initialPreviewRemotePrivateState({
      remoteMode: true,
      classification: "private",
      allowPrivateNetwork: false,
    });
    expect(state).toEqual({ allowed: false, confirm: { kind: "initial" }, pendingNav: null });
    expect(reducePreviewRemotePrivateState(state, { type: "dismiss" })).toBe(state);
    state = reducePreviewRemotePrivateState(state, { type: "request", request: NAV_A });
    expect(state.confirm).toEqual({ kind: "initial" });
    state = reducePreviewRemotePrivateState(state, { type: "confirm" });
    expect(state).toEqual({ allowed: true, confirm: null, pendingNav: null });
    expect(reducePreviewRemotePrivateState(state, { type: "confirm" })).toBe(state);
  });

  it("deduplicates repeated interception/error events and keeps the latest private navigation target", () => {
    const base = initialPreviewRemotePrivateState({ remoteMode: true, classification: "public", allowPrivateNetwork: false });
    let state = reducePreviewRemotePrivateState(base, { type: "request", request: NAV_A });
    expect(reducePreviewRemotePrivateState(state, { type: "request", request: NAV_A })).toBe(state);
    state = reducePreviewRemotePrivateState(state, { type: "request", request: NAV_B });
    expect(state.confirm).toEqual(NAV_B);
    state = reducePreviewRemotePrivateState(state, { type: "request", request: RECONNECT });
    expect(state.confirm).toEqual(NAV_B);
    // Cancelling drops the request without authorizing or retaining a navigation.
    state = reducePreviewRemotePrivateState(state, { type: "dismiss" });
    expect(state).toEqual({ allowed: false, confirm: null, pendingNav: null });
    // A stale confirm after cancel is a no-op.
    expect(reducePreviewRemotePrivateState(state, { type: "confirm" })).toBe(state);
    // A later request is accepted again after cancel.
    state = reducePreviewRemotePrivateState(state, { type: "request", request: RECONNECT });
    expect(state.confirm).toEqual(RECONNECT);
    state = reducePreviewRemotePrivateState(state, { type: "confirm" });
    expect(state).toEqual({ allowed: true, confirm: null, pendingNav: null });
    expect(reducePreviewRemotePrivateState(state, { type: "request", request: NAV_A })).toBe(state);
  });

  it("hands a confirmed navigation to the reconnected stream exactly once", () => {
    let state = reducePreviewRemotePrivateState(
      initialPreviewRemotePrivateState({ remoteMode: true, classification: "public", allowPrivateNetwork: false }),
      { type: "request", request: NAV_A },
    );
    state = reducePreviewRemotePrivateState(state, { type: "confirm" });
    expect(state.pendingNav).toBe(NAV_A.url);
    // Duplicate requests or reconnect asks cannot replace or clear the pending navigation.
    state = reducePreviewRemotePrivateState(state, { type: "request", request: NAV_B });
    state = reducePreviewRemotePrivateState(state, { type: "request", request: RECONNECT });
    expect(state.pendingNav).toBe(NAV_A.url);
    state = reducePreviewRemotePrivateState(state, { type: "deliverPendingNav" });
    expect(state.pendingNav).toBeNull();
    expect(reducePreviewRemotePrivateState(state, { type: "deliverPendingNav" })).toBe(state);
  });

  it("treats a navigate request as newer than a pending reconnect and ignores an empty navigation target", () => {
    let state = initialPreviewRemotePrivateState({ remoteMode: true, classification: "public", allowPrivateNetwork: false });
    state = reducePreviewRemotePrivateState(state, { type: "request", request: RECONNECT });
    state = reducePreviewRemotePrivateState(state, { type: "request", request: { kind: "navigate", url: "" } });
    expect(state.confirm).toEqual(RECONNECT);
    state = reducePreviewRemotePrivateState(state, { type: "request", request: NAV_A });
    expect(state.confirm).toEqual(NAV_A);
    state = reducePreviewRemotePrivateState(state, { type: "confirm" });
    expect(state.pendingNav).toBe(NAV_A.url);
  });
});

function rng(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

// Executable model/bounded property test: 64 fixed seeds x 96 actions cover duplicate requests, cancels, stale
// confirms, reconnects and pending-nav delivery. The oracle is the intended authorization/navigation contract.
function oracle(state: PreviewRemotePrivateState, action: PreviewRemotePrivateAction): PreviewRemotePrivateState {
  if (action.type === "request") {
    const r = action.request;
    if (r.kind === "navigate" && r.url === "") return state;
    if (state.allowed || state.confirm?.kind === "initial") return state;
    if (state.confirm === null) return { ...state, confirm: r };
    if (r.kind === "reconnect") return state;
    if (state.confirm.kind === "navigate" && state.confirm.url === r.url) return state;
    return { ...state, confirm: r };
  }
  if (action.type === "dismiss") {
    if (!state.confirm || state.confirm.kind === "initial") return state;
    return { ...state, confirm: null };
  }
  if (action.type === "confirm") {
    if (!state.confirm) return state;
    return {
      allowed: true,
      confirm: null,
      pendingNav: state.confirm.kind === "navigate" ? state.confirm.url : state.pendingNav,
    };
  }
  return state.pendingNav === null ? state : { ...state, pendingNav: null };
}

describe("bounded remote private authorization model test", () => {
  const requestPool: RemotePrivateNeed[] = [
    NAV_A,
    NAV_A,
    NAV_B,
    RECONNECT,
    RECONNECT,
    { kind: "navigate", url: "" },
  ];
  const classifications = ["private", "public", "metadata", "invalid", null];

  it("matches the authorization/pending-nav model across bounded generated traces", () => {
    for (let seed = 1; seed <= 64; seed += 1) {
      const next = rng(seed * 2654435761);
      const classification = classifications[Math.floor(next() * classifications.length)] ?? null;
      const allowPrivateNetwork = next() < 0.35;
      let state = initialPreviewRemotePrivateState({
        remoteMode: next() < 0.85,
        classification,
        allowPrivateNetwork,
      });
      const delivered: string[] = [];
      for (let step = 0; step < 96; step += 1) {
        const pick = Math.floor(next() * 10);
        let action: PreviewRemotePrivateAction;
        if (pick <= 3) {
          action = { type: "request", request: requestPool[Math.floor(next() * requestPool.length)]! };
        } else if (pick <= 5) {
          action = { type: "confirm" };
        } else if (pick <= 7) {
          action = { type: "dismiss" };
        } else {
          action = { type: "deliverPendingNav" };
        }
        const before = state;
        const expected = oracle(before, action);
        const after = reducePreviewRemotePrivateState(before, action);
        expect(after, `seed=${seed} step=${step} action=${JSON.stringify(action)} before=${JSON.stringify(before)}`).toEqual(expected);
        if (action.type === "deliverPendingNav") {
          if (before.pendingNav !== null) {
            delivered.push(before.pendingNav);
            expect(after.pendingNav).toBeNull();
          } else {
            expect(after.pendingNav).toBeNull();
          }
        }
        // Invariants: authorization never regresses; confirm never survives an authorization; pending navigation only
        // exists after authorization, and cancelled requests never authorize.
        if (before.allowed) expect(after.allowed).toBe(true);
        if (after.allowed) expect(after.confirm).toBeNull();
        if (!after.allowed) expect(after.pendingNav).toBeNull();
        if (action.type === "dismiss" && before.confirm?.kind !== "initial") {
          expect(after.allowed).toBe(before.allowed);
          expect(after.confirm).toBeNull();
        }
        if (action.type === "confirm" && before.confirm === null) {
          expect(after).toEqual(before);
        }
        state = after;
      }
      // Each delivered navigation was pending once and could not be delivered a second time without a new confirm.
      for (const url of delivered) expect(url === NAV_A.url || url === NAV_B.url).toBe(true);
      expect(state.allowed || state.pendingNav === null).toBe(true);
    }
  });
});
