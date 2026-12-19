// A unified diff as numbered lines, read by the first screen's tool details and the diff views; lib/files.ts re-exports it.

export type DiffKind = "add" | "del" | "context" | "hunk" | "info";

export interface DiffLine {
  kind: DiffKind;
  text: string;
  old?: number;
  new?: number;
}

/** A unified diff as lines with old / new line numbers; the file headers (diff --git, index, ---, +++) are dropped. */
export function parseDiff(diff: string): DiffLine[] {
  const out: DiffLine[] = [];
  let old = 0,
    nw = 0;
  let inHunk = false;
  for (const raw of diff.split("\n")) {
    if (raw.startsWith("diff --git")) {
      inHunk = false;
      continue;
    }
    if (!inHunk && (raw.startsWith("index ") || raw.startsWith("--- ") || raw.startsWith("+++ "))) continue;
    if (raw.startsWith("@@")) {
      // @@ -12,7 +12,9 @@ context
      const m = /^@@+ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(raw);
      if (m) {
        old = Number(m[1]);
        nw = Number(m[2]);
      }
      inHunk = true;
      out.push({ kind: "hunk", text: raw });
    } else if (inHunk && raw.startsWith("+")) {
      out.push({ kind: "add", text: raw.slice(1), new: nw++ });
    } else if (inHunk && raw.startsWith("-")) {
      out.push({ kind: "del", text: raw.slice(1), old: old++ });
    } else if (inHunk && raw.startsWith(" ")) {
      out.push({ kind: "context", text: raw.slice(1), old: old++, new: nw++ });
    } else if (/^(\\|Binary|new file|deleted file|similarity|rename |old mode|new mode)/.test(raw)) {
      out.push({ kind: "info", text: raw });
    }
  }
  return out;
}
