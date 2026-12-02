// A meeting recorded in this browser (docs/web/web.md "Meetings"): created by a hub-mode upload from a computer, its
// sound sent as 100 ms PCM16 frames once the hub is ready (from where the hub says), the hub's captions and sentences
// shown, a reconnect sending again what the hub lacks, and the end told on the socket and in a complete upload. A hub
// that would not transcribe it fails the start.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MeetingAudio } from "./recorder-audio";

type Sock = { binaryType: string; readyState: number; onopen: ((e: unknown) => void) | null; onmessage: ((e: { data: unknown }) => void) | null; onclose: ((e: unknown) => void) | null; sent: (string | ArrayBuffer)[]; url: string; send(d: string | ArrayBuffer): void; close(): void };

function harness(transcription = "hub") {
  const sockets: Sock[] = [];
  const uploads: Record<string, unknown>[] = [];
  const timers: { f: () => void; ms: number }[] = [];
  let frame: ((pcm: Int16Array, level: number) => void) | null = null;
  const audio: MeetingAudio = { shared: false, start: async (f) => void (frame = f), pause: vi.fn(), onShareEnded: () => {}, close: vi.fn() };
  const deps = {
    openAudio: vi.fn(async () => audio),
    socketURL: (id: string) => `ws://hub.example/api/v1/recordings/${id}/audio`,
    openSocket: (url: string) => {
      const s: Sock = { binaryType: "", readyState: 1, onopen: null, onmessage: null, onclose: null, sent: [], url, send: (d) => void s.sent.push(d), close: () => {} };
      sockets.push(s);
      return s;
    },
    upload: vi.fn(async (_id: string, body: Record<string, unknown>) => {
      uploads.push(body);
      return { transcription };
    }),
    now: () => 1_764_000_000_000,
    uuid: () => "0d3c2b1a-0000-4000-8000-000000000001",
    setTimer: (f: () => void, ms: number) => timers.push({ f, ms }),
    clearTimer: () => {},
  };
  const speak = (seconds: number) => frame?.(new Int16Array(16_000 * seconds), 0.4);
  const say = (s: Sock, m: Record<string, unknown>) => s.onmessage?.({ data: JSON.stringify(m) });
  return { deps, sockets, uploads, timers, audio, speak, say };
}

beforeEach(() => vi.resetModules());
afterEach(() => vi.unstubAllGlobals());

describe("a meeting recorded in this browser", () => {
  it("is created as a computer's hub-mode meeting and sends its sound once the hub is ready", async () => {
    const h = harness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "产品周会");
    expect(h.deps.openAudio).toHaveBeenCalledWith("mic");
    expect(h.uploads[0]).toMatchObject({ device: "computer", kind: "meeting", transcription: "hub", title: "产品周会", complete: false, segments: [] });
    expect(r.recording()?.phase).toBe("recording");
    const s = h.sockets[0];
    expect(s.url).toContain("/api/v1/recordings/0d3c2b1a-0000-4000-8000-000000000001/audio");
    s.onopen?.({});
    expect(JSON.parse(s.sent[0] as string)).toMatchObject({ type: "start", at: 0 });
    h.speak(0.25); // before ready: held, not sent
    expect(s.sent.filter((d) => typeof d !== "string")).toHaveLength(0);
    h.say(s, { type: "ready", from: 0, gaps: [], next: 0 });
    const frames = s.sent.filter((d) => typeof d !== "string") as ArrayBuffer[];
    expect(frames).toHaveLength(2);
    expect(frames[0].byteLength).toBe(3200); // 100 ms of 16 kHz PCM16
    h.speak(0.1);
    expect(s.sent.filter((d) => typeof d !== "string")).toHaveLength(3);
    expect(r.recording()?.seconds).toBeCloseTo(0.3);
  });

  it("keeps the level out of the state and tells the page once a frame is whole, not every block it hears", async () => {
    const h = harness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "");
    let told = 0;
    r.subscribeRecording(() => told++);
    h.speak(0.05); // half a frame
    expect(r.meterLevel.current).toBe(0.4);
    expect(told).toBe(0);
    h.speak(0.05);
    expect(told).toBe(1);
    expect(r.recording()?.seconds).toBeCloseTo(0.1);
    r.pauseRecording(true);
    expect(r.meterLevel.current).toBe(0);
  });

  it("shows the hub's captions as they settle and its sentences in their place", async () => {
    const h = harness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "");
    const s = h.sockets[0];
    h.say(s, { type: "ready", from: 0, gaps: [], next: 0 });
    h.say(s, { type: "interim", start: 1, text: "导出功能" });
    expect(r.recording()?.interim?.text).toBe("导出功能");
    h.say(s, { type: "interim", start: 5, text: "文档要不要" });
    expect(r.recording()?.lines.map((l) => l.text)).toEqual(["导出功能"]);
    h.say(s, { type: "line", n: 0, start: 1, end: 4, text: "导出功能这周先上线。" });
    h.say(s, { type: "line", n: 0, start: 1, end: 4, text: "导出功能这周先上线。" });
    expect(r.recording()?.lines.map((l) => l.text)).toEqual(["导出功能这周先上线。"]);
    h.say(s, { type: "problem", code: "upstream_busy" });
    expect(r.recording()?.problem).toBe("upstream_busy");
    h.say(s, { type: "problem", code: null });
    expect(r.recording()?.problem).toBeNull();
  });

  it("reconnects and sends again from where the hub says it lacks the sound", async () => {
    const h = harness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "");
    const first = h.sockets[0];
    h.say(first, { type: "ready", from: 0, gaps: [], next: 0 });
    h.speak(1);
    first.onclose?.({});
    expect(r.recording()?.link).toBe("down");
    const retry = h.timers.find((t) => t.ms === 1_000)!;
    retry.f();
    const second = h.sockets[1];
    second.onopen?.({});
    h.say(second, { type: "ready", from: 0.5, gaps: [], next: 0 });
    expect(second.sent.filter((d) => typeof d !== "string")).toHaveLength(5); // 0.5 s → 1.0 s
    expect(r.recording()?.link).toBe("live");
  });

  it("after a link down past the minute kept, seeks to the oldest sound held before sending it", async () => {
    const h = harness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "");
    const first = h.sockets[0];
    h.say(first, { type: "ready", from: 0, gaps: [], next: 0 });
    h.speak(1);
    first.onclose?.({});
    h.speak(70); // 71 s in all; the last 60 are kept, from 11.0
    h.timers.find((t) => t.ms === 1_000)!.f();
    const second = h.sockets[1];
    second.onopen?.({});
    h.say(second, { type: "ready", from: 1, gaps: [], next: 0 });
    const after = second.sent.slice(1);
    expect(JSON.parse(after[0] as string)).toEqual({ type: "seek", at: 11 });
    expect(after.slice(1).filter((d) => typeof d !== "string")).toHaveLength(600);
  });

  it("sends from the hub's own sample when it already has part of a frame", async () => {
    const h = harness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "");
    const s = h.sockets[0];
    s.onopen?.({});
    h.speak(0.3);
    h.say(s, { type: "ready", from: 0.15, gaps: [], next: 0 });
    const frames = s.sent.filter((d) => typeof d !== "string") as ArrayBuffer[];
    expect(frames.map((f) => f.byteLength)).toEqual([1600, 3200]); // 0.15 → 0.2, then 0.2 → 0.3
    expect(s.sent.some((d) => typeof d === "string" && d.includes("seek"))).toBe(false);
  });

  it("ends: the socket's end at the recording's second, then a complete upload", async () => {
    const h = harness();
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "");
    const s = h.sockets[0];
    h.say(s, { type: "ready", from: 0, gaps: [], next: 0 });
    h.speak(2);
    r.bookmark();
    await r.stopRecording();
    expect(JSON.parse(s.sent.at(-1) as string)).toEqual({ type: "end", at: 2 });
    expect(h.uploads.at(-1)).toMatchObject({ complete: true, duration: 2, bookmarks: [{ at: 2, label: "" }] });
    expect(h.audio.close).toHaveBeenCalled();
    expect(r.recording()?.phase).toBe("ended");
  });

  it("fails the start where the hub would not transcribe it, and closes the microphone", async () => {
    const h = harness("device");
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("mic", "");
    expect(r.recording()).toMatchObject({ phase: "failed", error: "not_hub" });
    expect(h.audio.close).toHaveBeenCalled();
    expect(h.sockets).toHaveLength(0);
  });

  it("says why when the browser would not give the microphone", async () => {
    const h = harness();
    h.deps.openAudio.mockRejectedValueOnce(Object.assign(new Error("denied"), { name: "NotAllowedError" }));
    const r = await import("./recorder");
    r.setRecorderDeps(h.deps);
    await r.startRecording("tab", "");
    expect(r.recording()).toMatchObject({ phase: "failed", error: "not_allowed" });
  });
});
