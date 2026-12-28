// Comments on lines of a file or a diff, and on picked words, as they are made (the views that make them load on demand).
// Kept apart so that the first screen, which reads only the other file, does not carry it.
import type { DraftQuote } from "./drafts";
import type { DiffLine } from "./files";
import type { DiffScope, CodeSpot, TextAnchor } from "./comments";

/** At most this many lines of code go with a code comment; the rest is counted, not sent. */
export const MAX_CODE_LINES = 60;

/** Rows `a`..`b` (either order) of a parsed diff as a code comment's lines: the first and last line numbers (the new file's,
 *  the old file's when only removed lines are picked), and the rows with their `+` / `-` / space marks. Hunk headers and
 *  notes in between are left out; null when no code row is in the range. */
export function diffPick(rows: readonly DiffLine[], a: number, b: number): { from: number; to: number; old: boolean; lines: string[] } | null {
  const { from: lo, to: hi } = lineRange(a, b);
  const code = rows.slice(Math.max(0, lo), hi + 1).filter((r) => r.kind === "add" || r.kind === "del" || r.kind === "context");
  if (!code.length) return null;
  const old = code.every((r) => r.kind === "del");
  const num = (r: DiffLine) => (old ? r.old : (r.new ?? r.old)) ?? 0;
  const nums = code.map(num).filter((n) => n > 0);
  if (!nums.length) return null;
  const mark = (r: DiffLine) => (r.kind === "add" ? "+" : r.kind === "del" ? "-" : " ");
  return { from: Math.min(...nums), to: Math.max(...nums), old, lines: code.map((r) => mark(r) + r.text) };
}

/** Two clicked lines as a range, whichever came first. */
export function lineRange(a: number, b: number): { from: number; to: number } {
  return a <= b ? { from: a, to: b } : { from: b, to: a };
}

/** The first MAX_CODE_LINES lines and how many were left out. */
export function truncateLines(lines: readonly string[], max = MAX_CODE_LINES): { lines: string[]; omitted: number } {
  if (lines.length <= max) return { lines: [...lines], omitted: 0 };
  return { lines: lines.slice(0, max), omitted: lines.length - max };
}

/** A code comment's quote: the lines (`lines` is everything in the range), cut to MAX_CODE_LINES. */
export function codeQuote(a: { file: string; path: string; from: number; to: number; lines: readonly string[]; old?: boolean; diff?: DiffScope; lang?: string; mid?: string; sid?: string; cwd?: string }): DraftQuote {
  const cut = truncateLines(a.lines);
  const spot: CodeSpot = { file: a.file, path: a.path, from: a.from, to: a.to, omitted: cut.omitted };
  if (a.old) spot.old = true;
  if (a.diff) spot.diff = a.diff;
  if (a.lang) spot.lang = a.lang;
  if (a.mid) spot.mid = a.mid;
  if (a.sid !== undefined) spot.sid = a.sid;
  if (a.cwd) spot.cwd = a.cwd;
  return { text: cut.lines.join("\n"), comment: { body: "", spot } };
}

/** The words picked in the transcript as a quote (untrimmed to match anchorOf's exact slice). */
export function textQuote(words: string, anchor: TextAnchor | undefined, from?: string, ts?: string): DraftQuote {
  return { text: words, from, ts, comment: { body: "", ...(anchor ? { anchor } : {}) } };
}
