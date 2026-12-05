import type { TodoJourneyGraph } from "./traceflow-types";

/** Rich local data until PR-T1's client replaces loadJourneyGraph. Every call returns fresh objects. */
export function richTraceFlowGraph(todoId: string, truncated = false): TodoJourneyGraph {
  const id = (part: string) => `${todoId}:${part}`;
  return {
    nodes: [
      { id: id("origin"), kind: "todo", label: "Launch planning request", status: "done" },
      { id: id("blocker"), kind: "todo", label: "Confirm the launch owner", status: "blocked" },
      { id: id("after"), kind: "todo", label: "Review the release checklist", status: "completed" },
      { id: todoId, kind: "todo", label: "Prepare the launch announcement", status: "in_progress" },
      { id: id("child"), kind: "todo", label: "Draft the announcement copy", status: "open" },
      { id: id("split"), kind: "todo", label: "Translate the announcement", status: "needs_you" },
      { id: id("merged"), kind: "todo", label: "Archive the earlier draft", status: "merged" },
      { id: id("pr"), kind: "pr", label: "Update the launch assets", status: "open", deep_link: "https://example.com/pull/42" },
      { id: id("session"), kind: "session", label: "Launch planning session", status: "running", deep_link: "/s/demo/launch-planning" },
    ],
    edges: [
      { from: id("origin"), to: todoId, relation: "origin" },
      { from: id("blocker"), to: todoId, relation: "blocker" },
      { from: id("after"), to: todoId, relation: "after" },
      { from: todoId, to: id("child"), relation: "part_of" },
      { from: id("split"), to: todoId, relation: "split_from" },
      { from: todoId, to: id("merged"), relation: "merged_into" },
      { from: todoId, to: id("pr"), relation: "pr" },
      { from: todoId, to: id("session"), relation: "session" },
    ],
    truncated,
  };
}

export function singleTraceFlowGraph(todoId: string): TodoJourneyGraph {
  return {
    nodes: [{ id: todoId, kind: "todo", label: "A standalone to-do", status: "open" }],
    edges: [],
    truncated: false,
  };
}

export function emptyTraceFlowGraph(): TodoJourneyGraph {
  return { nodes: [], edges: [], truncated: false };
}

export function truncatedTraceFlowGraph(todoId: string): TodoJourneyGraph {
  return richTraceFlowGraph(todoId, true);
}
