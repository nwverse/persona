// @vitest-environment jsdom
// Model-based property tests for the per-conversation relay delivery flight protocol (REVIEW.md:59-62, #52050).
// Verifies cross-surface exclusion, surface-specific reservation, token-scoped release, stale-release safety,
// React hook remount/session-change projection consistency, and end-to-end QueuePanel + RefusalUpdatesPausedLine
// async failure/release interleavings against independent reference state machines.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";
import {
  createPrng,
  minimizeCounterexample,
  runMbt,
  runMbtAsync,
  type AsyncMbtModel,
  type MbtModel,
} from "../../test/mbt-engine";
import { QueuePanel } from "../shell/chat/QueuePanel";
import { RefusalUpdatesPausedLine } from "./RefusalUpdatesPausedLine";
import {
  hasRelayDeliverFlight,
  startRelayDeliverFlight,
  useRelayDeliverInFlight,
  type RelayDeliverSurface,
} from "./relay-deliver-flight";

const apiMock = vi.fn();
const toastMock = vi.fn();

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (...args: unknown[]) => apiMock(...args),
  enc: encodeURIComponent,
}));

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (...args: unknown[]) => toastMock(...args),
  };
});

const SESSIONS = ["conv_a", "conv_b", "conv_c"] as const;
type SessionId = (typeof SESSIONS)[number];
const SURFACES: readonly RelayDeliverSurface[] = ["queue", "resume"];
const SURFACE_FILTERS: readonly (RelayDeliverSurface | undefined)[] = [undefined, "queue", "resume"];

interface SessionProjection {
  any: boolean;
  queue: boolean;
  resume: boolean;
}

type FullProjection = Record<SessionId, SessionProjection>;

function snapshotStore(sessions: readonly SessionId[] = SESSIONS): FullProjection {
  const out = {} as FullProjection;
  for (const sid of sessions) {
    out[sid] = {
      any: hasRelayDeliverFlight(sid),
      queue: hasRelayDeliverFlight(sid, "queue"),
      resume: hasRelayDeliverFlight(sid, "resume"),
    };
  }
  return out;
}

function emptyRefSessions(): Record<SessionId, readonly { id: number; surface: RelayDeliverSurface }[]> {
  return { conv_a: [], conv_b: [], conv_c: [] };
}

function refProjection(
  sessions: Record<SessionId, readonly { id: number; surface: RelayDeliverSurface }[]>,
): FullProjection {
  const out = {} as FullProjection;
  for (const sid of SESSIONS) {
    const entries = sessions[sid];
    const queue = entries.some((e) => e.surface === "queue");
    const resume = entries.some((e) => e.surface === "resume");
    out[sid] = { any: entries.length > 0, queue, resume };
  }
  return out;
}

function sameProjection(a: SessionProjection, b: SessionProjection): boolean {
  return a.any === b.any && a.queue === b.queue && a.resume === b.resume;
}

function formatProjectionMismatch(
  observed: FullProjection,
  expected: FullProjection,
  prefix = "",
): string[] {
  const errors: string[] = [];
  for (const sid of SESSIONS) {
    const obs = observed[sid];
    const exp = expected[sid];
    if (!sameProjection(obs, exp)) {
      errors.push(`${prefix}${sid}: observed=${JSON.stringify(obs)} expected=${JSON.stringify(exp)}`);
    }
    if (obs.resume && obs.queue) {
      errors.push(`${prefix}${sid}: cross-surface exclusion violated (both resume and queue active)`);
    }
    if (obs.any !== (obs.queue || obs.resume)) {
      errors.push(`${prefix}${sid}: union projection mismatch (${JSON.stringify(obs)})`);
    }
  }
  return errors;
}

interface LiveHandle {
  id: number;
  sessionId: SessionId;
  surface: RelayDeliverSurface;
  release: () => void;
}

/** Module-level cleanup tracker so every test and counterexample replay starts from an idle flight store. */
const activeRunCleanup = new Set<() => void>();

function drainAllTrackedHandles() {
  for (const release of activeRunCleanup) release();
  activeRunCleanup.clear();
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  drainAllTrackedHandles();
});

afterEach(() => {
  drainAllTrackedHandles();
  apiMock.mockReset();
  toastMock.mockReset();
  document.body.innerHTML = "";
});

// ---------------------------------------------------------------------------------------------------------------
// 1. Pure protocol model-based property test (independent reference state machine, 1,000 deterministic seeds).
// ---------------------------------------------------------------------------------------------------------------

type ProtocolAction =
  | { kind: "start"; sessionId: SessionId; surface: RelayDeliverSurface }
  | { kind: "release_live"; pick: number }
  | { kind: "release_stale"; pick: number };

interface ProtocolState {
  ref: Record<SessionId, readonly { id: number; surface: RelayDeliverSurface }[]>;
  nextId: number;
  liveCount: number;
  staleCount: number;
}

interface ProtocolObserved {
  accepted?: boolean;
  targetSession: SessionId | null;
  before: FullProjection;
  after: FullProjection;
}

function createProtocolModel(hits?: Record<string, number>) {
  let liveHandles: LiveHandle[] = [];
  let staleHandles: LiveHandle[] = [];

  const bump = (key: string) => {
    if (!hits) return;
    hits[key] = (hits[key] ?? 0) + 1;
  };

  const referenceStep = (
    state: ProtocolState,
    action: ProtocolAction,
  ): { next: ProtocolState; accepted?: boolean; targetSession: SessionId | null } => {
    if (action.kind === "start") {
      const current = state.ref[action.sessionId];
      const hasAny = current.length > 0;
      const hasResume = current.some((e) => e.surface === "resume");
      const allowed = action.surface === "resume" ? !hasAny : !hasResume;
      if (!allowed) {
        return { next: state, accepted: false, targetSession: action.sessionId };
      }
      const nextId = state.nextId + 1;
      return {
        next: {
          ref: {
            ...state.ref,
            [action.sessionId]: [...current, { id: nextId, surface: action.surface }],
          },
          nextId,
          liveCount: state.liveCount + 1,
          staleCount: state.staleCount,
        },
        accepted: true,
        targetSession: action.sessionId,
      };
    }
    if (action.kind === "release_live") {
      const flattened: { sessionId: SessionId; id: number }[] = [];
      for (const sid of SESSIONS) {
        for (const entry of state.ref[sid]) flattened.push({ sessionId: sid, id: entry.id });
      }
      if (flattened.length === 0) return { next: state, targetSession: null };
      const target = flattened[action.pick % flattened.length]!;
      return {
        next: {
          ref: {
            ...state.ref,
            [target.sessionId]: state.ref[target.sessionId].filter((e) => e.id !== target.id),
          },
          nextId: state.nextId,
          liveCount: state.liveCount - 1,
          staleCount: state.staleCount + 1,
        },
        targetSession: target.sessionId,
      };
    }
    return { next: state, targetSession: null };
  };

  const model: MbtModel<ProtocolState, ProtocolAction, ProtocolObserved> = {
    name: "relay-deliver-flight-protocol",
    initial() {
      drainAllTrackedHandles();
      liveHandles = [];
      staleHandles = [];
      return {
        ref: emptyRefSessions(),
        nextId: 0,
        liveCount: 0,
        staleCount: 0,
      };
    },
    actions(state, rng) {
      const choices: ProtocolAction[] = [];
      for (const sessionId of SESSIONS) {
        for (const surface of SURFACES) {
          choices.push({ kind: "start", sessionId, surface });
        }
      }
      if (state.liveCount > 0) {
        // Weight releases so queues overlap, drain out-of-order, and re-acquire frequently.
        for (let i = 0; i < 4; i++) {
          choices.push({ kind: "release_live", pick: rng.int(Math.max(1, state.liveCount)) });
        }
      }
      if (state.staleCount > 0) {
        for (let i = 0; i < 3; i++) {
          choices.push({ kind: "release_stale", pick: rng.int(Math.max(1, state.staleCount)) });
        }
      }
      return choices;
    },
    step(state, action) {
      const before = snapshotStore();
      const refOut = referenceStep(state, action);
      let accepted: boolean | undefined;
      let targetSession = refOut.targetSession;

      if (action.kind === "start") {
        const currentBefore = state.ref[action.sessionId];
        const hadResume = currentBefore.some((e) => e.surface === "resume");
        const hadQueue = currentBefore.some((e) => e.surface === "queue");
        const release = startRelayDeliverFlight(action.sessionId, action.surface);
        accepted = release !== null;
        if (release) {
          activeRunCleanup.add(release);
          liveHandles.push({
            id: refOut.next.nextId,
            sessionId: action.sessionId,
            surface: action.surface,
            release,
          });
          if (action.surface === "resume") bump("resumeStarted");
          else bump("queueStarted");
          if (action.surface === "queue" && hadQueue) bump("concurrentQueueOverlap");
          const activeSessions = SESSIONS.filter((sid) => refOut.next.ref[sid].length > 0).length;
          if (activeSessions >= 2) bump("crossSessionParallel");
        } else {
          if (action.surface === "resume" && hadResume) bump("resumeBlockedByResume");
          if (action.surface === "resume" && hadQueue) bump("resumeBlockedByQueue");
          if (action.surface === "queue" && hadResume) bump("queueBlockedByResume");
        }
      } else if (action.kind === "release_live") {
        // Keep handle order aligned with reference flattening (session order, then insertion order).
        liveHandles.sort((a, b) => {
          const sa = SESSIONS.indexOf(a.sessionId);
          const sb = SESSIONS.indexOf(b.sessionId);
          return sa !== sb ? sa - sb : a.id - b.id;
        });
        if (liveHandles.length > 0) {
          const idx = action.pick % liveHandles.length;
          const handle = liveHandles.splice(idx, 1)[0]!;
          targetSession = handle.sessionId;
          const siblingCountBefore = state.ref[handle.sessionId].length;
          const oldestInSession = state.ref[handle.sessionId][0]?.id === handle.id;
          if (idx < liveHandles.length) bump("outOfOrderRelease");
          if (oldestInSession && siblingCountBefore > 1) bump("sameSessionOlderTokenRelease");
          handle.release();
          activeRunCleanup.delete(handle.release);
          staleHandles.push(handle);
          if (handle.surface === "queue" && siblingCountBefore > 1) {
            bump("partialQueueReleaseKeptResumeBlocked");
          }
        }
      } else if (action.kind === "release_stale") {
        if (staleHandles.length > 0) {
          const handle = staleHandles[action.pick % staleHandles.length]!;
          targetSession = handle.sessionId;
          if (state.ref[handle.sessionId].length > 0) {
            bump("staleReleaseDuringActiveFlight");
          }
          handle.release();
        }
      }

      const after = snapshotStore();
      return {
        state: refOut.next,
        observed: { accepted, targetSession, before, after },
      };
    },
    invariants({ stateBefore, stateAfter, action, observed }) {
      const problems: string[] = [];
      const expectedRef = refProjection(stateAfter.ref);

      if (action.kind === "start") {
        const beforeEntries = stateBefore.ref[action.sessionId];
        const expectedAccepted = action.surface === "resume"
          ? beforeEntries.length === 0
          : !beforeEntries.some((e) => e.surface === "resume");
        if (observed.accepted !== expectedAccepted) {
          problems.push(
            `start(${action.sessionId}, ${action.surface}): observed accepted=${String(observed.accepted)} expected=${String(expectedAccepted)}`,
          );
        }
      }

      for (const sid of SESSIONS) {
        const resumeCount = stateAfter.ref[sid].filter((e) => e.surface === "resume").length;
        if (resumeCount > 1) {
          problems.push(`${sid}: resume single-flight invariant violated (count=${resumeCount})`);
        }
      }

      problems.push(...formatProjectionMismatch(observed.after, expectedRef));

      // Session isolation: untouched sessions never change projection.
      for (const sid of SESSIONS) {
        if (sid === observed.targetSession) continue;
        if (!sameProjection(observed.before[sid], observed.after[sid])) {
          problems.push(
            `session isolation broken: action on ${String(observed.targetSession)} altered ${sid} from ${JSON.stringify(observed.before[sid])} to ${JSON.stringify(observed.after[sid])}`,
          );
        }
      }

      // Stale release must be an absolute no-op across all sessions.
      if (action.kind === "release_stale") {
        for (const sid of SESSIONS) {
          if (!sameProjection(observed.before[sid], observed.after[sid])) {
            problems.push(
              `stale release mutated ${sid} from ${JSON.stringify(observed.before[sid])} to ${JSON.stringify(observed.after[sid])}`,
            );
          }
        }
      }

      return problems;
    },
  };

  return {
    model,
    drainAndVerifyLiveness(seed: number) {
      const rng = createPrng(seed * 7919 + 17);
      // Release every remaining live handle in shuffled order, firing a stale release immediately after each.
      while (liveHandles.length > 0) {
        const idx = rng.int(liveHandles.length);
        const handle = liveHandles.splice(idx, 1)[0]!;
        handle.release();
        activeRunCleanup.delete(handle.release);
        handle.release();
      }
      for (const sid of SESSIONS) {
        expect(hasRelayDeliverFlight(sid), `seed=${seed}: ${sid} stuck after drain`).toBe(false);
        expect(hasRelayDeliverFlight(sid, "resume"), `seed=${seed}: ${sid} resume stuck after drain`).toBe(false);
        expect(hasRelayDeliverFlight(sid, "queue"), `seed=${seed}: ${sid} queue stuck after drain`).toBe(false);

        const r = startRelayDeliverFlight(sid, "resume");
        expect(r, `seed=${seed}: ${sid} failed to re-acquire resume after drain`).not.toBeNull();
        expect(startRelayDeliverFlight(sid, "queue")).toBeNull();
        expect(startRelayDeliverFlight(sid, "resume")).toBeNull();
        r!();
        r!();
        expect(hasRelayDeliverFlight(sid)).toBe(false);

        const q = startRelayDeliverFlight(sid, "queue");
        expect(q, `seed=${seed}: ${sid} failed to re-acquire queue after drain`).not.toBeNull();
        expect(startRelayDeliverFlight(sid, "resume")).toBeNull();
        q!();
        q!();
        expect(hasRelayDeliverFlight(sid)).toBe(false);
      }
    },
  };
}

// ---------------------------------------------------------------------------------------------------------------
// 2. React useRelayDeliverInFlight subscription, remount & session-switch MBT (60 deterministic seeds).
// ---------------------------------------------------------------------------------------------------------------

function FlightHookProbe({
  sessionId,
  surface,
  testId,
}: {
  sessionId: SessionId;
  surface?: RelayDeliverSurface;
  testId: string;
}) {
  const active = useRelayDeliverInFlight(sessionId, surface);
  return <span data-testid={testId} data-in-flight={String(active)} />;
}

interface ObserverSlot {
  id: "resume_slot" | "queue_slot";
  mounted: boolean;
  sessionId: SessionId;
  surface?: RelayDeliverSurface;
  host: HTMLDivElement | null;
  root: Root | null;
}

type HookAction =
  | { kind: "start"; sessionId: SessionId; surface: RelayDeliverSurface }
  | { kind: "release_live"; pick: number }
  | { kind: "release_stale"; pick: number }
  | { kind: "switch_session"; slot: "resume_slot" | "queue_slot"; sessionId: SessionId }
  | { kind: "switch_filter"; surface?: RelayDeliverSurface }
  | { kind: "unmount"; slot: "resume_slot" | "queue_slot" }
  | { kind: "remount"; slot: "resume_slot" | "queue_slot"; sessionId: SessionId };

interface HookState {
  ref: Record<SessionId, readonly { id: number; surface: RelayDeliverSurface }[]>;
  nextId: number;
  liveCount: number;
  staleCount: number;
  slots: Record<"resume_slot" | "queue_slot", { mounted: boolean; sessionId: SessionId; surface?: RelayDeliverSurface }>;
}

// ---------------------------------------------------------------------------------------------------------------
// 3. Cross-surface QueuePanel + RefusalUpdatesPausedLine seeded async interleaving MBT (32 deterministic seeds).
// ---------------------------------------------------------------------------------------------------------------

const E2E_SESSIONS = ["conv_a", "conv_b"] as const;
type E2eSessionId = (typeof E2E_SESSIONS)[number];

interface PendingApiFlight {
  reqId: number;
  sessionId: E2eSessionId;
  surface: RelayDeliverSurface;
  mountGen: number;
  resolve: (value: { queued_count: number }) => void;
  reject: (err: Error) => void;
}

type UiAction =
  | { kind: "click_deliver_now"; doubleClick: boolean }
  | { kind: "confirm_resume"; doubleClick: boolean }
  | { kind: "flip_paused"; sessionId: E2eSessionId }
  | { kind: "switch_session"; sessionId: E2eSessionId }
  | { kind: "remount" }
  | { kind: "settle"; pick: number; outcome: "resolve" | "reject" };

function makePausedCapableSession(sessionId: E2eSessionId, updatesPaused: boolean): Session {
  return {
    machine_id: "server",
    session_id: sessionId,
    title: `Chat ${sessionId}`,
    cwd: "/repo",
    assistant: true,
    state: "idle",
    status: "done",
    updated_at: "2026-06-01T12:00:00Z",
    updates_paused: updatesPaused,
    updates_paused_count: updatesPaused ? 2 : 0,
    queued: ["来自「日报」（不唤醒）：备忘"],
    queued_relayed: 1,
  };
}

const flushMicrotasks = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

describe("relay-deliver-flight model-based concurrency protocol verification (#52050)", () => {
  it("holds cross-surface exclusion, token isolation, stale-release safety and liveness across 1,000 seeded traces", () => {
    const hits: Record<string, number> = {};
    const harness = createProtocolModel(hits);

    for (let seed = 1; seed <= 1_000; seed++) {
      const result = runMbt(harness.model, seed, { steps: 45 });
      if (!result.ok) {
        const shrinkHarness = createProtocolModel();
        const minimal = minimizeCounterexample(
          shrinkHarness.model,
          result.steps.map((step) => step.action),
        );
        expect.fail(
          `Protocol invariant violated at seed=${seed}, step=${result.violation?.stepIndex}: ${result.violation?.message}\n`
            + `1-minimal counterexample (${minimal.minimized.length} ops): ${JSON.stringify(minimal.minimized)}`,
        );
      }
      harness.drainAndVerifyLiveness(seed);
    }

    // Non-vacuity reachability gates: prove every modeled concurrency interleaving actually occurred.
    for (const [metric, minimum] of Object.entries({
      resumeStarted: 1_000,
      queueStarted: 1_000,
      resumeBlockedByResume: 500,
      resumeBlockedByQueue: 500,
      queueBlockedByResume: 500,
      concurrentQueueOverlap: 300,
      partialQueueReleaseKeptResumeBlocked: 150,
      sameSessionOlderTokenRelease: 100,
      outOfOrderRelease: 300,
      staleReleaseDuringActiveFlight: 500,
      crossSessionParallel: 500,
    })) {
      expect(hits[metric] ?? 0, `non-vacuity gate failed for ${metric}`).toBeGreaterThan(minimum);
    }
  });

  it("keeps useRelayDeliverInFlight projections exact across remounts, session switches, and stale releases (60 seeded traces)", () => {
    const hits: Record<string, number> = {};
    const bump = (k: string) => { hits[k] = (hits[k] ?? 0) + 1; };

    let liveHandles: LiveHandle[] = [];
    let staleHandles: LiveHandle[] = [];
    const observers: Record<"resume_slot" | "queue_slot", ObserverSlot> = {
      resume_slot: { id: "resume_slot", mounted: false, sessionId: "conv_a", surface: undefined, host: null, root: null },
      queue_slot: { id: "queue_slot", mounted: false, sessionId: "conv_a", surface: "resume", host: null, root: null },
    };

    const mountObserver = (slot: ObserverSlot) => {
      if (!slot.host) {
        slot.host = document.createElement("div");
        document.body.appendChild(slot.host);
      }
      if (!slot.root) {
        slot.root = createRoot(slot.host);
      }
      slot.mounted = true;
      act(() => {
        slot.root!.render(
          <FlightHookProbe sessionId={slot.sessionId} surface={slot.surface} testId={slot.id} />,
        );
      });
    };

    const unmountObserver = (slot: ObserverSlot) => {
      if (slot.root) {
        act(() => slot.root!.unmount());
        slot.root = null;
      }
      slot.host?.remove();
      slot.host = null;
      slot.mounted = false;
    };

    const readObserverDom = (slot: ObserverSlot): boolean | null => {
      if (!slot.mounted || !slot.host) return null;
      const el = slot.host.querySelector<HTMLElement>(`[data-testid="${slot.id}"]`);
      if (!el) return null;
      return el.getAttribute("data-in-flight") === "true";
    };

    const expectedForSlot = (
      ref: Record<SessionId, readonly { id: number; surface: RelayDeliverSurface }[]>,
      slot: { sessionId: SessionId; surface?: RelayDeliverSurface },
    ): boolean => {
      const entries = ref[slot.sessionId];
      return slot.surface === undefined ? entries.length > 0 : entries.some((e) => e.surface === slot.surface);
    };

    interface HookObserved {
      accepted?: boolean;
      resume_slot: boolean | null;
      queue_slot: boolean | null;
    }

    const model: MbtModel<HookState, HookAction, HookObserved> = {
      name: "relay-deliver-flight-hook-subscriptions",
      initial() {
        unmountObserver(observers.resume_slot);
        unmountObserver(observers.queue_slot);
        drainAllTrackedHandles();
        liveHandles = [];
        staleHandles = [];
        observers.resume_slot.sessionId = "conv_a";
        observers.resume_slot.surface = undefined;
        observers.queue_slot.sessionId = "conv_a";
        observers.queue_slot.surface = "resume";
        mountObserver(observers.resume_slot);
        mountObserver(observers.queue_slot);
        return {
          ref: emptyRefSessions(),
          nextId: 0,
          liveCount: 0,
          staleCount: 0,
          slots: {
            resume_slot: { mounted: true, sessionId: "conv_a", surface: undefined },
            queue_slot: { mounted: true, sessionId: "conv_a", surface: "resume" },
          },
        };
      },
      actions(state, rng) {
        const choices: HookAction[] = [];
        for (const sessionId of SESSIONS) {
          for (const surface of SURFACES) {
            choices.push({ kind: "start", sessionId, surface });
          }
        }
        if (state.liveCount > 0) {
          for (let i = 0; i < 3; i++) choices.push({ kind: "release_live", pick: rng.int(state.liveCount) });
        }
        if (state.staleCount > 0) {
          choices.push({ kind: "release_stale", pick: rng.int(state.staleCount) });
        }
        for (const slotName of ["resume_slot", "queue_slot"] as const) {
          const slotState = state.slots[slotName];
          if (slotState.mounted) {
            choices.push({ kind: "unmount", slot: slotName });
            for (const sid of SESSIONS) {
              if (sid !== slotState.sessionId) choices.push({ kind: "switch_session", slot: slotName, sessionId: sid });
            }
          } else {
            for (const sid of SESSIONS) {
              choices.push({ kind: "remount", slot: slotName, sessionId: sid });
            }
          }
        }
        if (state.slots.queue_slot.mounted) {
          for (const filter of SURFACE_FILTERS) {
            if (filter !== state.slots.queue_slot.surface) {
              choices.push({ kind: "switch_filter", surface: filter });
            }
          }
        }
        return choices;
      },
      step(state, action) {
        let next = state;
        let accepted: boolean | undefined;
        const anyUnmounted = !state.slots.resume_slot.mounted || !state.slots.queue_slot.mounted;

        switch (action.kind) {
          case "start": {
            const entries = state.ref[action.sessionId];
            let release: (() => void) | null = null;
            act(() => {
              release = startRelayDeliverFlight(action.sessionId, action.surface);
            });
            accepted = release !== null;
            if (release) {
              const fn = release as () => void;
              activeRunCleanup.add(fn);
              const id = state.nextId + 1;
              liveHandles.push({ id, sessionId: action.sessionId, surface: action.surface, release: fn });
              if (anyUnmounted) bump("mutatedWhileUnmounted");
              next = {
                ...state,
                ref: { ...state.ref, [action.sessionId]: [...entries, { id, surface: action.surface }] },
                nextId: id,
                liveCount: state.liveCount + 1,
              };
            }
            break;
          }
          case "release_live": {
            const handle = liveHandles.splice(action.pick % liveHandles.length, 1)[0]!;
            act(() => handle.release());
            activeRunCleanup.delete(handle.release);
            staleHandles.push(handle);
            if (anyUnmounted) bump("mutatedWhileUnmounted");
            next = {
              ...state,
              ref: {
                ...state.ref,
                [handle.sessionId]: state.ref[handle.sessionId].filter((e) => e.id !== handle.id),
              },
              liveCount: state.liveCount - 1,
              staleCount: state.staleCount + 1,
            };
            break;
          }
          case "release_stale": {
            const handle = staleHandles[action.pick % staleHandles.length]!;
            act(() => handle.release());
            if (state.slots.resume_slot.mounted || state.slots.queue_slot.mounted) {
              bump("staleReleaseWhileMounted");
            }
            break;
          }
          case "switch_session": {
            const slot = observers[action.slot];
            if (state.ref[slot.sessionId].length > 0 || state.ref[action.sessionId].length > 0) {
              bump("sessionSwitchWhileActive");
            }
            slot.sessionId = action.sessionId;
            mountObserver(slot);
            next = {
              ...state,
              slots: {
                ...state.slots,
                [action.slot]: { ...state.slots[action.slot], sessionId: action.sessionId },
              },
            };
            break;
          }
          case "switch_filter": {
            observers.queue_slot.surface = action.surface;
            mountObserver(observers.queue_slot);
            next = {
              ...state,
              slots: {
                ...state.slots,
                queue_slot: { ...state.slots.queue_slot, surface: action.surface },
              },
            };
            break;
          }
          case "unmount": {
            unmountObserver(observers[action.slot]);
            next = {
              ...state,
              slots: {
                ...state.slots,
                [action.slot]: { ...state.slots[action.slot], mounted: false },
              },
            };
            break;
          }
          case "remount": {
            const slot = observers[action.slot];
            slot.sessionId = action.sessionId;
            mountObserver(slot);
            if (state.ref[action.sessionId].length > 0) bump("remountWhileActive");
            next = {
              ...state,
              slots: {
                ...state.slots,
                [action.slot]: { ...state.slots[action.slot], mounted: true, sessionId: action.sessionId },
              },
            };
            break;
          }
        }

        return {
          state: next,
          observed: {
            accepted,
            resume_slot: readObserverDom(observers.resume_slot),
            queue_slot: readObserverDom(observers.queue_slot),
          },
        };
      },
      invariants({ stateBefore, stateAfter, action, observed }) {
        const problems = formatProjectionMismatch(snapshotStore(), refProjection(stateAfter.ref));
        if (action.kind === "start") {
          const beforeEntries = stateBefore.ref[action.sessionId];
          const expectedAccepted = action.surface === "resume"
            ? beforeEntries.length === 0
            : !beforeEntries.some((e) => e.surface === "resume");
          if (observed.accepted !== expectedAccepted) {
            problems.push(
              `start(${action.sessionId}, ${action.surface}): observed accepted=${String(observed.accepted)} expected=${String(expectedAccepted)}`,
            );
          }
        }
        for (const slotName of ["resume_slot", "queue_slot"] as const) {
          const slotState = stateAfter.slots[slotName];
          if (!slotState.mounted) {
            if (observed[slotName] !== null) {
              problems.push(`${slotName}: unmounted slot still projected ${String(observed[slotName])}`);
            }
            continue;
          }
          const expected = expectedForSlot(stateAfter.ref, slotState);
          if (observed[slotName] !== expected) {
            problems.push(
              `${slotName}(${slotState.sessionId}, ${String(slotState.surface)}): DOM projected ${String(observed[slotName])} expected ${String(expected)}`,
            );
          }
        }
        return problems;
      },
    };

    try {
      for (let seed = 1; seed <= 60; seed++) {
        const result = runMbt(model, seed, { steps: 35 });
        if (!result.ok) {
          expect.fail(
            `Hook MBT violated at seed=${seed}, step=${result.violation?.stepIndex}: ${result.violation?.message}\n`
              + `Action: ${JSON.stringify(result.violation?.action)}`,
          );
        }
        // Drain all remaining handles and verify remounted hooks immediately observe idle & re-acquisition.
        act(() => {
          for (const handle of liveHandles) {
            handle.release();
            activeRunCleanup.delete(handle.release);
          }
        });
        liveHandles = [];
        for (const slotName of ["resume_slot", "queue_slot"] as const) {
          observers[slotName].sessionId = "conv_a";
          mountObserver(observers[slotName]);
          expect(readObserverDom(observers[slotName]), `seed=${seed}: ${slotName} stuck true after drain`).toBe(false);
        }
      }
    } finally {
      unmountObserver(observers.resume_slot);
      unmountObserver(observers.queue_slot);
    }

    for (const [metric, minimum] of Object.entries({
      remountWhileActive: 20,
      mutatedWhileUnmounted: 20,
      sessionSwitchWhileActive: 20,
      staleReleaseWhileMounted: 20,
    })) {
      expect(hits[metric] ?? 0, `non-vacuity gate failed for ${metric}`).toBeGreaterThan(minimum);
    }
  });

  it("enforces cross-surface exclusion, remount/session isolation and async failure release across QueuePanel and RefusalUpdatesPausedLine (32 seeded traces)", async () => {
    const hits: Record<string, number> = {};
    const bump = (k: string) => { hits[k] = (hits[k] ?? 0) + 1; };

    let host: HTMLDivElement | null = null;
    let root: Root | null = null;
    let mountGen = 0;
    let nextReqId = 0;
    let pending: PendingApiFlight[] = [];
    let currentSession: E2eSessionId = "conv_a";
    let pausedBySession: Record<E2eSessionId, boolean> = { conv_a: false, conv_b: true };
    let pendingSurfaceHint: RelayDeliverSurface = "queue";
    const notifyMock = vi.fn();

    const mountOrRender = () => {
      if (!host) {
        host = document.createElement("div");
        document.body.appendChild(host);
      }
      if (!root) {
        root = createRoot(host);
      }
      const session = makePausedCapableSession(currentSession, pausedBySession[currentSession]);
      act(() => {
        root!.render(
          <>
            <QueuePanel
              session={session}
              draftKey={`flight-${currentSession}`}
              canEdit
              offline={false}
              persona="Nova"
              onNotify={notifyMock}
            />
            <RefusalUpdatesPausedLine
              session={session}
              canEdit
              offline={false}
            />
          </>,
        );
      });
    };

    const unmountUi = () => {
      if (root) {
        act(() => root!.unmount());
        root = null;
      }
      host?.remove();
      host = null;
    };

    const deliverBtn = () => host?.querySelector<HTMLButtonElement>("[data-queue-deliver-now]") ?? null;
    const resumeBtn = () => host?.querySelector<HTMLButtonElement>('[data-testid="resume-updates"]') ?? null;
    const confirmBtn = () => document.body.querySelector<HTMLButtonElement>('[data-testid="confirm-resume-updates"]');

    const countPending = (sid: E2eSessionId, surface?: RelayDeliverSurface): number =>
      pending.filter((req) => req.sessionId === sid && (surface === undefined || req.surface === surface)).length;

    const assertUiAndProtocolInvariants = (label: string): string[] => {
      const problems: string[] = [];

      for (const sid of E2E_SESSIONS) {
        const resumeCount = countPending(sid, "resume");
        const queueCount = countPending(sid, "queue");
        const total = resumeCount + queueCount;

        if (resumeCount > 1) {
          problems.push(`${label}: ${sid} has ${resumeCount} concurrent resume API flights`);
        }
        if (resumeCount > 0 && queueCount > 0) {
          problems.push(`${label}: ${sid} has concurrent resume (${resumeCount}) and queue (${queueCount}) API flights`);
        }
        if (hasRelayDeliverFlight(sid) !== (total > 0)) {
          problems.push(`${label}: ${sid} store any=${String(hasRelayDeliverFlight(sid))} expected=${String(total > 0)}`);
        }
        if (hasRelayDeliverFlight(sid, "resume") !== (resumeCount > 0)) {
          problems.push(`${label}: ${sid} store resume=${String(hasRelayDeliverFlight(sid, "resume"))} expected=${String(resumeCount > 0)}`);
        }
        if (hasRelayDeliverFlight(sid, "queue") !== (queueCount > 0)) {
          problems.push(`${label}: ${sid} store queue=${String(hasRelayDeliverFlight(sid, "queue"))} expected=${String(queueCount > 0)}`);
        }
      }

      const curPaused = pausedBySession[currentSession];
      const curResumeCount = countPending(currentSession, "resume");
      const curTotalCount = countPending(currentSession);
      const dBtn = deliverBtn();
      const rBtn = resumeBtn();

      if (curPaused) {
        if (dBtn !== null) {
          problems.push(`${label}: Deliver now must be hidden while updates_paused=true on ${currentSession}`);
        }
        if (rBtn === null) {
          problems.push(`${label}: Resume updates button missing while updates_paused=true on ${currentSession}`);
        } else {
          const expectedBusy = curTotalCount > 0;
          if (rBtn.disabled !== expectedBusy) {
            problems.push(`${label}: Resume button disabled=${String(rBtn.disabled)} expected=${String(expectedBusy)} on ${currentSession}`);
          }
          if ((rBtn.getAttribute("aria-busy") === "true") !== expectedBusy) {
            problems.push(`${label}: Resume button aria-busy=${String(rBtn.getAttribute("aria-busy"))} expected=${String(expectedBusy)} on ${currentSession}`);
          }
        }
      } else {
        if (rBtn !== null) {
          problems.push(`${label}: RefusalUpdatesPausedLine must be hidden while updates_paused=false on ${currentSession}`);
        }
        if (dBtn === null) {
          problems.push(`${label}: Deliver now button missing while updates_paused=false on ${currentSession}`);
        } else if (curResumeCount > 0) {
          if (!dBtn.disabled || dBtn.getAttribute("aria-busy") !== "true") {
            problems.push(`${label}: Deliver now must be disabled and busy while resume is in flight on ${currentSession}`);
          }
        }
      }

      return problems;
    };

    const model: AsyncMbtModel<Record<string, never>, UiAction, { silentViolation?: string }> = {
      name: "relay-deliver-flight-cross-surface-ui",
      async initial() {
        unmountUi();
        apiMock.mockReset();
        toastMock.mockReset();
        notifyMock.mockReset();
        drainAllTrackedHandles();
        pending = [];
        mountGen = 1;
        currentSession = "conv_a";
        pausedBySession = { conv_a: false, conv_b: true };
        apiMock.mockImplementation((path: string) => {
          const match = /\/assistant\/conversations\/([^/]+)\/relays\/deliver$/.exec(path);
          if (!match) {
            throw new Error(`Unexpected API path in relay-deliver-flight model test: ${path}`);
          }
          const sid = decodeURIComponent(match[1]!) as E2eSessionId;
          const surface = pendingSurfaceHint;
          const reqId = ++nextReqId;
          const originMountGen = mountGen;
          return new Promise<{ queued_count: number }>((resolve, reject) => {
            pending.push({ reqId, sessionId: sid, surface, mountGen: originMountGen, resolve, reject });
          });
        });
        mountOrRender();
        return {};
      },
      actions(_state, rng) {
        const choices: UiAction[] = [
          { kind: "click_deliver_now", doubleClick: rng.bool(0.35) },
          { kind: "confirm_resume", doubleClick: rng.bool(0.35) },
          { kind: "flip_paused", sessionId: currentSession },
          { kind: "switch_session", sessionId: currentSession === "conv_a" ? "conv_b" : "conv_a" },
          { kind: "remount" },
        ];
        if (pending.length > 0) {
          for (let i = 0; i < 3; i++) {
            choices.push({
              kind: "settle",
              pick: rng.int(pending.length),
              outcome: rng.bool(0.5) ? "resolve" : "reject",
            });
          }
        }
        return choices;
      },
      async step(state, action) {
        let silentViolation: string | undefined;

        switch (action.kind) {
          case "click_deliver_now": {
            const btn = deliverBtn();
            if (btn) {
              const beforeCount = pending.length;
              pendingSurfaceHint = "queue";
              act(() => {
                btn.click();
                if (action.doubleClick) btn.click();
              });
              if (pending.length > beforeCount) bump("queueApiStarted");
            }
            break;
          }
          case "confirm_resume": {
            const beforeCount = pending.length;
            pendingSurfaceHint = "resume";
            const rBtn = resumeBtn();
            if (rBtn && !confirmBtn()) {
              act(() => rBtn.click());
            }
            const cBtn = confirmBtn();
            if (cBtn) {
              act(() => {
                cBtn.click();
                if (action.doubleClick) cBtn.click();
              });
            }
            if (pending.length > beforeCount) bump("resumeApiStarted");
            break;
          }
          case "flip_paused": {
            const nextPaused = !pausedBySession[action.sessionId];
            pausedBySession = { ...pausedBySession, [action.sessionId]: nextPaused };
            if (nextPaused && countPending(action.sessionId, "queue") > 0) bump("flippedToPausedDuringQueue");
            if (!nextPaused && countPending(action.sessionId, "resume") > 0) bump("flippedToUnpausedDuringResume");
            mountOrRender();
            break;
          }
          case "switch_session": {
            if (pending.length > 0) bump("sessionSwitchDuringFlight");
            currentSession = action.sessionId;
            mountOrRender();
            break;
          }
          case "remount": {
            if (pending.length > 0) bump("remountDuringFlight");
            unmountUi();
            mountGen += 1;
            mountOrRender();
            break;
          }
          case "settle": {
            if (pending.length > 0) {
              const idx = action.pick % pending.length;
              const req = pending.splice(idx, 1)[0]!;
              const toastsBefore = toastMock.mock.calls.length;
              const notifiesBefore = notifyMock.mock.calls.length;
              if (action.outcome === "resolve") {
                bump("settledByResolve");
                req.resolve({ queued_count: 1 });
              } else {
                bump("settledByReject");
                req.reject(new Error("simulated network failure"));
              }
              await flushMicrotasks();
              const shouldBeSilent = req.sessionId !== currentSession || req.mountGen !== mountGen;
              if (shouldBeSilent) {
                bump("lateSettleSuppressed");
                if (toastMock.mock.calls.length !== toastsBefore || notifyMock.mock.calls.length !== notifiesBefore) {
                  silentViolation = `late ${action.outcome} for ${req.sessionId} (mountGen=${req.mountGen}) emitted notification on ${currentSession} (mountGen=${mountGen})`;
                }
              }
            }
            break;
          }
        }

        return { state, observed: { silentViolation } };
      },
      invariants({ action, observed }) {
        const problems = assertUiAndProtocolInvariants(action.kind);
        if (observed.silentViolation) problems.push(observed.silentViolation);
        return problems;
      },
    };

    try {
      for (let seed = 1; seed <= 32; seed++) {
        const res = await runMbtAsync(model, seed, { steps: 30 });
        if (!res.ok) {
          expect.fail(
            `Cross-surface UI MBT violated at seed=${seed}, step=${res.violation?.stepIndex}: ${res.violation?.message}\n`
              + `Action: ${JSON.stringify(res.violation?.action)}`,
          );
        }

        // Drain all remaining in-flight API calls (mix of resolve & reject) and verify full recovery on both surfaces.
        let toggle = seed;
        while (pending.length > 0) {
          const req = pending.shift()!;
          if (++toggle % 2 === 0) req.resolve({ queued_count: 1 });
          else req.reject(new Error("drain failure"));
        }
        await flushMicrotasks();

        for (const sid of E2E_SESSIONS) {
          expect(hasRelayDeliverFlight(sid), `seed=${seed}: ${sid} leaked in-flight lock after drain`).toBe(false);
        }

        pausedBySession = { conv_a: true, conv_b: true };
        currentSession = "conv_a";
        mountOrRender();
        expect(resumeBtn()?.disabled, `seed=${seed}: resume button stuck disabled after drain`).toBe(false);

        pausedBySession = { conv_a: false, conv_b: false };
        mountOrRender();
        expect(deliverBtn()?.disabled, `seed=${seed}: deliver-now button stuck disabled after drain`).toBe(false);
      }
    } finally {
      unmountUi();
    }

    for (const [metric, minimum] of Object.entries({
      queueApiStarted: 20,
      resumeApiStarted: 20,
      flippedToPausedDuringQueue: 5,
      flippedToUnpausedDuringResume: 5,
      remountDuringFlight: 10,
      sessionSwitchDuringFlight: 10,
      settledByReject: 15,
      settledByResolve: 15,
      lateSettleSuppressed: 10,
    })) {
      expect(hits[metric] ?? 0, `non-vacuity gate failed for ${metric}`).toBeGreaterThan(minimum);
    }
  }, 15_000);
});
