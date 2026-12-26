import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import {
  applyU7Event,
  createU7State,
  heldU7Cards,
  renderU7Timeline,
  u7CheckInvariants,
  u7ClearFloorInclusive,
  type U7Event,
  type U7HubInfo,
  type U7InitialState,
} from "./chat-timeline-u7";

interface ContractCase {
  name: string;
  description: string;
  hub: U7HubInfo;
  initial: U7InitialState;
  events: (U7Event & { checkpoint?: string })[];
  expected: {
    final_order: string[];
    forbidden_before: [string, string][];
    [key: string]: string[] | [string, string][];
  };
}

const CASES_URL = new URL("../../../spec/fixtures/chat-timeline/cases.json", import.meta.url);
const casesDocument = JSON.parse(readFileSync(fileURLToPath(CASES_URL), "utf8")) as {
  version: number;
  cases: ContractCase[];
};

const REQUIRED_CASES = [
  "feed_before_delayed_user_echo",
  "hub_behind_node_clock_skew",
  "node_behind_hub_clock_skew",
  "ws_out_of_order_and_duplicate",
  "reconnect_non_resume_catchup",
  "optimistic_send_then_echo",
  "untimed_user_and_feed_item_no_epoch",
  "history_prepend_with_after_item_id",
  "clear_floor_drops_older_cards",
  "branch_rewind_atomic_replacement",
  "settled_error_fallback_liveness",
  "same_ms_tiebreak_id_and_ns_precision",
  "legacy_hub_no_causal_fields_and_dock_separation",
] as const;

const HELD_PREFIX = "held_after_";

function replayContractCase(testCase: ContractCase): {
  finalOrder: string[];
  checkpoints: Record<string, string[]>;
} {
  const state = createU7State({ hub: testCase.hub, initial: testCase.initial, where: testCase.name });
  expect(state.defects).toEqual([]);
  const checkpoints: Record<string, string[]> = {};
  const placedAfter = new Set<[string, string]>();
  for (const [index, event] of testCase.events.entries()) {
    applyU7Event(state, event, `${testCase.name} event ${index} (${event.type})`);
    expect(state.defects).toEqual([]);
    const rendered = renderU7Timeline(state);
    expect(u7CheckInvariants(state, rendered, placedAfter)).toEqual([]);
    if (event.checkpoint !== undefined) {
      expect(checkpoints[event.checkpoint]).toBeUndefined();
      checkpoints[event.checkpoint] = heldU7Cards(state);
    }
  }
  return { finalOrder: renderU7Timeline(state), checkpoints };
}

describe("U7 chat timeline contract vectors", () => {
  it("loads exactly the 13 required scenarios from the shared contract document", () => {
    expect(casesDocument.version).toBe(1);
    expect(casesDocument.cases).toHaveLength(13);
    expect(casesDocument.cases.map((entry) => entry.name).sort()).toEqual([...REQUIRED_CASES].sort());
  });

  it("maps exclusive wire clear_floor_seq to the inclusive contract clear floor", () => {
    expect(u7ClearFloorInclusive(undefined)).toBe(0);
    expect(u7ClearFloorInclusive(null)).toBe(0);
    for (const testCase of casesDocument.cases) {
      for (const event of testCase.events) {
        if (event.type !== "clear_floor") continue;
        expect(u7ClearFloorInclusive(event.seq - 1)).toBe(event.seq);
      }
    }
  });

  for (const caseName of REQUIRED_CASES) {
    it(`replays ${caseName}`, () => {
      const testCase = casesDocument.cases.find((entry) => entry.name === caseName);
      expect(testCase).toBeDefined();
      const { finalOrder, checkpoints } = replayContractCase(testCase!);
      const expected = testCase!.expected;
      const heldKeys = Object.keys(expected).filter((key) => key.startsWith(HELD_PREFIX));
      expect(heldKeys.length).toBeGreaterThan(0);
      const eventCheckpoints = testCase!.events.filter((event) => event.checkpoint !== undefined).map((event) => event.checkpoint!);
      expect(new Set(heldKeys)).toEqual(new Set(eventCheckpoints.map((checkpoint) => HELD_PREFIX + checkpoint)));
      for (const key of heldKeys) {
        const checkpoint = key.slice(HELD_PREFIX.length);
        expect(checkpoints[checkpoint]).toBeDefined();
        expect([...checkpoints[checkpoint]!].sort()).toEqual([...(expected[key] as string[])].sort());
      }
      expect(finalOrder).toEqual(expected.final_order);
      expect(new Set(finalOrder).size).toBe(finalOrder.length);
      for (const [first, second] of expected.forbidden_before) {
        expect(finalOrder).toContain(first);
        expect(finalOrder).toContain(second);
        expect(finalOrder.indexOf(first)).toBeGreaterThan(finalOrder.indexOf(second));
      }
    });
  }
});
