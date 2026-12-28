// Incremental prefix cache for streaming Markdown preprocessing (prepareChunkMarkdown + splitChunks).
// While a reply streams token-by-token, settled top-level blocks above the last safe blank-line boundary are kept
// prepared and split once; only the growing tail is passed through replyBreaks -> repairStreamingMarkdown ->
// normalizeMath -> linkify -> splitChunks. Whenever any cross-block construct appears (reference definitions, HTML
// blocks, open fences/math, odd backticks or emphasis markers, adjacent picture paragraphs, or continuation lines),
// it falls back to the full-document path so output is 100% character- and offset-identical.

import { linkify, normalizeMath, splitCode } from "../markdown-syntax";
import { replyBreaks } from "../reply-breaks";
import { closes, fenceRun, splitChunks, type Chunk, type Fence } from "./chunks";
import { repairStreamingMarkdown } from "./repair";

export interface PreparedMarkdownResult {
  md: string;
  chunks: Chunk[] | null;
}

export interface StreamingPrepareOptions {
  streaming: boolean;
  lineBreaks: boolean;
  sharePreview: boolean;
  split: boolean;
}

const CONTINUES = /^[\t ]|^(?:[-+*]|\d{1,9}[.)])(?:[\t ]|$)|^>/;
const MAY_CONTINUE = /^(?:[-+*]|\d{1,9}[.)]?)$/;
const REFERENCE_DEF = /\[(?:\\[^\r\n]|[^[\]\\]){1,999}\]:/;
const HTML_BLOCK = /^ {0,3}<(?:!--|\?|!\[CDATA\[|![A-Za-z]|\/?[A-Za-z][A-Za-z0-9-]*(?:[\t />]|$))/m;

export function prepareChunkMarkdown(text: string, streaming: boolean, lineBreaks: boolean, sharePreview: boolean): string {
  if (sharePreview) return linkify(text, { math: false });
  const lines = lineBreaks ? replyBreaks(text) : text;
  return linkify(normalizeMath(streaming ? repairStreamingMarkdown(lines) : lines), { math: true });
}

function hasWholeDocumentConstruct(text: string): boolean {
  if (text.includes("]:") && REFERENCE_DEF.test(text)) return true;
  return text.includes("<") && HTML_BLOCK.test(text);
}

function escaped(text: string, i: number): boolean {
  let n = 0;
  for (let j = i - 1; j >= 0 && text[j] === "\\"; j--) n++;
  return n % 2 === 1;
}

function bullet(text: string, i: number): boolean {
  if (text[i + 1] !== " " && text[i + 1] !== "\t") return false;
  for (let j = i - 1; j >= 0; j--) {
    if (text[j] === "\n") return true;
    if (text[j] !== " " && text[j] !== "\t") return false;
  }
  return true;
}

/** True when `segment` ends cleanly at a top-level blank line with no cross-boundary state that could change how
 *  replyBreaks, repairStreamingMarkdown, normalizeMath, linkify, or splitChunks process a following block. */
function isSafePrefixSegment(segment: string): boolean {
  if (!segment.endsWith("\n\n") && !segment.endsWith("\r\n\r\n")) return false;
  if (hasWholeDocumentConstruct(segment)) return false;

  // 1. No open code fence at end, and collect text outside top-level fences.
  let fence: Fence | null = null;
  const outsideLines: string[] = [];
  for (const line of segment.split(/\r?\n/)) {
    const run = fenceRun(line);
    if (run) fence = !fence ? run : closes(fence, run) ? null : fence;
    else if (!fence) outsideLines.push(line);
  }
  if (fence) return false;
  const outside = outsideLines.join("\n");

  // 2. Even count of unescaped backticks outside fences (matches repairStreamingMarkdown + prevents cross-boundary code spans).
  let ticks = 0;
  for (let i = 0; i < outside.length; i++) {
    if (outside[i] === "`" && !escaped(outside, i)) ticks++;
  }
  if (ticks % 2 !== 0) return false;

  // 3. No *** run and even counts of ** and non-bullet * outside fences (matches repairStreamingMarkdown balance()).
  if (outside.includes("*")) {
    let doubleCount = 0;
    let singleCount = 0;
    for (let i = 0; i < outside.length; ) {
      if (outside[i] !== "*" || escaped(outside, i)) {
        i++;
        continue;
      }
      let end = i;
      while (outside[end] === "*") end++;
      const len = end - i;
      if (len >= 3) return false;
      if (len === 2) doubleCount++;
      else if (len === 1 && !bullet(outside, i)) singleCount++;
      i = end;
    }
    if (doubleCount % 2 !== 0 || singleCount % 2 !== 0) return false;
  }

  // 4. Balanced math delimiters ($$, \[...\], \(...\)) outside code blocks/spans.
  const nonCode = splitCode(segment).filter((_, i) => i % 2 === 0).join("\n");
  if (nonCode.includes("$") || nonCode.includes("\\[") || nonCode.includes("\\(")) {
    let dollars = 0;
    for (let i = 0; i < nonCode.length - 1; i++) {
      if (nonCode[i] === "\\") {
        i++;
        continue;
      }
      if (nonCode[i] === "$" && nonCode[i + 1] === "$") {
        dollars++;
        i++;
      }
    }
    if (dollars % 2 !== 0) return false;
    // Strip matched \[...\] and \(...\); any leftover opener could pair with a closer in the tail.
    const stripped = nonCode
      .replace(/(?<!\\)\\\[[\s\S]+?\\\]/g, "")
      .replace(/(?<!\\)\\\([\s\S]+?\\\)/g, "");
    if (/(?<!\\)\\\[/.test(stripped) || /(?<!\\)\\\(/.test(stripped)) return false;
  }

  return true;
}

/** True when `tail` starts cleanly with a new top-level block right after a blank line (so splitChunks cuts before it). */
function isSafeTailStart(tail: string): boolean {
  if (!tail || tail.startsWith("\n") || tail.startsWith("\r")) return false;
  const nl = tail.indexOf("\n");
  const firstLine = (nl < 0 ? tail : tail.slice(0, nl)).replace(/\r$/, "");
  if (!firstLine.trim()) return false;
  if (CONTINUES.test(firstLine)) return false;
  if (nl < 0 && MAY_CONTINUE.test(firstLine)) return false;
  return true;
}

/** Finds the latest safe raw cut offset (right after a blank line outside fences and $$ blocks, followed by a safe
 *  non-continuing block start) so we can seal completed blocks in `raw`. Returns 0 if no safe cut exists. */
function findLastSafeRawCut(raw: string): number {
  if (!raw.includes("\n\n") && !raw.includes("\r\n\r\n")) return 0;
  let fence: Fence | null = null;
  let math = false;
  let pending: number | null = null;
  let lastCut = 0;
  for (let start = 0; start <= raw.length; ) {
    const nl = raw.indexOf("\n", start);
    const end = nl < 0 ? raw.length : nl;
    const line = raw.slice(start, end).replace(/\r$/, "");
    if (pending !== null && line.trim()) {
      if (!CONTINUES.test(line) && !(nl < 0 && MAY_CONTINUE.test(line))) {
        lastCut = pending;
      }
      pending = null;
    }
    const run = fenceRun(line);
    if (run) fence = !fence ? run : closes(fence, run) ? null : fence;
    else if (!fence && /^ {0,3}(?:\$\$|\\\$\\\$)[\t ]*$/.test(line)) math = !math;
    else if (!fence && /^ {0,3}\\\[[\t ]*$/.test(line)) math = true;
    else if (!fence && /^ {0,3}\\\][\t ]*$/.test(line)) math = false;
    if (!fence && !math && !line.trim() && nl >= 0) pending = nl + 1;
    if (nl < 0) break;
    start = nl + 1;
  }
  return lastCut;
}

interface CacheEntry {
  lineBreaks: boolean;
  sharePreview: boolean;
  rawPrefix: string;
  preparedPrefix: string;
  sealedChunks: Chunk[];
  lastChunkHasPicture: boolean;
}

export interface StreamingMarkdownCache {
  prepareAndSplit(text: string, opts: StreamingPrepareOptions): PreparedMarkdownResult;
  reset(): void;
}

export function createStreamingMarkdownCache(): StreamingMarkdownCache {
  let entry: CacheEntry | null = null;

  function sealFrom(raw: string, opts: StreamingPrepareOptions, existing: CacheEntry | null): CacheEntry | null {
    const cut = findLastSafeRawCut(raw);
    if (cut <= 0) return existing;
    const seg = raw.slice(0, cut);
    if (!isSafePrefixSegment(seg)) return existing;
    const preparedSeg = prepareChunkMarkdown(seg, false, opts.lineBreaks, opts.sharePreview);
    if (hasWholeDocumentConstruct(preparedSeg)) return existing;
    // splitChunks needs a following block to see the cut at the end of `seg`; split with a sentinel top-level line.
    const probe = splitChunks(`${preparedSeg}X`);
    if (probe.length < 2) return existing;
    const segChunks = probe.slice(0, -1);
    const totalSegLen = segChunks.reduce((sum, c) => sum + c.content.length, 0);
    if (totalSegLen !== preparedSeg.length) return existing;
    const segFirstHasPic = segChunks[0].content.includes("![");
    if (existing?.lastChunkHasPicture && segFirstHasPic) return existing;
    const offset = existing ? existing.preparedPrefix.length : 0;
    const shifted = offset === 0
      ? segChunks
      : segChunks.map((c) => ({ start: c.start + offset, content: c.content }));
    const sealedChunks = existing ? [...existing.sealedChunks, ...shifted] : shifted;
    const lastChunkHasPicture = sealedChunks[sealedChunks.length - 1].content.includes("![");
    return {
      lineBreaks: opts.lineBreaks,
      sharePreview: opts.sharePreview,
      rawPrefix: existing ? existing.rawPrefix + seg : seg,
      preparedPrefix: existing ? existing.preparedPrefix + preparedSeg : preparedSeg,
      sealedChunks,
      lastChunkHasPicture,
    };
  }

  return {
    prepareAndSplit(text: string, opts: StreamingPrepareOptions): PreparedMarkdownResult {
      if (!opts.split) {
        return { md: prepareChunkMarkdown(text, opts.streaming, opts.lineBreaks, opts.sharePreview), chunks: null };
      }

      if (
        entry &&
        entry.lineBreaks === opts.lineBreaks &&
        entry.sharePreview === opts.sharePreview &&
        text.startsWith(entry.rawPrefix)
      ) {
        const tail = text.slice(entry.rawPrefix.length);
        if (tail && isSafeTailStart(tail) && !hasWholeDocumentConstruct(tail)) {
          // Advance sealed prefix when the tail itself has new completed safe blocks.
          const advanced = sealFrom(tail, opts, entry);
          if (advanced && advanced !== entry) {
            entry = advanced;
          }
          const curTail = text.slice(entry.rawPrefix.length);
          if (curTail && isSafeTailStart(curTail) && !hasWholeDocumentConstruct(curTail)) {
            const preparedTail = prepareChunkMarkdown(curTail, opts.streaming, opts.lineBreaks, opts.sharePreview);
            if (preparedTail === "") {
              return { md: entry.preparedPrefix, chunks: entry.sealedChunks };
            }
            if (!hasWholeDocumentConstruct(preparedTail)) {
              const tailChunks = splitChunks(preparedTail);
              const firstTailHasPic = tailChunks[0].content.includes("![");
              if (!(entry.lastChunkHasPicture && firstTailHasPic)) {
                const offset = entry.preparedPrefix.length;
                const shiftedTail = tailChunks.map((c) => ({ start: c.start + offset, content: c.content }));
                return {
                  md: entry.preparedPrefix + preparedTail,
                  chunks: [...entry.sealedChunks, ...shiftedTail],
                };
              }
            }
          }
        }
      }

      // Full-document fallback (initial render, edit/reset, or cross-block construct present).
      entry = null;
      const md = prepareChunkMarkdown(text, opts.streaming, opts.lineBreaks, opts.sharePreview);
      const chunks = splitChunks(md);
      if (chunks.length > 1) {
        entry = sealFrom(text, opts, null);
      }
      return { md, chunks };
    },
    reset() {
      entry = null;
    },
  };
}
