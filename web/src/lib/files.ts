// Pure logic of a session's files / Git panels and the file viewer (docs/apple/ios.md "File viewer", the session page's
// "Files" / Git; iOS: FilesPane, GitPane, FileViewer, Persona/Code). No DOM here: tested in files.test.ts.

import { below, extOf } from "./file-paths";
import { DELIMITED_EXTS, OFFICE_CONVERTED, OFFICE_RENDERED, WORKBOOK_EXTS } from "./file-kinds";

export { below, dirName, extOf, fileName, IMAGE_EXTS, isImagePath, isMachineRef, isWindowsDrivePath, joinPath, linkLine, normalizePath, resolveRef, toolFile, windowsFilePath } from "./file-paths";
export { parseDiff, type DiffKind, type DiffLine } from "./unified-diff";
export { glyphOf, OFFICE_RENDERED } from "./file-kinds";

// ── wire types (docs/protocol/protocol.md: /machines/{mid}/fs, /file, /git/*) ─────────

export interface FsEntry {
  name: string;
  dir: boolean;
  symlink?: boolean;
  size: number;
  mtime?: string;
  /** Git ignores it (the tree dims it); only set inside a repository. */
  ignored?: boolean;
  /** A symlink's text and whether it leads nowhere (hub feature `file_info`, docs/protocol/protocol.md "File details and links"). */
  link_target?: string;
  link_broken?: boolean;
}

/** One path's details (`/stat?detail=1`, the Info dialog); an older node sends only path, kind and size. */
export interface FileInfo {
  path: string;
  /** file, dir, link (a broken symlink), denied, missing */
  kind: string;
  size?: number;
  /** Permission bits as chmod takes them. */
  mode?: number;
  owner?: string;
  group?: string;
  mtime?: string;
  ctime?: string;
  birthtime?: string;
  items?: number;
  items_more?: boolean;
  symlink?: boolean;
  link_target?: string;
  link_real?: string;
  link_broken?: boolean;
}

export interface FsListing {
  path: string;
  entries: FsEntry[];
  truncated: boolean;
}

export interface FileContent {
  path: string;
  name: string;
  size: number;
  mime?: string;
  text?: string;
  data?: string;
  truncated: boolean;
  is_dir: boolean;
  /** A directory's first 500 names; folders end with "/". */
  entries?: string[];
  offset?: number;
  /** Where the next page starts; 0 / missing: the end. */
  next?: number;
  /** Asked with stream=1 and binary: no `data`; the bytes come from fileDownloadURL (Range), `revision` pins them. */
  stream?: boolean;
  revision?: string;
  /** Optional client-only override URL (used by archive entry previews to reuse Office/Workbook viewers). */
  download_url?: string;
}

export interface GitFile {
  path: string;
  orig_path?: string;
  /** The staged change ("." none, "?" untracked); in a commit, the change kind. */
  index: string;
  worktree: string;
  added: number;
  deleted: number;
  binary?: boolean;
}

export interface GitCommit {
  hash: string;
  short: string;
  subject: string;
  body?: string;
  author: string;
  date?: string;
  refs?: string;
}

export interface GitStatus {
  is_repo: boolean;
  root?: string;
  branch?: string;
  head?: GitCommit;
  upstream?: string;
  ahead?: number;
  behind?: number;
  files: GitFile[];
  stashes?: number;
  commits: GitCommit[];
  /** The upstream was deleted on the remote: ahead / behind are 0 and mean nothing, a push publishes the branch again. */
  gone?: boolean;
}

export interface GitDiff {
  path: string;
  diff: string;
  truncated: boolean;
}

export interface GitShow {
  commit: GitCommit;
  files: GitFile[];
  diff: string;
  truncated: boolean;
}

// ── Git ───────────────────────────────────────────────────

export const isUntracked = (f: GitFile) => f.index === "?";
export const isConflicted = (f: GitFile) => f.index === "U" || f.worktree === "U";
export const isStaged = (f: GitFile) => !isUntracked(f) && f.index !== ".";
export const hasUnstaged = (f: GitFile) => !isUntracked(f) && f.worktree !== ".";

/** The one letter in the change list: untracked U, conflict !, then the staged change, then the working tree's. */
export function gitLetter(f: GitFile): string {
  if (isUntracked(f)) return "U";
  if (isConflicted(f)) return "!";
  return f.index !== "." ? f.index : f.worktree;
}

export type GitTone = "add" | "del" | "moved" | "changed";

/** How a letter is colored, like editors do: added green, deleted / conflicted red, renamed quiet, the rest changed. */
export function gitTone(letter: string): GitTone {
  if (letter === "A" || letter === "U") return "add";
  if (letter === "D" || letter === "!") return "del";
  if (letter === "R" || letter === "C") return "moved";
  return "changed";
}

/** The letter of a file, or for a folder the letter of the first change inside it; null when unchanged. */
export function gitMark(status: GitStatus | null | undefined, full: string, dir: boolean): string | null {
  if (!status?.is_repo || !status.root || !status.files.length) return null;
  const rel = below(status.root, full);
  if (!rel || !rel.length) return null;
  const r = rel.join("/");
  const f = dir ? status.files.find((x) => x.path.startsWith(r + "/")) : status.files.find((x) => x.path === r);
  return f ? gitLetter(f) : null;
}

/** The Git panel's header badge: commits ahead (↑) and behind (↓) the upstream and `*` for a dirty tree; "" when none. */
export function syncBadge(status: GitStatus | null | undefined): string {
  const parts = aheadBehind(status) ? [aheadBehind(status)] : [];
  if (status?.is_repo && status.files.length > 0) parts.push("*");
  return parts.join(" ");
}

/** "↑2 ↓1": commits ahead of and behind the upstream, "" when level (or not a repository). */
export function aheadBehind(status: GitStatus | null | undefined): string {
  if (!status?.is_repo) return "";
  const parts: string[] = [];
  if ((status.ahead ?? 0) > 0) parts.push(`↑${status.ahead}`);
  if ((status.behind ?? 0) > 0) parts.push(`↓${status.behind}`);
  return parts.join(" ");
}

/** Branch / tag names pointing at a commit ("HEAD -> main, origin/main" → ["main", "origin/main"]). */
export function refNames(refs?: string): string[] {
  return (refs ?? "")
    .split(",")
    .map((r) => r.trim())
    .map((r) => (r.startsWith("HEAD -> ") ? r.slice(8) : r))
    .filter((r) => r && r !== "HEAD");
}

export function diffTotals(files: GitFile[]): { added: number; deleted: number } {
  return files.reduce((t, f) => ({ added: t.added + (f.added || 0), deleted: t.deleted + (f.deleted || 0) }), { added: 0, deleted: 0 });
}


/** Git C-quotes special path bytes even with core.quotepath off (node gitCmd / gitQuote). */
function unquoteGitPath(path: string): string | null {
  const escapes: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, '"': 34, "\\": 92 };
  const bytes: number[] = [];
  for (const token of path.match(/\\(?:[0-7]{1,3}|.)|[^\\]+/g) ?? []) {
    if (!token.startsWith("\\")) bytes.push(...new TextEncoder().encode(token));
    else {
      const byte = /^[0-7]/.test(token[1]) ? parseInt(token.slice(1), 8) : escapes[token[1]];
      if (byte === undefined || byte > 255) return null;
      bytes.push(byte);
    }
  }
  return new TextDecoder("utf-8", { ignoreBOM: true }).decode(new Uint8Array(bytes));
}

/** A multi-file diff (git show) cut into one diff per file, keyed by the new path. */
export function splitDiff(diff: string): Record<string, string> {
  const res: Record<string, string> = Object.create(null);
  let path: string | null = null;
  let buf: string[] = [];
  let hdr = false;
  const unq = (s: string) => (s[0] === '"' ? unquoteGitPath(s.slice(1, -1)) : s);
  const flush = () => {
    if (path !== null) res[path] = buf.join("\n");
  };
  for (const line of diff.split("\n")) {
    if (line.startsWith("diff --git ")) {
      flush();
      buf = [];
      hdr = true;
      // The -z file list uses raw paths; the diff headers may quote the same names.
      const s = line.slice(11);
      const m = (s.length - 1) >> 1;
      const q = / "b\/((?:[^"\\]|\\.)*)"$/.exec(line);
      const i = line.lastIndexOf(" b/");
      path = q ? unquoteGitPath(q[1]) : s.slice(m, m + 3) === " b/" && s.slice(2, m) === s.slice(m + 3) ? s.slice(m + 3) : i >= 0 ? line.slice(i + 3) : null;
    } else if (hdr) {
      if (line.startsWith("@@")) hdr = false;
      else if (/^(rename|copy) to /.test(line)) path = unq(line.replace(/^(rename|copy) to /, ""));
      // git ends a ---/+++ line with a tab when the name has a space (for GNU patch); the tab is not part of the name.
      else if (/^\+\+\+ "?b\//.test(line)) path = unq(line.slice(4).replace(/\t$/, ""))?.slice(2) ?? null;
    }
    buf.push(line);
  }
  flush();
  return res;
}

// ── the viewer ────────────────────────────────────────────

export type ViewKind = "directory" | "markdown" | "json" | "notebook" | "html" | "video" | "audio" | "code" | "image" | "pdf" | "sheet" | "workbook" | "office" | "binary";

const VIDEO_EXTS = ["mp4", "m4v", "mov", "webm", "mkv", "ogv", "avi"];
const AUDIO_EXTS = ["mp3", "m4a", "aac", "wav", "flac", "ogg", "oga", "opus", "caf", "aiff", "aif"];

/** How the viewer shows a file. */
export function viewKind(f: FileContent): ViewKind {
  if (f.is_dir) return "directory";
  const mime = f.mime ?? "";
  if (f.text === undefined || f.text === null) {
    if (mime.startsWith("image/")) return "image";
    if (mime.startsWith("video/") || VIDEO_EXTS.includes(extOf(f.name))) return "video";
    if (mime.startsWith("audio/") || AUDIO_EXTS.includes(extOf(f.name))) return "audio";
    if (mime === "application/pdf" || extOf(f.name) === "pdf") return "pdf";
    if (WORKBOOK_EXTS.includes(extOf(f.name))) return "workbook";
    if ([...OFFICE_RENDERED, ...OFFICE_CONVERTED].includes(extOf(f.name))) return "office";
    return "binary";
  }
  const ext = extOf(f.name);
  if (ext === "rtf") return "office"; // RTF is text, but its source is markup nobody reads
  if (ext === "ipynb") return "notebook";
  if (["html", "htm", "xhtml"].includes(ext)) return "html";
  if (ext === "svg") return "image"; // drawn by <img>, where its scripts never run
  if (DELIMITED_EXTS.includes(ext) || mime === "text/csv" || mime === "text/tab-separated-values") return "sheet";
  if (["md", "markdown", "mdx", "mkd"].includes(ext) || mime === "text/markdown") return ext ? "markdown" : "code";
  if (["json", "jsonc", "json5", "geojson", "webmanifest"].includes(ext) || (mime.includes("json") && !["jsonl", "ndjson"].includes(ext))) return "json";
  return "code";
}

/** What a machine can draw a thumbnail of (node file.thumb: images; PDF, video, Office and iWork through Quick Look on
 * a Mac or pdftoppm / ffmpeg elsewhere), as iOS asks (FileThumbnails.extensions). Code and text keep their glyph; an
 * empty file has nothing to draw. */
export function thumbable(name: string, size: number): boolean {
  if (size <= 0) return false;
  const ext = extOf(name);
  return ["png", "jpg", "jpeg", "gif", "webp", "heic", "heif", "tiff", "tif", "bmp", "svg", "avif", "pdf"].includes(ext) || [...VIDEO_EXTS, ...OFFICE_RENDERED, ...OFFICE_CONVERTED, ...WORKBOOK_EXTS].includes(ext);
}

/** Text into lines; a final newline does not make an empty last line. */
export function splitLines(text: string): string[] {
  if (!text) return [];
  const lines = text.split(/\r?\n/);
  if (lines.length > 1 && lines[lines.length - 1] === "") lines.pop();
  return lines;
}

/** Columns a line takes in a monospaced font: wide (CJK, emoji) characters take two. */
export function columns(s: string): number {
  let n = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff) {
      n += 2;
      i++;
    } else n += c >= 0x1100 && (c <= 0x115f || (c >= 0x2e80 && c <= 0xa4cf) || (c >= 0xac00 && c <= 0xd7a3) || (c >= 0xf900 && c <= 0xfaff) || (c >= 0xfe30 && c <= 0xfe4f) || (c >= 0xff00 && c <= 0xff60) || (c >= 0xffe0 && c <= 0xffe6)) ? 2 : 1;
  }
  return n;
}

/** A blob's bytes from base64. */
export function base64Bytes(data: string): Uint8Array<ArrayBuffer> {
  const bin = atob(data);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

/**
 * JSON re-indented without parsing its values: key order and big numbers stay exactly as written (JSON.parse would
 * put integer-like keys first and round 64-bit ids). Returns null when the text is not valid JSON.
 */
export function prettyJSON(text: string, indent = "  "): string | null {
  try {
    JSON.parse(text);
  } catch {
    return null;
  }
  let out = "";
  let depth = 0;
  const n = text.length;
  for (let i = 0; i < n; i++) {
    const c = text[i];
    if (c === '"') {
      let j = i + 1;
      while (j < n && text[j] !== '"') j += text[j] === "\\" ? 2 : 1;
      out += text.slice(i, j + 1);
      i = j;
    } else if (c === "{" || c === "[") {
      let j = i + 1;
      while (j < n && /\s/.test(text[j])) j++;
      if (text[j] === (c === "{" ? "}" : "]")) {
        out += c + text[j];
        i = j;
      } else {
        depth++;
        out += c + "\n" + indent.repeat(depth);
      }
    } else if (c === "}" || c === "]") {
      depth--;
      out += "\n" + indent.repeat(depth) + c;
    } else if (c === ",") {
      out += ",\n" + indent.repeat(depth);
    } else if (c === ":") {
      out += ": ";
    } else if (!/\s/.test(c)) {
      out += c;
    }
  }
  return out;
}

// ── Markdown files ────────────────────────────────────────

/** A fence line's run of backticks or tildes (three or more): ```` opens a block only ```` or longer ends. */
function openingFence(t: string): string {
  return /^(`{3,}|~{3,})/.exec(t)![1];
}

/** Whether `t` ends the block `fence` opened (CommonMark): the same character, at least as many, nothing after. */
function closesFence(t: string, fence: string): boolean {
  const run = /^(`+|~+)/.exec(t)?.[1];
  return !!run && run[0] === fence[0] && run.length >= fence.length && !t.slice(run.length).trim();
}

/**
 * The HTML READMEs use (centered <p>, <img width=…>, image grids in <table>) as Markdown; other tags dropped, their
 * text kept. react-markdown shows raw HTML as text. Code fences are left alone. (iOS MarkdownHTML.simplify)
 */
export function simplifyHTML(md: string): string {
  if (!md.includes("<")) return md;
  const out: string[] = [];
  let fence: string | null = null;
  let table: string[] | null = null;
  for (const line of md.split("\n")) {
    const t = line.trim();
    if (fence) {
      if (closesFence(t, fence)) fence = null;
      out.push(line);
      continue;
    }
    if (t.startsWith("```") || t.startsWith("~~~")) {
      fence = openingFence(t);
      out.push(line);
      continue;
    }
    if (table) {
      table.push(line);
      if (/<\/table>/i.test(t)) {
        out.push(...htmlTable(table.join("\n")));
        table = null;
      }
      continue;
    }
    if (/^<table\b/i.test(t)) {
      if (/<\/table>/i.test(t)) out.push(...htmlTable(t));
      else table = [line];
      continue;
    }
    if (t.startsWith("<") && !t.startsWith("<http")) {
      const s = inlineHTML(t);
      if (s) out.push(s);
      continue;
    }
    out.push(line);
  }
  if (table) out.push(...table);
  return out.join("\n");
}

function htmlTable(html: string): string[] {
  const rows = captures(/<tr\b[^>]*>([\s\S]*?)<\/tr>/gi, html)
    .map((row) => captures(/<t[dh]\b[^>]*>([\s\S]*?)<\/t[dh]>/gi, row).map((c) => inlineHTML(c).replace(/\|/g, "\\|")))
    .filter((r) => r.length);
  if (!rows.length) return [];
  const width = Math.max(...rows.map((r) => r.length));
  const line = (cells: string[]) => "| " + [...cells, ...Array(width - cells.length).fill("")].join(" | ") + " |";
  return ["", line(rows[0]), line(Array(width).fill("---")), ...rows.slice(1).map(line), ""];
}

/** Images and links into Markdown, line breaks into spaces, other tags dropped, entities decoded. */
export function inlineHTML(html: string): string {
  let s = html.replace(/<img\b[^>]*>/gi, (tag) => {
    const src = attr("src", tag);
    return src ? `![${attr("alt", tag) ?? ""}](${src})` : "";
  });
  s = s.replace(/<a\b[^>]*>([\s\S]*?)<\/a>/gi, (tag, inner: string) => {
    const text = inner.replace(/<[^>]+>/g, "");
    const href = attr("href", tag);
    return href ? `[${text}](${href})` : text;
  });
  s = s.replace(/<br\s*\/?>/gi, " ").replace(/<[^>]+>/g, "");
  for (const [k, v] of [
    ["&nbsp;", " "],
    ["&lt;", "<"],
    ["&gt;", ">"],
    ["&quot;", '"'],
    ["&amp;", "&"],
  ])
    s = s.split(k).join(v);
  return s.split(/\s+/).filter(Boolean).join(" ");
}

function attr(name: string, tag: string): string | null {
  return new RegExp(`\\b${name}\\s*=\\s*["']([^"']*)["']`, "i").exec(tag)?.[1] ?? null;
}

function captures(re: RegExp, s: string): string[] {
  return [...s.matchAll(re)].map((m) => m[1]);
}

/**
 * A long Markdown file cut between top-level blocks into pieces of about `target` lines, so the page lays out only
 * what is on screen. Never inside a code fence or display math, before an indented line (a list item's continuation,
 * indented code) or a table's rows; link definitions go with every piece so references still resolve. (iOS MarkdownChunks)
 */
export function markdownChunks(text: string, target = 40): string[] {
  const lines = text.split("\n");
  if (lines.length <= target) return [text];
  const defs = lines.filter((l) => /^ {0,3}\[[^\]]+\]:\s*\S/.test(l));
  const out: string[] = [];
  let cur: string[] = [];
  let fence: string | null = null;
  // The delimiter that ends an open display formula ($$ … $$ or \[ … \]), which may hold blank lines.
  let math: string | null = null;
  lines.forEach((line, i) => {
    const t = line.trim();
    if (fence) {
      if (closesFence(t, fence)) fence = null;
    } else if (math) {
      if (t.includes(math)) math = null;
    } else if (t.startsWith("```") || t.startsWith("~~~")) fence = openingFence(t);
    else if ((t.match(/(?<!\\)\$\$/g) ?? []).length % 2) math = "$$";
    else if (/(?<!\\)\\\[/.test(t) && !t.slice(t.lastIndexOf("\\[")).includes("\\]")) math = "\\]";
    cur.push(line);
    if (fence || math || cur.length < target || t || i + 1 >= lines.length) return;
    const next = lines[i + 1];
    if (next.startsWith(" ") || next.startsWith("\t") || !next.trim()) return;
    out.push(cur.join("\n"));
    cur = [];
  });
  if (cur.length) out.push(cur.join("\n"));
  if (!defs.length || out.length < 2) return out;
  const tail = "\n\n" + defs.join("\n");
  return out.map((c) => c + tail);
}
