import { describe, expect, it } from "vitest";
import {
  applyU7Event,
  createU7State,
  heldU7Cards,
  renderU7Timeline,
  u7CardCausalSeq,
  u7CheckInvariants,
  u7EffectiveCausalSeq,
  u7TimeKey,
  type U7Event,
  type U7FeedCard,
  type U7Item,
} from "./chat-timeline-u7";

function mulberry32(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let value = state;
    value = Math.imul(value ^ (value >>> 15), value | 1);
    value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
    return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
  };
}

function shuffled<T>(values: readonly T[], rng: () => number): T[] {
  const result = [...values];
  for (let index = result.length - 1; index > 0; index--) {
    const swap = Math.floor(rng() * (index + 1));
    [result[index], result[swap]] = [result[swap]!, result[index]!];
  }
  return result;
}

type BranchHits = Record<string, number>;

function requireHits(hits: BranchHits, required: BranchHits): void {
  for (const [branch, minimum] of Object.entries(required)) {
    expect(hits[branch] ?? 0, `randomized branch was never exercised: ${branch}`).toBeGreaterThanOrEqual(minimum);
  }
}

function expectConverged(state: ReturnType<typeof createU7State>, expectedOrder: string[]): string[] {
  expect(state.defects).toEqual([]);
  const rendered = renderU7Timeline(state);
  expect(rendered).toEqual(expectedOrder);
  expect(new Set(rendered).size).toBe(rendered.length);
  expect(u7CheckInvariants(state, rendered)).toEqual([]);
  return rendered;
}

const userItem = (id: string, turn: number, at_ns: number | null, at_ms: number | null): U7Item => ({
  id, role: "user", turn, causal_seq: turn, at_ns, at_ms,
});

const assistantItem = (id: string, turn: number, at_ns: number | null, at_ms: number | null): U7Item => ({
  id, role: "assistant", turn, causal_seq: turn, at_ns, at_ms,
});

const card = (id: string, causalSeq: number | null, after: string | null, at_ns: number | null, at_ms: number | null): U7FeedCard => ({
  id, kind: "card", causal_seq: causalSeq, after_item_id: after, at_ns, at_ms,
});

describe("U7 randomized convergence properties", () => {
  it("converges under randomized WS permutations, duplicates, clock skew and optimistic echo", () => {
    const hits: BranchHits = { wsOutOfOrder: 0, wsDuplicate: 0, clockSkew: 0, held: 0, resolved: 0, optimisticEcho: 0 };
    for (let seed = 1; seed <= 24; seed++) {
      const rng = mulberry32(seed * 7919);
      const state = createU7State({ hub: { causal_fields: true, clock_skew: "hub_behind_node" }, where: `ws-seed-${seed}` });
      const skewNs = 3_000_000_000 + Math.floor(rng() * 1_000_000_000);
      const u1 = userItem("u1", 1, skewNs, Math.floor(skewNs / 1_000_000));
      const a1 = assistantItem("a1", 1, skewNs + 10, Math.floor(skewNs / 1_000_000));
      const u2 = userItem("u2", 2, 4_000_000_000, 4000);
      const f1 = card("f1", 1, "u1", 2_000_000_000, 2000);
      const f2 = card("f2", 2, "u2", 2_000_000_100, 2000);
      const events: U7Event[] = [
        { type: "hub_emits_feed", card: f1 },
        { type: "deliver_ws_feed", id: "f1" },
      ];
      for (const event of events) applyU7Event(state, event);
      if (heldU7Cards(state).includes("f1") && !renderU7Timeline(state).includes("f1")) hits.held = (hits.held ?? 0) + 1;
      // The hub card timestamp is earlier than the node user stamp: wall-clock order would put f1 before u1.
      expect(f1.at_ns as number).toBeLessThan(u1.at_ns as number);
      const emissions: U7Event[] = [
        { type: "node_emits_user_item", item: u1 },
        { type: "node_emits_assistant_item", item: a1 },
        { type: "node_emits_user_item", item: u2 },
        { type: "hub_emits_feed", card: f2 },
      ];
      for (const event of emissions) applyU7Event(state, event);
      const deliveries = shuffled([
        { type: "deliver_ws_item", id: "u1" } as U7Event,
        { type: "deliver_ws_item", id: "a1" } as U7Event,
        { type: "deliver_ws_item", id: "u2" } as U7Event,
        { type: "deliver_ws_feed", id: "f2" } as U7Event,
      ], rng);
      const orderIndex = deliveries.findIndex((event) => event.type === "deliver_ws_item" && event.id === "u1");
      const duplicate = deliveries[Math.floor(rng() * deliveries.length)]!;
      const wire = [...deliveries];
      if (orderIndex > 0) hits.wsOutOfOrder = (hits.wsOutOfOrder ?? 0) + 1;
      wire.splice(Math.floor(rng() * (wire.length + 1)), 0, duplicate);
      for (const event of wire) {
        if (event.type === "deliver_ws_item" && event.id === "u1" && state.transcript.has("u1")) hits.wsDuplicate = (hits.wsDuplicate ?? 0) + 1;
        if (event.type === "deliver_ws_feed" && event.id === "f2" && state.received.has("f2")) hits.wsDuplicate = (hits.wsDuplicate ?? 0) + 1;
        applyU7Event(state, event);
      }
      expect(renderU7Timeline(state)).not.toContain("f1");
      applyU7Event(state, { type: "resolve_anchor", id: "f1" });
      applyU7Event(state, { type: "resolve_anchor", id: "f2" });
      if (state.resolved.has("f1") && state.resolved.has("f2") && state.resolved.size === 2) hits.resolved = (hits.resolved ?? 0) + 1;
      let expected = ["u1", "a1", "f1", "u2", "f2"];
      if (seed % 2 === 0) {
        const bubble = { id: "opt:u3", echo_of: "u3", turn: 3, causal_seq: 3, at_ns: 5_000_000_000, at_ms: 5000 };
        applyU7Event(state, { type: "deliver_optimistic_bubble", bubble });
        expect(renderU7Timeline(state)).toEqual([...expected, "opt:u3"]);
        applyU7Event(state, { type: "user_send_accepted", id: "u3" });
        applyU7Event(state, { type: "echo_user_item", item: userItem("u3", 3, 5_100_000_000, 5100) });
        const postEcho = renderU7Timeline(state);
        expect(postEcho).not.toContain("opt:u3");
        if (!postEcho.includes("opt:u3") && postEcho.filter((id) => id === "u3").length === 1 && state.transcript.has("u3")) {
          hits.optimisticEcho = (hits.optimisticEcho ?? 0) + 1;
        }
        expected = [...expected, "u3"];
      }
      const rendered = expectConverged(state, expected);
      if ((f1.at_ns as number) < (u1.at_ns as number)
        && rendered.indexOf("u1") !== -1 && rendered.indexOf("f1") !== -1
        && rendered.indexOf("u1") < rendered.indexOf("f1")) {
        hits.clockSkew = (hits.clockSkew ?? 0) + 1;
      }
    }
    requireHits(hits, { wsOutOfOrder: 1, wsDuplicate: 1, clockSkew: 1, held: 1, resolved: 1, optimisticEcho: 1 });
  });

  it("converges after disconnect and non-resume catch-up in randomized delivery order", () => {
    const hits: BranchHits = { missedQueued: 0, catchUpHeld: 0, catchUpDrained: 0, resolved: 0 };
    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 104729);
      const state = createU7State({ hub: { causal_fields: true, clock_skew: "node_behind_hub" }, where: `catchup-seed-${seed}` });
      const u1 = userItem("u1", 1, 1_000_000_000, 1000);
      const u2 = userItem("u2", 2, 1_500_000_000 + seed, 1500);
      const f1 = card("f1", 1, "u1", 2_000_000_000, 2000);
      const f2 = card("f2", 2, "u2", 2_500_000_000, 2500);
      applyU7Event(state, { type: "node_emits_user_item", item: u1 });
      applyU7Event(state, { type: "deliver_ws_item", id: "u1" });
      applyU7Event(state, { type: "disconnect" });
      for (const event of [
        { type: "hub_emits_feed", card: f1 },
        { type: "node_emits_user_item", item: u2 },
        { type: "hub_emits_feed", card: f2 },
      ] as U7Event[]) applyU7Event(state, event);
      if (state.missedFeed.size === 2 && state.missedFeed.has("f1") && state.missedFeed.has("f2")
        && state.missedItems.size === 1 && state.missedItems.has("u2")) {
        hits.missedQueued = (hits.missedQueued ?? 0) + 1;
      }
      expect(heldU7Cards(state)).toEqual([]);
      expect(renderU7Timeline(state)).toEqual(["u1"]);
      applyU7Event(state, { type: "reconnect" });
      expect(state.defects).toEqual([]);
      expect(state.missedFeed.size).toBe(2);
      expect(state.missedItems.size).toBe(1);
      const feedIds = shuffled(["f1", "f2"], rng);
      applyU7Event(state, { type: "catch_up_feed", ids: feedIds });
      applyU7Event(state, { type: "catch_up_items", ids: ["u1", "u2"] });
      expect(heldU7Cards(state)).toEqual(["f1", "f2"]);
      if (heldU7Cards(state).join(",") === "f1,f2" && !renderU7Timeline(state).includes("f1")) {
        hits.catchUpHeld = (hits.catchUpHeld ?? 0) + 1;
      }
      applyU7Event(state, { type: "resolve_anchor", id: "f1" });
      applyU7Event(state, { type: "resolve_anchor", id: "f2" });
      if (state.resolved.has("f1") && state.resolved.has("f2") && state.resolved.size === 2) hits.resolved = (hits.resolved ?? 0) + 1;
      expectConverged(state, ["u1", "f1", "u2", "f2"]);
      if (state.missedFeed.size === 0 && state.missedItems.size === 0) hits.catchUpDrained = (hits.catchUpDrained ?? 0) + 1;
    }
    requireHits(hits, { missedQueued: 1, catchUpHeld: 1, catchUpDrained: 1, resolved: 1 });
  });

  it("clips every entry and card by effective causal sequence on randomized clear floors", () => {
    const hits: BranchHits = { keptFloor: 0, clippedFloor: 0, clearFloorClip: 0 };
    for (let seed = 1; seed <= 20; seed++) {
      const rng = mulberry32(seed * 15485863);
      const state = createU7State({ hub: { causal_fields: true, clock_skew: "none" }, where: `clear-seed-${seed}` });
      for (const event of [
        { type: "node_emits_user_item", item: userItem("u1", 1, 1_000_000_000, 1000) },
        { type: "deliver_ws_item", id: "u1" },
        { type: "node_emits_assistant_item", item: assistantItem("a1", 1, 1_100_000_000, 1100) },
        { type: "deliver_ws_item", id: "a1" },
        { type: "hub_emits_feed", card: card("f1", 1, "u1", 1_200_000_000, 1200) },
        { type: "deliver_ws_feed", id: "f1" },
        { type: "resolve_anchor", id: "f1" },
        { type: "node_emits_user_item", item: userItem("u2", 2, 2_000_000_000, 2000) },
        { type: "deliver_ws_item", id: "u2" },
        { type: "hub_emits_feed", card: card("f2", 2, "u2", 2_100_000_000, 2100) },
        { type: "deliver_ws_feed", id: "f2" },
        { type: "resolve_anchor", id: "f2" },
      ] as U7Event[]) applyU7Event(state, event);
      const floor = 2 + Math.floor(rng() * 5);
      const before = renderU7Timeline(state);
      applyU7Event(state, { type: "clear_floor", seq: floor });
      const after = renderU7Timeline(state);
      if (before.some((id) => !after.includes(id))) hits.clearFloorClip = (hits.clearFloorClip ?? 0) + 1;
      for (const id of after) {
        const item = state.transcript.get(id);
        if (item) {
          expect(u7EffectiveCausalSeq(item)).toBeGreaterThanOrEqual(floor);
        } else {
          const renderedCard = state.received.get(id);
          expect(renderedCard).toBeDefined();
          expect(u7CardCausalSeq(renderedCard!, state.transcript, state.resolved, state.settled, floor)).toBeGreaterThanOrEqual(floor);
        }
      }
      expect(state.defects).toEqual([]);
      expect(u7CheckInvariants(state, after)).toEqual([]);
      if (floor <= 2) {
        expect(after).toEqual(["u2", "f2"]);
        if (after.join(",") === "u2,f2") hits.keptFloor = (hits.keptFloor ?? 0) + 1;
      } else {
        expect(after).toEqual([]);
        expect(heldU7Cards(state)).toEqual([]);
        if (after.length === 0 && heldU7Cards(state).length === 0) hits.clippedFloor = (hits.clippedFloor ?? 0) + 1;
      }
    }
    requireHits(hits, { keptFloor: 1, clippedFloor: 1, clearFloorClip: 1 });
  });

  it("atomically replaces the tail on branch rewind and prunes retracted logs", () => {
    const hits: BranchHits = { branchRewind: 0, extraReplacement: 0 };
    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 32452843);
      const state = createU7State({ hub: { causal_fields: true, clock_skew: "none" }, where: `rewind-seed-${seed}` });
      for (const event of [
        { type: "node_emits_user_item", item: userItem("u1", 1, 1_000_000_000, 1000) },
        { type: "deliver_ws_item", id: "u1" },
        { type: "hub_emits_feed", card: card("f1", 1, "u1", 1_100_000_000, 1100) },
        { type: "deliver_ws_feed", id: "f1" },
        { type: "resolve_anchor", id: "f1" },
        { type: "node_emits_user_item", item: userItem("u2", 2, 2_000_000_000, 2000) },
        { type: "deliver_ws_item", id: "u2" },
        { type: "hub_emits_feed", card: card("f2", 2, "u2", 2_100_000_000, 2100) },
        { type: "deliver_ws_feed", id: "f2" },
        { type: "resolve_anchor", id: "f2" },
      ] as U7Event[]) applyU7Event(state, event);
      const replacementItems = [userItem("u2b", 2, 2_200_000_000, 2200)];
      const replacementCards = [card("f2b", 2, "u2b", 2_300_000_000, 2300)];
      let extraBranch = false;
      if (seed % 3 === 0) {
        extraBranch = true;
        replacementItems.push(userItem("u3b", 3, 3_000_000_000, 3000));
        replacementCards.push(card("f3b", 3, "u3b", 3_100_000_000, 3100));
      }
      applyU7Event(state, { type: "branch_rewind", to_turn: 1, replacement: { items: shuffled(replacementItems, rng), cards: shuffled(replacementCards, rng) } });
      const orderedExpected = ["u1", "f1", ...replacementItems.flatMap((item) => [
        item.id,
        replacementCards.find((entry) => entry.after_item_id === item.id)!.id,
      ])];
      const rendered = expectConverged(state, orderedExpected);
      for (const retracted of ["u2", "f2"]) {
        expect(state.transcript.has(retracted)).toBe(false);
        expect(state.received.has(retracted)).toBe(false);
        expect(state.nodeLog.has(retracted)).toBe(false);
        expect(state.hubLog.has(retracted)).toBe(false);
      }
      expect(heldU7Cards(state)).toEqual([]);
      const retractedGone = ["u2", "f2"].every((id) => !state.transcript.has(id) && !state.received.has(id) && !state.nodeLog.has(id) && !state.hubLog.has(id));
      if (state.rewritten && retractedGone && rendered.includes("u2b") && rendered.includes("f2b")) {
        hits.branchRewind = (hits.branchRewind ?? 0) + 1;
      }
      if (extraBranch && rendered.includes("u3b") && rendered.includes("f3b")) {
        hits.extraReplacement = (hits.extraReplacement ?? 0) + 1;
      }
    }
    requireHits(hits, { branchRewind: 1, extraReplacement: 1 });
  });

  it("keeps legacy hubs on unified ns/ms wall-clock order with Unknown timestamps last", () => {
    const hits: BranchHits = { legacyWallClock: 0, nsMsPrecision: 0, unknownTime: 0 };
    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 49979687);
      const state = createU7State({ hub: { causal_fields: false, clock_skew: "none" }, where: `legacy-seed-${seed}` });
      const u1 = userItem("u1", 1, 1_000_000_000 + seed, 1000);
      const cards: U7FeedCard[] = [
        card("fa", null, null, 1_000_000, 1),
        card("fb", null, null, null, 2000),
        card("fc", null, null, 2_000_000_100, 2000),
        card("f3", null, null, null, 2000),
        card("fz", null, null, 0, 0),
        card("fy", null, null, null, null),
      ];
      const emitted: U7Event[] = [
        { type: "node_emits_user_item", item: u1 },
        ...cards.map((entry) => ({ type: "hub_emits_feed" as const, card: entry })),
      ];
      for (const event of emitted) applyU7Event(state, event);
      const deliveries: U7Event[] = shuffled([
        { type: "deliver_ws_item", id: "u1" },
        ...cards.map((entry) => ({ type: "deliver_ws_feed" as const, id: entry.id })),
      ], rng);
      deliveries.splice(1, 0, { type: "deliver_ws_feed", id: "fa" });
      for (const event of deliveries) applyU7Event(state, event);
      const rendered = renderU7Timeline(state);
      expect(state.defects).toEqual([]);
      expect(heldU7Cards(state)).toEqual([]);
      // fa (1ms) < u1 (~1s) < f3/fb (2s, id order) < f1 absent < fc (2.0000001s) < unknown fz/fy by id.
      expect(rendered).toEqual(["fa", "u1", "f3", "fb", "fc", "fy", "fz"]);
      expect(u7CheckInvariants(state, rendered)).toEqual([]);
      const faIndex = rendered.indexOf("fa");
      const fbIndex = rendered.indexOf("fb");
      const fcIndex = rendered.indexOf("fc");
      if (faIndex >= 0 && faIndex < fbIndex && fbIndex < fcIndex && rendered.at(-2) === "fy" && rendered.at(-1) === "fz") {
        hits.legacyWallClock = (hits.legacyWallClock ?? 0) + 1;
      }
      const nsA = u7TimeKey({ at_ns: 1_000_000, at_ms: null });
      const nsB = u7TimeKey({ at_ns: null, at_ms: 2000 });
      const nsC = u7TimeKey({ at_ns: 2_000_000_100, at_ms: 2000 });
      expect(nsA).toEqual({ bucket: 0, valueNs: 1_000_000n });
      expect(nsB).toEqual({ bucket: 0, valueNs: 2_000_000_000n });
      expect(nsC).toEqual({ bucket: 0, valueNs: 2_000_000_100n });
      if (nsA.bucket === 0 && nsB.bucket === 0 && nsC.bucket === 0
        && nsA.valueNs === 1_000_000n && nsB.valueNs === 2_000_000_000n && nsC.valueNs === 2_000_000_100n
        && nsA.valueNs < nsB.valueNs && nsB.valueNs < nsC.valueNs) {
        hits.nsMsPrecision = (hits.nsMsPrecision ?? 0) + 1;
      }
      const unknownA = u7TimeKey({ at_ns: 0, at_ms: null });
      const unknownB = u7TimeKey({ at_ns: null, at_ms: 0 });
      expect(unknownA).toEqual({ bucket: 1, valueNs: 0n });
      expect(unknownB).toEqual({ bucket: 1, valueNs: 0n });
      if (unknownA.bucket === 1 && unknownB.bucket === 1 && unknownA.valueNs === 0n && unknownB.valueNs === 0n) {
        hits.unknownTime = (hits.unknownTime ?? 0) + 1;
      }
    }
    requireHits(hits, { legacyWallClock: 1, nsMsPrecision: 1, unknownTime: 1 });
  });
});
