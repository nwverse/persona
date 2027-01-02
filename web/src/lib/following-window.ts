import { buildTaskIndex, terminalCalls } from "./tasks";
import { isUserInput } from "./turns";
import type { Item } from "./types";

const FOLLOWING_WINDOW_ITEMS = 128;
/** With this many and no turn to start from, a followed chat is cut to its newest items wherever that is. */
const FOLLOWING_LIMIT_ITEMS = 2048;
/** Never trim live rows while the rendered content is below this many viewport heights. */
const FOLLOWING_TRIM_MIN_VIEWS = 2.5;
/** A trimmed tail must still hold at least this many viewport heights. */
const FOLLOWING_KEEP_VIEWS = 2;

export interface FollowingViewport {
  contentHeight: number;
  viewportHeight: number;
  /** Rendered view unit used by `viewsDown`: clientHeight + earlierPrefetchReach(clientHeight). */
  viewUnit?: number;
}

/** Where a followed chat's window starts: about its newest 128 items, from the beginning of a turn. Nothing after an
 *  item that still needs its place is cut: a queued send, an open fold, a subagent that has not finished or whose
 *  report is in the window. The window then starts at that item's turn, so it stays one piece and an older page goes
 *  on from its start. `viewsDown`: how far down the row named after a message's block is, in views of the chat; none when
 *  there is no such row. One view of turns stays above the newest one drawn. Only whole turns go: one cut in two loses
 *  its cards, and a short rest pages the cut part in again. They go some at a time, so a chat does not change between a
 *  window of rows and all of them at every turn. Supervision, background and wake rounds start their own turn boundary,
 *  so a chat made only of those rounds trims whole rounds instead of falling through to a mid-turn hard cut.
 *  `viewport`: rendered content, viewport heights and the viewsDown unit. When present, live trimming is refused
 *  below 2.5 viewport heights. With measured `viewsDown` rows, the kept tail must have a real measured height of at
 *  least 2 viewport heights and a cut inside one visual fold group is skipped; if no measured safe cut exists, the
 *  trim fails closed and returns 0. */
export function followingWindowStart(
  rows: Item[],
  expanded: ReadonlyMap<string, { seq: number; through_seq: number } | undefined>,
  viewsDown?: (block: string) => number | undefined,
  viewport?: FollowingViewport,
): number {
  if (rows.length <= FOLLOWING_WINDOW_ITEMS) return 0;
  const viewportHeight = viewport?.viewportHeight ?? 0;
  const contentHeight = viewport?.contentHeight ?? 0;
  const hasLayout = viewportHeight > 0;
  if (hasLayout && contentHeight < viewportHeight * FOLLOWING_TRIM_MIN_VIEWS) return 0;
  const measured = hasLayout && Boolean(viewsDown);
  const viewUnit = viewport?.viewUnit ?? viewportHeight;
  const fillFloor = hasLayout
    ? Math.max(FOLLOWING_WINDOW_ITEMS, Math.ceil(rows.length * (viewportHeight * FOLLOWING_KEEP_VIEWS) / Math.max(1, contentHeight)))
    : FOLLOWING_WINDOW_ITEMS;
  // Every non-queued user input starts a turn boundary, including injected supervision and background rounds, and a
  // wake notice (which may be a system notice rather than a user input) opens a wake turn boundary too.
  const startsTurn = (row: Item) => (isUserInput(row) && !row.queued) || row.wake === true;
  const lineStart = (at: number) => {
    while (at > 0 && rows[at - 1].seq === rows[at].seq) at--;
    return at;
  };
  const cutsExpanded = (start: number) => {
    const first = rows[start].seq;
    for (const fold of expanded.values()) {
      if (fold && fold.through_seq >= first && (fold.seq < first || fold.seq === rows[start - 1].seq)) return true;
    }
    return false;
  };
  type Boundary = { at: number; from: number; down: number | undefined };
  const boundaries: Boundary[] = [];
  const last = viewsDown ? 1 : Math.max(0, rows.length - fillFloor);
  for (let at = rows.length - 1; at >= last; at--) {
    if (!startsTurn(rows[at])) continue;
    const from = lineStart(at), blocks = rows.slice(from, at + 1).filter((row) => isUserInput(row) || row.wake === true);
    const down = viewsDown ? blocks.map((row) => viewsDown(row.id)).find((views) => views !== undefined) : undefined;
    boundaries.push({ at, from, down });
    at = from;
  }
  // When the DOM cannot measure any turn row and no layout measurement is requested, fall back to turn counting so
  // whole turns still go instead of a destructive hard cut. With a measured viewport, no measurable tail fails closed.
  if (!measured && !boundaries.some((boundary) => boundary.down !== undefined)) {
    boundaries.forEach((boundary, index) => { boundary.down = -index; });
  }
  const minTail = hasLayout && !measured ? fillFloor : FOLLOWING_WINDOW_ITEMS / 2;
  const olderDowns: (number | undefined)[] = [];
  let nextOlderDown: number | undefined;
  for (let index = boundaries.length - 1; index >= 0; index--) {
    olderDowns[index] = nextOlderDown;
    if (boundaries[index].down !== undefined) nextOlderDown = boundaries[index].down;
  }
  let start = -1, newest: number | undefined;
  for (let index = 0; index < boundaries.length; index++) {
    const boundary = boundaries[index];
    const down = boundary.down;
    if (newest === undefined) newest = down;
    else if (down !== undefined && newest - down >= 1 && rows.length - boundary.at >= minTail) {
      if (measured) {
        const startTop = down * viewUnit;
        const previousDown = olderDowns[index];
        // A cut inside one visual fold group (the previous measurable row shares or exceeds this offset) is unsafe.
        if (previousDown !== undefined && previousDown * viewUnit >= startTop) continue;
        // Validate the retained tail with the real measured row offset, never a row-count height estimate.
        if (contentHeight - startTop < viewportHeight * FOLLOWING_KEEP_VIEWS) continue;
      }
      start = boundary.from;
      break;
    }
  }
  if (measured) {
    if (start <= 0) {
      if (rows.length <= FOLLOWING_LIMIT_ITEMS) return 0;
      // No measurable turn boundary on a very long turn: keep the hard item cap, but validate the retained tail
      // with a real measured row offset and skip cuts inside one visual row or fold group.
      const capStart = rows.length - Math.max(FOLLOWING_WINDOW_ITEMS, fillFloor);
      if (capStart < 1) return 0;
      const downs: (number | undefined)[] = new Array(capStart + 1);
      const olderDowns: (number | undefined)[] = new Array(capStart + 1);
      let previousDown: number | undefined;
      for (let i = 1; i <= capStart; i++) {
        olderDowns[i] = previousDown;
        downs[i] = viewsDown!(rows[i].id);
        if (downs[i] !== undefined) previousDown = downs[i];
      }
      let ranges: { seq: number; through_seq: number }[] | undefined;
      let maxThrough: number[] | undefined;
      let rangeIndex = -1;
      if (expanded.size > 0) {
        ranges = [];
        for (const fold of expanded.values()) if (fold) ranges.push({ seq: fold.seq, through_seq: fold.through_seq });
        ranges.sort((a, b) => a.seq - b.seq);
        maxThrough = new Array(ranges.length);
        let max = -Infinity;
        for (let i = 0; i < ranges.length; i++) {
          max = Math.max(max, ranges[i].through_seq);
          maxThrough[i] = max;
        }
        rangeIndex = ranges.length - 1;
      }
      for (let k = capStart; k >= 1; k--) {
        if (ranges) {
          const first = rows[k].seq, prev = rows[k - 1].seq;
          while (rangeIndex >= 0 && !(ranges[rangeIndex].seq < first || ranges[rangeIndex].seq === prev)) rangeIndex--;
          if (rangeIndex >= 0 && maxThrough![rangeIndex] >= first) continue;
        }
        const down = downs[k];
        if (down === undefined) continue;
        const startTop = down * viewUnit;
        if (contentHeight - startTop < viewportHeight * FOLLOWING_KEEP_VIEWS) continue;
        const olderDown = olderDowns[k];
        if (olderDown === undefined) return 0;
        if (olderDown * viewUnit >= startTop) continue;
        start = k;
        break;
      }
      if (start <= 0) return 0;
    }
  } else {
    if (start <= 0 && viewsDown && rows.length <= FOLLOWING_LIMIT_ITEMS) return 0;
    if (start <= 0) { // no safe turn boundary (for example one very long turn): a hard newest window
      start = rows.length - Math.max(FOLLOWING_WINDOW_ITEMS, fillFloor);
      if (start <= 0) return 0;
      if (cutsExpanded(start)) return 0;
    }
    if (hasLayout) {
      const tail = rows.length - start;
      if (tail < fillFloor) return 0;
      if (contentHeight * tail / rows.length < viewportHeight * FOLLOWING_KEEP_VIEWS) return 0;
    }
  }
  const startsSubagent = (row: Item) => row.kind === "tool_use" && (row.tool_name === "Task" || row.tool_name === "Agent");
  const tasks = rows.some(startsSubagent) ? buildTaskIndex(rows) : undefined;
  const finished = tasks && terminalCalls(rows, tasks);
  const reported = new Set<string | undefined>(); // the calls whose result or report the window holds
  for (let end = rows.length; start > 0;) {
    if (tasks) for (const row of rows.slice(start, end)) reported.add(tasks.calls.get(row.id) ?? (row.kind === "tool_result" ? row.tool_use_id : undefined));
    end = start;
    const first = rows[start].seq;
    const needed = rows.findIndex((row, at) => at < start && (row.queued || (row.fold && row.fold.through_seq >= first) ||
      (startsSubagent(row) && (!row.tool_use_id || !finished!.has(row.tool_use_id) || reported.has(row.tool_use_id)))));
    if (needed < 0) return viewsDown && start < FOLLOWING_WINDOW_ITEMS / 2 && rows.length <= FOLLOWING_LIMIT_ITEMS ? 0 : start;
    for (start = needed; start > 0 && !startsTurn(rows[start]);) start--;
    start = lineStart(start);
  }
  return 0;
}
