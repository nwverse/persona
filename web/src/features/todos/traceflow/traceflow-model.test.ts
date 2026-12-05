import { describe, expect, it } from "vitest";
import { emptyTraceFlowGraph, richTraceFlowGraph, singleTraceFlowGraph } from "./traceflow-fixtures";
import {
  buildTraceFlowLayout,
  shouldOfferTraceFlowMermaid,
  TRACE_FLOW_STATUS_TOKENS,
  traceFlowStatusKind,
  traceFlowStatusTone,
} from "./traceflow-model";
import type { TodoJourneyGraph } from "./traceflow-types";

describe("trace-flow layering", () => {
  it("places origin relations left, the selected to-do in the center, and outcomes right", () => {
    const graph = richTraceFlowGraph("todo-current");
    const layout = buildTraceFlowLayout(graph, "todo-current");
    expect(layout.origin.map((item) => [item.node.id, item.relation])).toEqual([
      ["todo-current:origin", "origin"],
      ["todo-current:blocker", "blocker"],
      ["todo-current:after", "after"],
    ]);
    expect(layout.current?.node.id).toBe("todo-current");
    expect(layout.current?.current).toBe(true);
    expect(layout.outcomes.map((item) => item.relation)).toEqual(["part_of", "split_from", "merged_into", "pr", "session"]);
    expect(layout.layerCount).toBe(3);
  });

  it("handles empty, single-node and missing-current graphs without dropping nodes", () => {
    expect(buildTraceFlowLayout(emptyTraceFlowGraph(), "missing").layerCount).toBe(0);
    const single = buildTraceFlowLayout(singleTraceFlowGraph("only"), "only");
    expect(single.current?.node.id).toBe("only");
    expect(single.layerCount).toBe(1);

    const graph = singleTraceFlowGraph("fallback");
    const fallback = buildTraceFlowLayout(graph, "not-in-graph");
    expect(fallback.current?.node.id).toBe("fallback");
  });

  it("deduplicates node definitions and keeps unknown future relations visible", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "current", kind: "todo", label: "Current", status: "open" },
        { id: "future", kind: "future-kind", label: "Future", status: "future-status" },
        { id: "future", kind: "future-kind", label: "Duplicate", status: "future-status" },
      ],
      edges: [{ from: "current", to: "future", relation: "future-relation" }],
      truncated: false,
    };
    const layout = buildTraceFlowLayout(graph, "current");
    expect(layout.outcomes).toHaveLength(1);
    expect(layout.outcomes[0].node.label).toBe("Future");
    expect(layout.outcomes[0].relation).toBe("future_relation");
  });
});

describe("status presentation", () => {
  it("normalizes wire statuses and reserves colors for their semantic states", () => {
    expect(traceFlowStatusKind(" In-Progress ")).toBe("working");
    expect(traceFlowStatusKind("needs_user")).toBe("needs_you");
    expect(traceFlowStatusKind("completed")).toBe("done");
    expect(traceFlowStatusKind("something-new")).toBe("unknown");
    expect(traceFlowStatusTone("blocked")).toBe("danger");
    expect(traceFlowStatusTone("merged")).toBe("positive");
    expect(traceFlowStatusTone("cancelled")).toBe("neutral");
    expect(TRACE_FLOW_STATUS_TOKENS.positive.dot).toBe("bg-green");
    expect(TRACE_FLOW_STATUS_TOKENS.danger.text).toBe("text-red");
  });
});

describe("the Mermaid toggle predicate", () => {
  it("stays off for empty and single-node graphs", () => {
    expect(shouldOfferTraceFlowMermaid(emptyTraceFlowGraph(), "current")).toBe(false);
    expect(shouldOfferTraceFlowMermaid(singleTraceFlowGraph("current"), "current")).toBe(false);
  });

  it("turns on for multiple layers even with fewer than four nodes", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "origin", kind: "todo", label: "Origin", status: "done" },
        { id: "current", kind: "todo", label: "Current", status: "open" },
      ],
      edges: [{ from: "origin", to: "current", relation: "origin" }],
      truncated: false,
    };
    expect(shouldOfferTraceFlowMermaid(graph, "current")).toBe(true);
  });

  it("turns on at four nodes", () => {
    const graph: TodoJourneyGraph = {
      nodes: ["a", "b", "c", "d"].map((id) => ({ id, kind: "todo", label: id, status: "open" })),
      edges: [],
      truncated: false,
    };
    expect(graph.nodes).toHaveLength(4);
    expect(shouldOfferTraceFlowMermaid(graph, "a")).toBe(true);
  });
});
