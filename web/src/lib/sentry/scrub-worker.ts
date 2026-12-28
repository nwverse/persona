// Off-main-thread envelope scrubbing and gzip compression for Sentry telemetry (lib/sentry/sentry-start.ts).
// Uses a lazy dedicated Worker (scrub.worker.ts) while the page is visible and online; falls back synchronously to the
// main thread when Worker is unavailable, when the worker errors, or when the page is hidden/unloading (pagehide /
// beforeunload) so zero keepalive telemetry events are lost.

import { scrubEnvelope, type Scrubbers } from "./scrub";
import type { ScrubWorkerReply, ScrubWorkerRequest } from "./scrub.worker";

/** A body bigger than this goes gzipped (Content-Encoding: gzip, which the server takes). */
export const GZIP_FROM = 16_384;
/** The items whose payload the transport scrubs itself (scrub.ts scrubEnvelope): replay recordings and profiles. */
export const SCRUBBED_ITEMS = /"type":"(?:replay_recording|profile_chunk|profile)"/;

export interface PreparedEnvelope {
  body: BodyInit;
  size: number;
  gzip: boolean;
}

const ENCODER = new TextEncoder();
const DECODER = new TextDecoder();

type Pending = {
  req: Omit<ScrubWorkerRequest, "id" | "pages">;
  scrubbers: Scrubbers;
  retries: number;
  resolve: (result: PreparedEnvelope | null) => void;
};

let worker: Worker | null = null;
let workerFailed = false;
let unloading = false;
let unloadListening = false;
let nextId = 1;
const pending = new Map<number, Pending>();
const sentPages = new Map<string, string>();

const onUnload = () => {
  unloading = true;
};

const onPageShow = () => {
  unloading = false;
};

function attachUnloadListeners(): void {
  if (unloadListening || typeof window === "undefined") return;
  unloadListening = true;
  window.addEventListener("pagehide", onUnload);
  window.addEventListener("beforeunload", onUnload);
  window.addEventListener("pageshow", onPageShow);
}

function detachUnloadListeners(): void {
  if (!unloadListening || typeof window === "undefined") return;
  unloadListening = false;
  window.removeEventListener("pagehide", onUnload);
  window.removeEventListener("beforeunload", onUnload);
  window.removeEventListener("pageshow", onPageShow);
}

/** Main-thread preparation path: scrubs and optionally gzips an envelope directly. */
export async function prepareEnvelopeSync(
  body: string | Uint8Array,
  s: Scrubbers,
  gzipFrom = GZIP_FROM,
): Promise<PreparedEnvelope | null> {
  let bytes: Uint8Array;
  if (typeof body === "string") {
    const text = SCRUBBED_ITEMS.test(body) ? scrubEnvelope(body, s) : body;
    if (text === null) return null;
    bytes = ENCODER.encode(text);
  } else {
    // a binary envelope is one with a compressed recording, which cannot be scrubbed: never sent
    if (SCRUBBED_ITEMS.test(DECODER.decode(body))) return null;
    bytes = body;
  }
  if (bytes.length > gzipFrom && typeof CompressionStream === "function" && typeof ReadableStream === "function") {
    const gz = await new Response(new ReadableStream<BufferSource>({ start(c) { c.enqueue(bytes as BufferSource); c.close(); } }).pipeThrough(new CompressionStream("gzip"))).arrayBuffer();
    return { body: gz, size: gz.byteLength, gzip: true };
  }
  return { body: bytes as BodyInit, size: bytes.length, gzip: false };
}

function shouldUseMainThread(): boolean {
  if (workerFailed || unloading || typeof Worker === "undefined") return true;
  if (typeof document !== "undefined" && document.visibilityState === "hidden") return true;
  return false;
}

function failWorker(): void {
  workerFailed = true;
  const dead = worker;
  worker = null;
  dead?.terminate();
  const queued = [...pending.values()];
  pending.clear();
  for (const item of queued) {
    void prepareEnvelopeSync(item.req.body, item.scrubbers, item.req.gzipFrom)
      .then(item.resolve, () => item.resolve(null));
  }
}

function sendToWorker(id: number, item: Pending, pages: Record<string, string>): void {
  try {
    const message: ScrubWorkerRequest = { ...item.req, id, pages };
    worker!.postMessage(message);
  } catch {
    failWorker();
  }
}

function receive(reply: ScrubWorkerReply): void {
  const item = pending.get(reply.id);
  if (!item) return;
  if (reply.kind === "need-pages") {
    if (item.retries >= 2) {
      pending.delete(reply.id);
      void prepareEnvelopeSync(item.req.body, item.scrubbers, item.req.gzipFrom)
        .then(item.resolve, () => item.resolve(null));
      return;
    }
    item.retries++;
    const resolved: Record<string, string> = {};
    for (const url of reply.urls) {
      const page = item.scrubbers.page(url);
      sentPages.set(url, page);
      resolved[url] = page;
    }
    sendToWorker(reply.id, item, resolved);
    return;
  }
  pending.delete(reply.id);
  if (reply.body === null) {
    item.resolve(null);
    return;
  }
  item.resolve({ body: reply.body, size: reply.body.byteLength, gzip: reply.gzip });
}

function spawnWorker(): Worker | null {
  if (shouldUseMainThread()) return null;
  if (worker) return worker;
  attachUnloadListeners();
  try {
    worker = new Worker(new URL("./scrub.worker.ts", import.meta.url), { type: "module", name: "persona-sentry-scrub" });
    worker.onmessage = (event: MessageEvent<ScrubWorkerReply>) => receive(event.data);
    worker.onerror = (event) => {
      event.preventDefault?.();
      failWorker();
    };
    worker.onmessageerror = () => failWorker();
    return worker;
  } catch {
    workerFailed = true;
    worker = null;
    return null;
  }
}

/** Prepares an envelope for transport: scrubs recordings/profiles and gzips large payloads in a Worker when active,
 *  or on the main thread for tiny non-scrubbed payloads, hidden/unloading pages, or unsupported environments. */
export async function prepareEnvelope(
  body: string | Uint8Array,
  s: Scrubbers,
  gzipFrom = GZIP_FROM,
): Promise<PreparedEnvelope | null> {
  if (typeof body !== "string") return prepareEnvelopeSync(body, s, gzipFrom);
  const needsScrub = SCRUBBED_ITEMS.test(body);
  // Small, non-scrubbed envelopes (e.g. error/span batches <= gzipFrom) have nothing to scrub or compress.
  if (!needsScrub && body.length <= gzipFrom) return prepareEnvelopeSync(body, s, gzipFrom);
  if (!spawnWorker()) return prepareEnvelopeSync(body, s, gzipFrom);

  const pages: Record<string, string> = {};
  if (needsScrub && typeof location !== "undefined" && location.href) {
    const href = location.href;
    if (!sentPages.has(href)) {
      const page = s.page(href);
      sentPages.set(href, page);
      pages[href] = page;
    }
  }
  const id = nextId++;
  return new Promise<PreparedEnvelope | null>((resolve) => {
    const item: Pending = {
      req: { body, origin: s.origin, base: s.base, gzipFrom, needsScrub },
      scrubbers: s,
      retries: 0,
      resolve,
    };
    pending.set(id, item);
    sendToWorker(id, item, pages);
  });
}

/** Terminates the scrub worker and clears pending state when Sentry stops. */
export function stopScrubWorker(): void {
  const active = worker;
  worker = null;
  active?.terminate();
  detachUnloadListeners();
  sentPages.clear();
  for (const item of pending.values()) item.resolve(null);
  pending.clear();
}

/** Tests: reset worker state, failure flag, and unload flag. */
export function resetScrubWorkerForTests(): void {
  stopScrubWorker();
  workerFailed = false;
  unloading = false;
  nextId = 1;
}
