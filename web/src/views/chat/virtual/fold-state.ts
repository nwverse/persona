// A segment's fold state for the measured height cache: the expansion keys opened for this exchange (work summaries,
// folded rows, review panels, sources) plus the expanded fold ranges that cover its steps. A chat's other exchanges'
// expansions do not change it.
import type { Segment } from "../../../lib/turns";
import { expandedEntries, foldRangesFor } from "../expanded";

function segmentItemIds(seg: Segment): string[] {
  const ids: string[] = [];
  if (seg.user) {
    ids.push(seg.user.id, ...(seg.user.rawInput ?? []).map((i) => i.id), ...seg.user.images.map((i) => i.id));
  }
  for (const step of seg.steps) {
    const item = step.kind === "tool" ? step.use : step.item;
    ids.push(item.id);
  }
  if (seg.answer) ids.push(seg.answer.id);
  for (const fold of seg.folds) ids.push(fold.id);
  return ids;
}

function segmentSeqRange(seg: Segment): [number, number] | undefined {
  const seqs: number[] = [];
  const userSeq = seg.user?.rawInput?.[0]?.seq;
  if (userSeq !== undefined) seqs.push(userSeq);
  for (const step of seg.steps) {
    const item = step.kind === "tool" ? step.use : step.item;
    if (item.seq !== undefined) seqs.push(item.seq);
  }
  if (seg.answer?.seq !== undefined) seqs.push(seg.answer.seq);
  if (!seqs.length) return undefined;
  return [Math.min(...seqs), Math.max(...seqs)];
}

/** Stable string describing how this segment is folded. Keys in the expansion store are scoped by `${scope}` and
 *  name the group/turn/item they opened; only those relating to this exchange (id/identity/item id, or a fold range
 *  covering its seq span) are included, sorted, so cap eviction does not change the string. */
export function segmentFoldState(scope: string, seg: Segment, identity = seg.id): string {
  const ids = new Set([seg.id, identity, ...segmentItemIds(seg)]);
  const keys: string[] = [];
  for (const [key, open] of expandedEntries(scope)) {
    if (!open) continue;
    for (const id of ids) {
      if (id && key.includes(id)) {
        keys.push(key);
        break;
      }
    }
  }
  const range = segmentSeqRange(seg);
  const ranges = range ? foldRangesFor(scope).filter(([from, through]) => range[0] <= through && range[1] >= from) : [];
  if (ranges.length) keys.push(`ranges:${ranges.map(([a, b]) => `${a}-${b}`).sort().join(",")}`);
  return keys.sort().join(",");
}
