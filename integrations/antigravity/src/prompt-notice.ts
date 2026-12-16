import { createHash, randomBytes } from "node:crypto";
import {
  closeSync,
  constants,
  fstatSync,
  fsyncSync,
  lstatSync,
  openSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";

// Turn failure notices and retry markers live beside the conversation's history epoch and observed wakes:
// bounded, atomic, user-private receipt files the companion reloads after a restart.
export const PROMPT_NOTICES = ".persona-prompt-notices";
export const MAX_PROMPT_NOTICES = 64;
export const MAX_PROMPT_NOTICE_BYTES = 64 * 1024;
export const PROMPT_RETRIES = ".persona-prompt-retries";
export const MAX_PROMPT_RETRIES = 64;
export const MAX_PROMPT_RETRY_BYTES = 64 * 1024;
const MAX_NOTICE_TEXT = 16 * 1024;
const MAX_ERROR_FIELD = 8 * 1024;
const MAX_ERROR_KEYS = 24;
const MAX_TS = 64;
const MAX_INPUT = 1_000_000;
const MAX_TIME = 8.64e15;

export interface PromptRetryReceipt {
  base: number;
  inputCount: number;
  textHash: string;
  startedAt: number;
  retriedAt: number;
  endedAt: number;
}

export interface PromptRetryInput {
  base: number;
  inputCount: number;
  text?: string;
  textHash?: string;
  startedAt: number;
  retriedAt: number;
  endedAt: number;
}

export interface PromptNoticeError {
  [key: string]: string | number | boolean | null;
}

export interface PromptNotice {
  text: string;
  ts: string;
  error?: PromptNoticeError;
}

export interface PromptNoticeReceipt {
  startedAt: number;
  textHash: string;
  notice: PromptNotice;
}

export type PromptNoticeReceipts = Map<number, PromptNoticeReceipt>;

export function promptTextDigest(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function cleanError(value: unknown): PromptNoticeError | undefined {
  if (!isObject(value)) return undefined;
  const out: PromptNoticeError = {};
  let count = 0;
  for (const [key, raw] of Object.entries(value)) {
    if (count >= MAX_ERROR_KEYS) break;
    if (!/^[A-Za-z0-9_]{1,64}$/.test(key)) continue;
    if (typeof raw === "string") {
      out[key] = raw.slice(0, MAX_ERROR_FIELD);
    } else if (typeof raw === "boolean" || (typeof raw === "number" && Number.isFinite(raw)) || raw === null) {
      out[key] = raw;
    } else {
      continue;
    }
    count++;
  }
  return count ? out : undefined;
}

function cleanNotice(value: unknown): PromptNotice | undefined {
  if (!isObject(value)) return undefined;
  const text = typeof value.text === "string" ? value.text.slice(0, MAX_NOTICE_TEXT) : "";
  const ts = typeof value.ts === "string" && value.ts.length > 0 && value.ts.length <= MAX_TS &&
    Number.isFinite(Date.parse(value.ts)) ? value.ts : "";
  if (!text.trim() || !ts) return undefined;
  const error = cleanError(value.error);
  return { text, ts, ...(error ? { error } : {}) };
}

function cleanReceipt(input: unknown, value: unknown): { input: number; receipt: PromptNoticeReceipt } | undefined {
  if (!isObject(value) || typeof input !== "number" || !Number.isSafeInteger(input) || input <= 0 || input > MAX_INPUT) {
    return undefined;
  }
  const startedAt = value.startedAt;
  if (typeof startedAt !== "number" || !Number.isFinite(startedAt) || startedAt < 0 || startedAt > MAX_TIME) {
    return undefined;
  }
  const textHash = typeof value.textHash === "string" && /^[0-9a-f]{64}$/.test(value.textHash) ? value.textHash : "";
  const notice = cleanNotice(value.notice);
  if (!textHash || !notice) return undefined;
  return { input, receipt: { startedAt, textHash, notice } };
}

export function parsePromptNotices(raw: string): PromptNoticeReceipts {
  const out: PromptNoticeReceipts = new Map();
  if (!raw || raw.length > MAX_PROMPT_NOTICE_BYTES) return out;
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return out;
  }
  if (!isObject(parsed) || parsed.version !== 1 || !Array.isArray(parsed.notices) || parsed.notices.length > MAX_PROMPT_NOTICES) {
    return out;
  }
  for (const entry of parsed.notices) {
    if (!isObject(entry)) continue;
    const cleaned = cleanReceipt(entry.input, entry);
    if (cleaned) out.set(cleaned.input, cleaned.receipt);
  }
  return out;
}

export function serializePromptNotices(receipts: PromptNoticeReceipts): string {
  const entries: { input: number; receipt: PromptNoticeReceipt }[] = [];
  for (const [input, receipt] of receipts) {
    const cleaned = cleanReceipt(input, receipt);
    if (cleaned) entries.push(cleaned);
  }
  entries.sort((a, b) => a.receipt.startedAt - b.receipt.startedAt || a.input - b.input);
  if (entries.length > MAX_PROMPT_NOTICES) entries.splice(0, entries.length - MAX_PROMPT_NOTICES);
  const encode = () => `${JSON.stringify({
    version: 1,
    notices: entries.map(({ input, receipt }) => ({ input, ...receipt })),
  })}\n`;
  let text = encode();
  while (entries.length > 1 && Buffer.byteLength(text) > MAX_PROMPT_NOTICE_BYTES) {
    entries.shift();
    text = encode();
  }
  if (Buffer.byteLength(text) > MAX_PROMPT_NOTICE_BYTES) {
    return `${JSON.stringify({ version: 1, notices: [] })}\n`;
  }
  return text;
}

function readBoundedFile(dir: string, fileName: string, maxBytes: number): string {
  try {
    if (!lstatSync(dir).isDirectory()) return "";
    const path = join(dir, fileName);
    const entry = lstatSync(path, { throwIfNoEntry: false });
    if (!entry || !entry.isFile() || entry.size > maxBytes) return "";
    const fd = openSync(path, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0) | (constants.O_NONBLOCK ?? 0));
    try {
      const info = fstatSync(fd);
      if (!info.isFile() || info.size > maxBytes) return "";
      return readFileSync(fd, "utf8");
    } finally {
      closeSync(fd);
    }
  } catch {
    return "";
  }
}

function writeAtomicFile(dir: string, fileName: string, content: string): boolean {
  try {
    if (!lstatSync(dir).isDirectory()) return false;
    const path = join(dir, fileName);
    const existing = lstatSync(path, { throwIfNoEntry: false });
    if (existing && !existing.isFile()) return false;
    const temp = join(dir, `${fileName}.${process.pid}.${randomBytes(8).toString("hex")}`);
    const fd = openSync(
      temp,
      constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL | (constants.O_NOFOLLOW ?? 0),
      0o600,
    );
    try {
      try {
        writeFileSync(fd, content);
        fsyncSync(fd);
      } finally {
        closeSync(fd);
      }
      renameSync(temp, path);
      return true;
    } catch (error) {
      try { rmSync(temp, { force: true }); } catch { /* Preserve the write failure. */ }
      throw error;
    }
  } catch {
    return false;
  }
}

export function readPromptNotices(dir: string): PromptNoticeReceipts {
  const raw = readBoundedFile(dir, PROMPT_NOTICES, MAX_PROMPT_NOTICE_BYTES);
  return raw ? parsePromptNotices(raw) : new Map();
}

export function writePromptNotices(dir: string, receipts: PromptNoticeReceipts): boolean {
  return writeAtomicFile(dir, PROMPT_NOTICES, serializePromptNotices(receipts));
}

function cleanRetryReceipt(value: unknown): PromptRetryReceipt | undefined {
  if (!isObject(value)) return undefined;
  const { base, inputCount, startedAt, retriedAt, endedAt } = value;
  if (typeof base !== "number" || !Number.isSafeInteger(base) || base < -1 || base > MAX_INPUT) return undefined;
  if (typeof inputCount !== "number" || !Number.isSafeInteger(inputCount) || inputCount <= 0 || inputCount > MAX_INPUT) {
    return undefined;
  }
  if (typeof startedAt !== "number" || !Number.isFinite(startedAt) || startedAt < 0 || startedAt > MAX_TIME) return undefined;
  if (typeof retriedAt !== "number" || !Number.isFinite(retriedAt) || retriedAt < 0 || retriedAt > MAX_TIME) return undefined;
  let cleanEndedAt = Infinity;
  if (endedAt !== undefined && endedAt !== null && endedAt !== Infinity) {
    if (typeof endedAt !== "number" || !Number.isFinite(endedAt) || endedAt < 0 || endedAt > MAX_TIME) return undefined;
    cleanEndedAt = endedAt;
  }
  let textHash = typeof value.textHash === "string" && /^[0-9a-f]{64}$/.test(value.textHash) ? value.textHash : "";
  if (!textHash && typeof value.text === "string") textHash = promptTextDigest(value.text);
  if (!textHash) return undefined;
  return { base, inputCount, textHash, startedAt, retriedAt, endedAt: cleanEndedAt };
}

export function parsePromptRetries(raw: string): PromptRetryReceipt[] {
  if (!raw || raw.length > MAX_PROMPT_RETRY_BYTES) return [];
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return [];
  }
  if (!isObject(parsed) || parsed.version !== 1 || !Array.isArray(parsed.retries) || parsed.retries.length > MAX_PROMPT_RETRIES) {
    return [];
  }
  const out: PromptRetryReceipt[] = [];
  for (const entry of parsed.retries) {
    if (!isObject(entry) || typeof entry.textHash !== "string" || !/^[0-9a-f]{64}$/.test(entry.textHash)) continue;
    const cleaned = cleanRetryReceipt({ ...entry, text: undefined });
    if (cleaned) out.push(cleaned);
  }
  return out;
}

export function serializePromptRetries(retries: readonly PromptRetryInput[]): string {
  const entries: PromptRetryReceipt[] = [];
  for (const retry of retries) {
    const cleaned = cleanRetryReceipt(retry);
    if (cleaned) entries.push(cleaned);
  }
  entries.sort((a, b) => a.startedAt - b.startedAt || a.retriedAt - b.retriedAt || a.inputCount - b.inputCount || a.base - b.base);
  if (entries.length > MAX_PROMPT_RETRIES) entries.splice(0, entries.length - MAX_PROMPT_RETRIES);
  const encode = () => `${JSON.stringify({
    version: 1,
    retries: entries.map(({ base, inputCount, textHash, startedAt, retriedAt, endedAt }) => ({
      base,
      inputCount,
      textHash,
      startedAt,
      retriedAt,
      ...(Number.isFinite(endedAt) ? { endedAt } : {}),
    })),
  })}\n`;
  let text = encode();
  while (entries.length > 1 && Buffer.byteLength(text) > MAX_PROMPT_RETRY_BYTES) {
    entries.shift();
    text = encode();
  }
  if (Buffer.byteLength(text) > MAX_PROMPT_RETRY_BYTES) {
    return `${JSON.stringify({ version: 1, retries: [] })}\n`;
  }
  return text;
}

export function readPromptRetries(dir: string): PromptRetryReceipt[] {
  const raw = readBoundedFile(dir, PROMPT_RETRIES, MAX_PROMPT_RETRY_BYTES);
  return raw ? parsePromptRetries(raw) : [];
}

export function writePromptRetries(dir: string, retries: readonly PromptRetryInput[]): boolean {
  return writeAtomicFile(dir, PROMPT_RETRIES, serializePromptRetries(retries));
}
