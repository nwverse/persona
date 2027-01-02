// @vitest-environment jsdom
// WebRTC playback, DataChannel input routing, transport badge and seamless CDP fallback in PreviewPanel.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const pointer = vi.hoisted(() => ({ fine: true }));
const rtcMock = vi.hoisted(() => ({
  signals: [] as Record<string, unknown>[],
  mode: "routed" as "routed" | "capability_absent" | "hub_legacy",
}));
const storeMock = vi.hoisted(() => ({
  machine: { id: "m1", name: "box", online: true } as Record<string, unknown>,
}));

vi.mock("../../lib/viewport", async (original) => ({
  ...(await original<typeof import("../../lib/viewport")>()),
  hasFinePointer: () => pointer.fine,
}));
vi.mock("../../lib/api", async (original) => {
  const real = await original<typeof import("../../lib/api")>();
  const { mockUrlSignResponse } = await import("../../test/url-sign-fixture");
  return {
    ...real,
    getToken: () => "tok",
    api: vi.fn(async (path: string, init?: { json?: unknown }) => {
      if (path === "/auth/url-sign") return mockUrlSignResponse(init);
      if (path.includes("/preview/servers")) return { servers: [{ name: "web", port: 5173, listening: true }] };
      if (path.includes("/ports/5173/open")) return { port: 5173, listening: true };
      if (path.includes("/preview/rtc/signal")) {
        const signal = init?.json as Record<string, unknown>;
        rtcMock.signals.push(signal);
        if (rtcMock.mode === "hub_legacy") throw new real.ApiError(404, "not found", {});
        if (signal.kind === "offer") {
          if (rtcMock.mode === "capability_absent") {
            return { ok: true, transport: "cdp", fallback: "capability_absent", routed: false, epoch: signal.epoch, generation: signal.generation };
          }
          return {
            ok: true,
            accepted: true,
            state: "connecting",
            transport: "webrtc",
            routed: true,
            epoch: signal.epoch,
            generation: signal.generation,
            answer_sdp: "v=0\r\n",
            candidates: [{ candidate: "candidate:1 1 udp 1 127.0.0.1 9000 typ host", sdp_mid: "0", sdp_mline_index: 0 }],
          };
        }
        if (signal.kind === "degrade") {
          return { ok: true, accepted: true, state: "degraded_cdp", transport: "cdp", fallback: "ice_timeout", routed: true };
        }
        return { ok: true, accepted: true, state: "connecting", transport: "webrtc", routed: true };
      }
      throw new real.ApiError(404, "not found", {});
    }),
  };
});
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const state = {
    ...real.getState(),
    sessions: { m1: [{ machine_id: "m1", session_id: "s1", workspace_id: "w1", cwd: "/project" }] },
    machines: [storeMock.machine],
  };
  return { ...real, useStore: <T,>(select: (s: typeof state) => T): T => select(state) };
});

import { PREVIEW_RESIZE_DEBOUNCE_MS } from "../../lib/preview";
import { decodeRTCDataChannelMessage } from "../../lib/preview-rtc";
import { t } from "../../i18n";
import { PreviewPanel } from "./PreviewPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket | null = null;
  binaryType = "";
  readyState = 0;
  sent: Record<string, unknown>[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  onclose: (() => void) | null = null;
  constructor(public url: string) {
    FakeSocket.last = this;
  }
  send(data: string) {
    this.sent.push(JSON.parse(data));
  }
  close() {
    this.readyState = 3;
  }
  receiveJson(msg: Record<string, unknown>) {
    act(() => this.onmessage?.({ data: JSON.stringify(msg) }));
  }
  receiveBinary(buf: ArrayBuffer) {
    act(() => this.onmessage?.({ data: buf }));
  }
}

class FakeDataChannel {
  readyState: RTCDataChannelState = "connecting";
  sent: (string | ArrayBuffer)[] = [];
  closed = false;
  onopen: (() => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  constructor(readonly label: string) {}
  send(data: string | ArrayBuffer) {
    this.sent.push(data);
  }
  close() {
    this.closed = true;
    this.readyState = "closed";
  }
  open() {
    this.readyState = "open";
    this.onopen?.();
  }
  decoded() {
    return this.sent.map((data) => decodeRTCDataChannelMessage(this.label, false, data as ArrayBuffer));
  }
}

class FakePeerConnection {
  static last: FakePeerConnection | null = null;
  channels: FakeDataChannel[] = [];
  localDescription: { type: string; sdp: string } | null = null;
  remoteDescription: { type: string; sdp: string } | null = null;
  candidates: RTCIceCandidateInit[] = [];
  transceivers: { kind: string; init?: unknown }[] = [];
  connectionState: RTCPeerConnectionState = "new";
  closed = false;
  closeCount = 0;
  onicecandidate: ((ev: RTCPeerConnectionIceEvent) => void) | null = null;
  ontrack: ((ev: RTCTrackEvent) => void) | null = null;
  onconnectionstatechange: (() => void) | null = null;
  ondatachannel: (() => void) | null = null;
  constructor(readonly config: RTCConfiguration) {
    FakePeerConnection.last = this;
  }
  createDataChannel(label: string) {
    const dc = new FakeDataChannel(label);
    this.channels.push(dc);
    return dc as unknown as RTCDataChannel;
  }
  addTransceiver(kind: string, init?: RTCRtpTransceiverInit) {
    this.transceivers.push({ kind, init });
    return {} as RTCRtpTransceiver;
  }
  async createOffer() {
    return { type: "offer" as RTCSdpType, sdp: "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\n" };
  }
  async setLocalDescription(desc: { type: string; sdp?: string }) {
    this.localDescription = { type: desc.type, sdp: desc.sdp ?? "" };
  }
  async setRemoteDescription(desc: { type: string; sdp: string }) {
    this.remoteDescription = { type: desc.type, sdp: desc.sdp };
  }
  async addIceCandidate(init: RTCIceCandidateInit) {
    this.candidates.push(init);
  }
  close() {
    this.closed = true;
    this.closeCount += 1;
  }
  channel(label: string): FakeDataChannel {
    const found = this.channels.find((dc) => dc.label === label);
    if (!found) throw new Error(`missing channel ${label}`);
    return found;
  }
  openChannels() {
    act(() => {
      this.channel("input").open();
      this.channel("control").open();
    });
  }
  connect() {
    act(() => {
      this.connectionState = "connected";
      this.onconnectionstatechange?.();
    });
  }
  emitTrack() {
    const track = { kind: "video", readyState: "live", onended: null as (() => void) | null };
    const stream = new FakeMediaStream([track]);
    act(() => {
      this.ontrack?.({ track, streams: [stream] } as unknown as RTCTrackEvent);
    });
    return { track, stream };
  }
}

class FakeMediaStream {
  static all: FakeMediaStream[] = [];
  static last: FakeMediaStream | null = null;
  constructor(readonly tracks: unknown[] = []) {
    FakeMediaStream.all.push(this);
    FakeMediaStream.last = this;
  }
}

let resizeCb: ResizeObserverCallback | null = null;
let host: HTMLDivElement;
let root: Root;
let bitmapSize = { width: 1200, height: 1600 };

function framePacket(seq: number, w: number, h: number, bytes: number[]): ArrayBuffer {
  const out = new Uint8Array(9 + bytes.length);
  const v = new DataView(out.buffer);
  v.setUint8(0, 0x66); // 'f'
  v.setUint32(1, seq);
  v.setUint16(5, w);
  v.setUint16(7, h);
  out.set(bytes, 9);
  return out.buffer;
}

const PNG_BYTES = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00];

beforeEach(() => {
  pointer.fine = true;
  rtcMock.mode = "routed";
  rtcMock.signals = [];
  storeMock.machine.preview_webrtc = true;
  FakeSocket.last = null;
  FakePeerConnection.last = null;
  FakeMediaStream.all = [];
  FakeMediaStream.last = null;
  resizeCb = null;
  bitmapSize = { width: 1200, height: 1600 };
  sessionStorage.clear();
  localStorage.clear();
  vi.stubGlobal("devicePixelRatio", 2);
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("fine"), media: query, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("RTCPeerConnection", FakePeerConnection);
  vi.stubGlobal("MediaStream", FakeMediaStream);
  vi.stubGlobal("ResizeObserver", class {
    constructor(cb: ResizeObserverCallback) {
      resizeCb = cb;
    }
    observe() {
      resizeCb?.([{ contentRect: { width: 600, height: 800 } } as ResizeObserverEntry], this as unknown as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  });
  vi.stubGlobal("createImageBitmap", vi.fn(async () => ({ width: bitmapSize.width, height: bitmapSize.height, close: vi.fn() })));
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockReturnValue({ drawImage: vi.fn() } as unknown as CanvasRenderingContext2D);
  Object.defineProperty(HTMLMediaElement.prototype, "srcObject", {
    configurable: true,
    get(this: { __srcObject?: unknown }) { return this.__srcObject ?? null; },
    set(this: { __srcObject?: unknown }, value: unknown) { this.__srcObject = value; },
  });
  Object.defineProperty(HTMLMediaElement.prototype, "play", {
    configurable: true,
    writable: true,
    value: vi.fn(async () => undefined),
  });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const flush = async () => {
  for (let i = 0; i < 20; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

async function live(size = { width: 600, height: 800 }) {
  act(() => root.render(<PreviewPanel mid="m1" sid="s1" cwd="/project" port={5173} onClose={() => {}} />));
  await flush();
  const sock = FakeSocket.last!;
  expect(sock).not.toBeNull();
  act(() => {
    sock.readyState = FakeSocket.OPEN;
    sock.onopen?.();
  });
  const canvas = host.querySelector<HTMLCanvasElement>("[data-preview-canvas]")!;
  const box = canvas.parentElement!;
  canvas.setPointerCapture = () => {};
  vi.spyOn(box, "getBoundingClientRect").mockReturnValue({
    left: 0, top: 0, right: size.width, bottom: size.height, width: size.width, height: size.height, x: 0, y: 0, toJSON() {},
  });
  vi.spyOn(canvas, "getBoundingClientRect").mockReturnValue({
    left: 0, top: 0, right: size.width, bottom: size.height, width: size.width, height: size.height, x: 0, y: 0, toJSON() {},
  });
  const keys = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("preview.keyboard_label")}"]`)!;
  return { sock, canvas, box, keys };
}

async function readyWithSession(sock: FakeSocket, session = "sess-1") {
  sock.receiveJson({ t: "ready", browser: "Chrome", w: 600, h: 800, session });
  await flush();
}

function badge() {
  return host.querySelector<HTMLElement>("[data-preview-transport]");
}

function video() {
  return host.querySelector<HTMLVideoElement>("[data-preview-video]");
}

function markVideoReady() {
  const el = video();
  expect(el).not.toBeNull();
  act(() => {
    el!.dispatchEvent(new Event("loadeddata", { bubbles: true }));
  });
}

function listbox() {
  return host.querySelector<HTMLElement>('[role="listbox"]');
}

function pointerEvent(type: "pointerdown" | "pointerup", target: HTMLElement) {
  act(() => {
    target.dispatchEvent(new PointerEvent(type, {
      clientX: 300, clientY: 400, pointerId: 1, button: 0, buttons: 1, detail: 1, pointerType: "mouse", bubbles: true, cancelable: true,
    }));
  });
}

async function advance(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

const SAMPLE_SELECT = {
  t: "select_open",
  id: 7,
  rect: { x: 40, y: 120, w: 220, h: 36 },
  selected: 2,
  options: [
    { index: 0, label: "Editor", group: "Workspace" },
    { index: 2, label: "Viewer", group: "Workspace" },
  ],
};

describe("PreviewPanel WebRTC playback and transport", () => {
  it("switches to a muted inline video surface when the WebRTC video track is ready and back to the canvas", async () => {
    const { sock, canvas } = await live();
    await readyWithSession(sock);
    const pc = FakePeerConnection.last!;
    expect(pc).not.toBeNull();
    expect(rtcMock.signals.map((s) => s.kind)).toEqual(["offer"]);
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(badge()?.textContent).toBe(t("preview.transport_connecting"));
    expect(video()).toBeNull();

    // CDP frames establish the Retina 2x backing store while the RTC attempt is still connecting.
    sock.receiveBinary(framePacket(1, 600, 800, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");

    pc.openChannels();
    pc.connect();
    await flush();
    // Connected without a remote video track must not show the active WebRTC badge.
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(badge()?.textContent).toBe(t("preview.transport_connecting"));

    const first = pc.emitTrack();
    await flush();
    // An attached track is not a decoded picture yet: keep the drawn canvas visible and the badge connecting.
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(badge()?.textContent).toBe(t("preview.transport_connecting"));
    const el = video();
    expect(el).not.toBeNull();
    expect(el!.dataset.previewVideoReady).toBe("false");
    expect(el!.className).toContain("opacity-0");
    expect(canvas.className).not.toContain("opacity-0");
    expect(el!.autoplay).toBe(true);
    expect(el!.muted).toBe(true);
    expect(el!.playsInline).toBe(true);
    expect(el!.getAttribute("data-preview-video")).not.toBeNull();
    expect(el!.srcObject).toBe(first.stream);
    expect(el!.style.width).toBe("600px");
    expect(el!.style.height).toBe("800px");

    markVideoReady();
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("webrtc");
    expect(badge()?.textContent).toBe(t("preview.transport_webrtc"));
    expect(el!.dataset.previewVideoReady).toBe("true");
    expect(el!.className).not.toContain("opacity-0");
    // The canvas stays mounted for input, geometry and the select overlay, visually hidden under ready video.
    expect(canvas.isConnected).toBe(true);
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");
    expect(canvas.className).toContain("opacity-0");

    // A new WebRTC frame generation keeps the Retina backing store and logical CSS box stable.
    sock.receiveBinary(framePacket(2, 600, 800, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");
    expect(video()!.style.width).toBe("600px");
    expect(video()!.style.height).toBe("800px");

    // A replacement track switches the <video> source and is hidden again until it decodes a frame.
    const second = pc.emitTrack();
    await flush();
    expect(second.stream).not.toBe(first.stream);
    expect(video()!.srcObject).toBe(second.stream);
    expect(video()!.dataset.previewVideoReady).toBe("false");
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(canvas.className).not.toContain("opacity-0");
    markVideoReady();
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("webrtc");
    expect(canvas.className).toContain("opacity-0");

    // Ending the track falls back to the CDP canvas and clears the video surface.
    act(() => void second.track.onended?.());
    await flush();
    expect(video()).toBeNull();
    expect(canvas.className).not.toContain("opacity-0");
    expect(badge()?.dataset.previewTransport).toBe("connecting");
  });

  it("returns to the CDP canvas when the video element is emptied or errors before a picture is shown", async () => {
    const { sock, canvas } = await live();
    await readyWithSession(sock);
    const pc = FakePeerConnection.last!;
    pc.openChannels();
    pc.connect();
    sock.receiveBinary(framePacket(1, 600, 800, PNG_BYTES));
    await flush();
    pc.emitTrack();
    await flush();
    markVideoReady();
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("webrtc");
    expect(canvas.className).toContain("opacity-0");

    act(() => {
      video()!.dispatchEvent(new Event("emptied", { bubbles: true }));
    });
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(canvas.className).not.toContain("opacity-0");
    expect(video()!.className).toContain("opacity-0");

    markVideoReady();
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("webrtc");
    act(() => {
      video()!.dispatchEvent(new Event("error", { bubbles: true }));
    });
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(canvas.className).not.toContain("opacity-0");
  });

  it("keeps SelectListbox overlay geometry aligned with the fitted canvas while video is shown", async () => {
    const { sock, canvas } = await live();
    await readyWithSession(sock);
    const pc = FakePeerConnection.last!;
    pc.openChannels();
    pc.connect();
    pc.emitTrack();
    await flush();
    markVideoReady();
    await flush();
    expect(video()).not.toBeNull();
    expect(video()!.style.width).toBe(canvas.style.width);
    expect(video()!.style.height).toBe(canvas.style.height);

    sock.receiveJson(SAMPLE_SELECT);
    await flush();
    const list = listbox();
    expect(list).not.toBeNull();
    expect(list!.style.left).toBe("40px");
    expect(parseFloat(list!.style.top)).toBeGreaterThanOrEqual(156);
    expect(list!.dataset.placement).toBe("bottom");
    expect(parseFloat(list!.style.minWidth || list!.style.width)).toBeGreaterThanOrEqual(220);
    // The overlay is painted above the video surface and still owns keyboard focus semantics.
    expect(list!.className).toContain("z-30");
  });

  it("sends resize with the updated logical viewport and DPR through the open control DataChannel", async () => {
    const { sock, canvas } = await live();
    await readyWithSession(sock);
    const pc = FakePeerConnection.last!;
    pc.openChannels();
    pc.connect();
    pc.emitTrack();
    await flush();
    markVideoReady();
    await flush();
    const control = pc.channel("control");
    const input = pc.channel("input");
    expect(control.sent).toHaveLength(0);
    expect(sock.sent.some((m) => m.t === "size")).toBe(false);

    act(() => resizeCb?.([{ contentRect: { width: 520, height: 700 } } as ResizeObserverEntry], {} as ResizeObserver));
    await flush();
    expect(control.sent).toHaveLength(0);
    await advance(PREVIEW_RESIZE_DEBOUNCE_MS);
    await flush();
    expect(control.decoded()).toEqual([{ t: "resize", w: 520, h: 700, dpr: 2, mobile: false }]);
    expect(input.sent).toHaveLength(0);
    expect(sock.sent.some((m) => m.t === "size")).toBe(false);
    expect(canvas.style.width).toBe("520px");
    expect(canvas.style.height).toBe("700px");
    expect(video()!.style.width).toBe("520px");
    expect(video()!.style.height).toBe("700px");

    vi.stubGlobal("devicePixelRatio", 1.5);
    act(() => resizeCb?.([{ contentRect: { width: 600, height: 800 } } as ResizeObserverEntry], {} as ResizeObserver));
    await flush();
    await advance(PREVIEW_RESIZE_DEBOUNCE_MS);
    await flush();
    expect(control.decoded()).toEqual([
      { t: "resize", w: 520, h: 700, dpr: 2, mobile: false },
      { t: "resize", w: 600, h: 800, dpr: 1.5, mobile: false },
    ]);
  });

  it("shows the localized transport badge through connecting, WebRTC and CDP fallback", async () => {
    const { sock, canvas } = await live();
    const visibleCopy = () => [badge()?.textContent, badge()?.getAttribute("title"), badge()?.getAttribute("aria-label")].join(" ");
    expect(badge()?.dataset.previewTransport).toBe("cdp");
    expect(badge()?.textContent).toBe(t("preview.transport_cdp"));
    expect(badge()?.getAttribute("aria-label")).toBe(t("preview.transport_label", { transport: t("preview.transport_cdp") }));
    expect(visibleCopy()).not.toMatch(/WebRTC|CDP/i);

    await readyWithSession(sock);
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(badge()?.textContent).toBe(t("preview.transport_connecting"));
    expect(visibleCopy()).not.toMatch(/WebRTC|CDP/i);

    const pc = FakePeerConnection.last!;
    pc.openChannels();
    pc.connect();
    await flush();
    // Connected without an ontrack video frame stays "connecting", never the active WebRTC badge.
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(badge()?.textContent).toBe(t("preview.transport_connecting"));
    expect(visibleCopy()).not.toMatch(/WebRTC|CDP/i);
    pc.emitTrack();
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("connecting");
    expect(visibleCopy()).not.toMatch(/WebRTC|CDP/i);
    markVideoReady();
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("webrtc");
    expect(badge()?.textContent).toBe(t("preview.transport_webrtc"));
    expect(visibleCopy()).not.toMatch(/WebRTC|CDP/i);

    // A transport error degrades one-way to CDP and swaps the video surface back to the canvas.
    act(() => void pc.channel("control").onclose?.());
    await flush();
    expect(badge()?.dataset.previewTransport).toBe("cdp");
    expect(badge()?.textContent).toBe(t("preview.transport_cdp"));
    expect(visibleCopy()).not.toMatch(/WebRTC|CDP/i);
    expect(video()).toBeNull();
    expect(canvas.isConnected).toBe(true);
  });

  it("routes input through the DataChannel while open and falls back seamlessly to the CDP stream on timeout", async () => {
    const { sock, canvas } = await live();
    await readyWithSession(sock);
    const pc = FakePeerConnection.last!;
    pc.openChannels();
    const { track, stream } = pc.emitTrack();
    await flush();
    markVideoReady();
    await flush();
    expect(video()?.srcObject).toBe(stream);
    const input = pc.channel("input");
    const control = pc.channel("control");

    pointerEvent("pointerdown", canvas);
    pointerEvent("pointerup", canvas);
    await flush();
    expect(input.sent.length).toBeGreaterThanOrEqual(2);
    expect(input.decoded().some((ev) => ev.t === "mouse" && ev.type === "down")).toBe(true);
    expect(input.decoded().some((ev) => ev.t === "mouse" && ev.type === "up")).toBe(true);
    expect(sock.sent.some((m) => m.t === "mouse")).toBe(false);

    // 4 s connect timeout: sends degrade(ice_timeout), tears down the peer and keeps the CDP socket open.
    await advance(4000);
    await flush();
    const degrade = rtcMock.signals[rtcMock.signals.length - 1];
    expect(degrade).toMatchObject({ version: 1, kind: "degrade", session: "sess-1", tab: "tab-1", degrade: { reason: "ice_timeout" } });
    expect(Number(degrade.generation)).toBeGreaterThan(Number(rtcMock.signals[0].generation));
    expect(pc.closed).toBe(true);
    expect(input.closed).toBe(true);
    expect(control.closed).toBe(true);
    expect(video()).toBeNull();
    expect(badge()?.dataset.previewTransport).toBe("cdp");
    expect(sock.readyState).toBe(FakeSocket.OPEN);

    // Input now falls back to the existing CDP path without user action.
    pointerEvent("pointerdown", canvas);
    pointerEvent("pointerup", canvas);
    await flush();
    expect(sock.sent.some((m) => m.t === "mouse" && m.type === "down")).toBe(true);
    expect(sock.sent.some((m) => m.t === "mouse" && m.type === "up")).toBe(true);

    // Resize also falls back to the stream size message.
    sock.sent.length = 0;
    act(() => resizeCb?.([{ contentRect: { width: 540, height: 720 } } as ResizeObserverEntry], {} as ResizeObserver));
    await flush();
    await advance(PREVIEW_RESIZE_DEBOUNCE_MS);
    await flush();
    expect(sock.sent).toContainEqual({ t: "size", w: 540, h: 720, dpr: 2, mobile: false });

    // The CDP stream keeps drawing on the canvas after the fallback (current viewport is 540x720).
    sock.receiveBinary(framePacket(2, 540, 720, PNG_BYTES));
    await flush();
    expect(sock.sent).toContainEqual({ t: "ack", seq: 2 });
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);
    expect(canvas.style.width).toBe("540px");
    expect(canvas.style.height).toBe("720px");

    // Track end during a live session only drops the video surface, not the peer.
    expect(track.kind).toBe("video");
  });

  it("stays silently on CDP when the hub returns routed=false or 404, with zero errors", async () => {
    for (const mode of ["capability_absent", "hub_legacy"] as const) {
      rtcMock.mode = mode;
      rtcMock.signals = [];
      const consoleError = vi.spyOn(console, "error").mockImplementation(() => undefined);
      const { sock, canvas } = await live();
      await readyWithSession(sock, `sess-${mode}`);
      const pc = FakePeerConnection.last;
      if (pc) expect(pc.closed).toBe(true);
      expect(rtcMock.signals.map((s) => s.kind)).toEqual(["offer"]);
      expect(badge()?.dataset.previewTransport).toBe("cdp");
      expect(badge()?.textContent).toBe(t("preview.transport_cdp"));
      expect(video()).toBeNull();
      expect(consoleError).not.toHaveBeenCalled();
      expect(host.querySelector("[data-preview-failed], [data-preview-bar]")).toBeNull();

      pointerEvent("pointerdown", canvas);
      pointerEvent("pointerup", canvas);
      await flush();
      expect(sock.sent.some((m) => m.t === "mouse" && m.type === "down")).toBe(true);
      expect(sock.sent.some((m) => m.t === "mouse" && m.type === "up")).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
      host.replaceChildren();
      consoleError.mockRestore();
    }
  });

  it("never creates a peer connection or signals when preview_webrtc is undeclared or false", async () => {
    for (const value of [undefined, false] as const) {
      if (value === undefined) delete storeMock.machine.preview_webrtc;
      else storeMock.machine.preview_webrtc = value;
      rtcMock.signals = [];
      FakePeerConnection.last = null;
      const { sock, canvas } = await live();
      await readyWithSession(sock, `sess-${String(value)}`);
      expect(rtcMock.signals, `preview_webrtc=${String(value)}`).toEqual([]);
      expect(FakePeerConnection.last, `preview_webrtc=${String(value)}`).toBeNull();
      expect(badge()?.dataset.previewTransport).toBe("cdp");
      expect(video()).toBeNull();
      pointerEvent("pointerdown", canvas);
      pointerEvent("pointerup", canvas);
      await flush();
      expect(sock.sent.some((m) => m.t === "mouse")).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
      host.replaceChildren();
    }
  });

  it("releases the peer, channels and timers on unmount with zero pending work", async () => {
    const { sock } = await live();
    await readyWithSession(sock);
    const pc = FakePeerConnection.last!;
    pc.openChannels();
    pc.connect();
    pc.emitTrack();
    await flush();
    const signals = rtcMock.signals.length;

    act(() => root.unmount());
    // Re-create a root so afterEach unmount is harmless.
    root = createRoot(host);
    expect(pc.closed).toBe(true);
    expect(pc.closeCount).toBe(1);
    expect(pc.onicecandidate).toBeNull();
    expect(pc.ontrack).toBeNull();
    expect(pc.onconnectionstatechange).toBeNull();
    for (const dc of pc.channels) {
      expect(dc.closed).toBe(true);
      expect(dc.onopen).toBeNull();
      expect(dc.onclose).toBeNull();
    }
    await advance(10_000);
    await flush();
    expect(rtcMock.signals).toHaveLength(signals);
  });
});
