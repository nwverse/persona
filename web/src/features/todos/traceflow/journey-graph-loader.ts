import { richTraceFlowGraph } from "./traceflow-fixtures";
import type { TodoJourneyGraph } from "./traceflow-types";

/**
 * PR-T2's only data-access integration point.
 * The coordinator replaces this fixture implementation with PR-T1's GET /api/v1/todos/{id}/journey client.
 */
export async function loadJourneyGraph(todoId: string): Promise<TodoJourneyGraph> {
  return richTraceFlowGraph(todoId);
}
