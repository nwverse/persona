// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { pathPattern, scrubText } from "../error-reports";
import type { Scrubbers } from "./scrub";
import type { ScrubWorkerReply, ScrubWorkerRequest } from "./scrub.worker";
import { GZIP_FROM, prepareEnvelope, prepareEnvelopeSync, resetScrubWorkerForTests, stopScrubWorker } from "./scrub-worker";

const scrubbers: Scrubbers = {
  pathPattern,
  scrubText,
  page: (url) => (url.includes("/sessions/") ? "session.chat" : "assistant"),
  control: () => "",
  origin: "https://hub.example.com",
  base: "",
};

const bigBody = () => JSON.stringify({ dsn: "https://hub.example.com/1" }) + "\n"
  + JSON.stringify({ type: "event" }) + "\n"
  + JSON.stringify({ message: "x".repeat(GZIP_FROM + 1024) });

const recordingEnvelope = (url = "https://hub.example.com/sessions/abc123") => {
  const payload = JSON.stringify({ segment_id: 0 }) + "\n" + JSON.stringify([{ type: 4, data: { href: url, width: 800, height: 600 } }]);
  const len = new TextEncoder().encode(payload).length;
  return `{"event_id":"e1"}\n{"type":"replay_event"}\n{"replay_id":"r1"}\n{"type":"replay_recording","length":${len}}\n${payload}\n`;
};

class FakeWorker {
  static instances: FakeWorker[] = [];
  static handler: ((w: FakeWorker, req: ScrubWorkerRequest) => void) | null = null;
  static throwOnConstruct = false;

  onmessage: ((ev: MessageEvent<ScrubWorkerReply>) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  posted: ScrubWorkerRequest[] = [];
  terminated = false;

  constructor() {
    if (FakeWorker.throwOnConstruct) throw new Error("worker blocked");
    FakeWorker.instances.push(this);
  }

  postMessage(msg: ScrubWorkerRequest) {
    this.posted.push(msg);
    FakeWorker.handler?.(this, msg);
  }

  reply(msg: ScrubWorkerReply) {
    this.onmessage?.({ data: msg } as MessageEvent<ScrubWorkerReply>);
  }

  crash() {
    this.onerror?.(new Event("error"));
  }

  terminate() {
    this.terminated = true;
  }
}

const origWorker = globalThis.Worker;
const origVisibility = Object.getOwnPropertyDescriptor(document, "visibilityState");

beforeEach(() => {
  FakeWorker.instances = [];
  FakeWorker.handler = null;
  FakeWorker.throwOnConstruct = false;
  resetScrubWorkerForTests();
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
});

afterEach(() => {
  resetScrubWorkerForTests();
  if (origWorker === undefined) delete (globalThis as { Worker?: typeof Worker }).Worker;
  else globalThis.Worker = origWorker;
  if (origVisibility) Object.defineProperty(document, "visibilityState", origVisibility);
  else delete (document as { visibilityState?: DocumentVisibilityState }).visibilityState;
  vi.restoreAllMocks();
});

describe("sentry scrub-worker", () => {
  it("offloads scrubbed recording envelopes to Worker and resolves need-pages requests", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    const seenUrls: string[] = [];
    const s: Scrubbers = {
      ...scrubbers,
      page: (url) => { seenUrls.push(url); return "session.chat"; },
    };
    let step = 0;
    FakeWorker.handler = (w, req) => {
      if (step === 0) {
        step = 1;
        w.reply({ kind: "need-pages", id: req.id, urls: ["https://hub.example.com/sessions/abc123"] });
      } else {
        expect(req.pages["https://hub.example.com/sessions/abc123"]).toBe("session.chat");
        const buf = new TextEncoder().encode("scrubbed-ok").buffer;
        w.reply({ kind: "done", id: req.id, body: buf, gzip: true });
      }
    };

    const res = await prepareEnvelope(recordingEnvelope(), s);
    expect(FakeWorker.instances).toHaveLength(1);
    expect(seenUrls).toContain("https://hub.example.com/sessions/abc123");
    expect(res?.size).toBe(11);
    expect(res?.gzip).toBe(true);
    expect((res?.body as ArrayBuffer).byteLength).toBe(11);

    stopScrubWorker();
    expect(FakeWorker.instances[0].terminated).toBe(true);
  });

  it("bypasses Worker for small non-scrubbed envelopes and binary envelopes", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    const small = JSON.stringify({}) + "\n" + JSON.stringify({ type: "event" }) + "\n" + JSON.stringify({ ok: true });
    const res = await prepareEnvelope(small, scrubbers);
    expect(FakeWorker.instances).toHaveLength(0);
    expect(res?.gzip).toBe(false);
    expect(res?.size).toBe(new TextEncoder().encode(small).length);

    // Binary envelope containing replay_recording is dropped (null) without spawning worker
    const binaryRecording = new TextEncoder().encode(recordingEnvelope());
    expect(await prepareEnvelope(binaryRecording, scrubbers)).toBeNull();
    expect(FakeWorker.instances).toHaveLength(0);
  });

  it("falls back to main thread when Worker is unavailable or errors mid-flight", async () => {
    delete (globalThis as { Worker?: typeof Worker }).Worker;
    const noWorkerRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(noWorkerRes).not.toBeNull();
    expect(noWorkerRes!.size).toBeGreaterThan(0);

    // Mid-flight worker error falls back cleanly without dropping the envelope
    resetScrubWorkerForTests();
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    FakeWorker.handler = (w) => { queueMicrotask(() => w.crash()); };
    const crashedRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);
    expect(FakeWorker.instances[0].terminated).toBe(true);
    expect(crashedRes).not.toBeNull();
    expect(crashedRes!.size).toBeGreaterThan(0);
  });

  it("falls back synchronously when document is hidden or pagehide/beforeunload fires so zero events are lost", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    const hiddenRes = await prepareEnvelope(bigBody(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(0);
    expect(hiddenRes).not.toBeNull();

    // Visible again, then pagehide triggers unloading guard
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
    // First spawn worker while visible
    FakeWorker.handler = (w, req) => {
      w.reply({ kind: "done", id: req.id, body: new TextEncoder().encode("ok").buffer, gzip: false });
    };
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);

    // Fire pagehide: subsequent prepareEnvelope must stay on main thread (not posted to worker)
    window.dispatchEvent(new Event("pagehide"));
    const postedBefore = FakeWorker.instances[0].posted.length;
    const unloadRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances[0].posted.length).toBe(postedBefore);
    expect(unloadRes).not.toBeNull();

    // pageshow restores Worker usage
    window.dispatchEvent(new Event("pageshow"));
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances[0].posted.length).toBe(postedBefore + 1);

    // Direct prepareEnvelopeSync matches expectations
    const syncRes = await prepareEnvelopeSync(recordingEnvelope(), scrubbers);
    expect(syncRes).not.toBeNull();
  });
});
