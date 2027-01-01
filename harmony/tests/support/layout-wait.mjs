// Normalize only the shapes of the two existing readers, not their decisions.
import { layoutGraph } from '../../entry/src/main/ets/core/ViewGraphRender.ts';
import { resolveMinutesWait } from '../../entry/src/main/ets/core/MinutesWait.ts';

export function harmonyLayout(graph) {
  const result = layoutGraph(graph);
  return {
    at: Object.fromEntries(Array.from(result.at, ([id, { x, y }]) => [id, [x, y]])),
    size: [result.width, result.height],
    edges: result.edges.map(edge => [edge.from, edge.to]),
    order: result.order,
    depth: Object.fromEntries(result.depth),
    folds: Object.fromEntries(result.folds),
    frames: result.frames,
  };
}

export function harmonyWait({ transcription, minutes_state, has_minutes }) {
  const { line, doneMinutes, totalMinutes } = resolveMinutesWait(transcription, minutes_state, has_minutes);
  const result = { line };
  if (doneMinutes !== undefined) result.done_minutes = doneMinutes;
  if (totalMinutes !== undefined) result.total_minutes = totalMinutes;
  return result;
}
