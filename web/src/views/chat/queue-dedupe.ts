import { parseQueued } from "../../lib/queue-parse";
import type { AttachedFile, UserMessage } from "../../lib/turns";

const CUT_NOTE = /\n…（已截断[\s\S]*$/;
const ELLIPSIS = /(?:\.{3}|…)$/;

function normalize(text: string): string {
  return text.replace(CUT_NOTE, "").replace(/\s+/g, " ").trim();
}

// Only the shorter text can authorize a prefix match, and only with an explicit cut marker.
function clippedPrefix(raw: string, text: string, other: string): boolean {
  if (!CUT_NOTE.test(raw) && !ELLIPSIS.test(text)) return false;
  const prefix = text.replace(ELLIPSIS, "");
  return [...prefix].length >= 8 && other.startsWith(prefix);
}

export function sameWords(a: string, b: string): boolean {
  const x = normalize(a);
  const y = normalize(b);
  return x === y || clippedPrefix(a, x, y) || clippedPrefix(b, y, x);
}

function fileKeys(files: readonly AttachedFile[]): string[] {
  return files.map((f) => `${f.kind}:${f.path}`).sort();
}

export function queuedRowMatchesMessage(raw: string, msg: UserMessage): boolean {
  const row = parseQueued(raw);
  const photos = msg.photos ?? [];
  if (row.photos.length !== photos.length + msg.images.length || !photos.every((p) => row.photos.includes(p))) return false;
  const files = fileKeys(msg.files ?? []);
  const queuedFiles = fileKeys(row.files);
  if (files.length !== queuedFiles.length || files.some((key, i) => key !== queuedFiles[i])) return false;
  const text = parseQueued(msg.text, row.photos.length).text;
  return Boolean(text || row.photos.length || files.length) && sameWords(row.text, text);
}
