// @vitest-environment jsdom
// Remote browser stream canvas stability, resize debounce and input coordinate mapping (docs/web/preview.md).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const pointer = vi.hoisted(() => ({ fine: true }));
vi.mock("../../lib/viewport", async (original) => ({ ...(await original<typeof import("../../lib/viewport")>()), hasFinePointer: () => pointer.fine }));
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
      throw new real.ApiError(404, "not found", {});
    }),
  };
});
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const state = {
    ...real.getState(),
    sessions: { m1: [{ machine_id: "m1", session_id: "s1", workspace_id: "w1", cwd: "/project" }] },
    machines: [{ id: "m1", name: "box", online: true }],
  };
  return { ...real, useStore: <T,>(select: (s: typeof state) => T): T => select(state) };
});

import { PREVIEW_RESIZE_DEBOUNCE_MS } from "../../lib/preview";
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
  close() {}
  receiveJson(msg: Record<string, unknown>) {
    act(() => this.onmessage?.({ data: JSON.stringify(msg) }));
  }
  receiveBinary(buf: ArrayBuffer) {
    act(() => this.onmessage?.({ data: buf }));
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
const JPEG_BYTES = [0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10];

beforeEach(() => {
  pointer.fine = true;
  FakeSocket.last = null;
  resizeCb = null;
  bitmapSize = { width: 1200, height: 1600 };
  sessionStorage.clear();
  localStorage.clear();
  vi.stubGlobal("devicePixelRatio", 2);
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("fine"), media: query, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("WebSocket", FakeSocket);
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
  for (let i = 0; i < 8; i++) await act(async () => await Promise.resolve());
};

const tick = async (ms: number) => {
  await act(async () => void vi.advanceTimersByTime(ms));
  await flush();
};

async function live() {
  act(() => root.render(<PreviewPanel mid="m1" sid="s1" cwd="/project" port={5173} onClose={() => {}} />));
  await flush();
  const sock = FakeSocket.last!;
  expect(sock).not.toBeNull();
  act(() => {
    sock.readyState = FakeSocket.OPEN;
    sock.onopen?.();
  });
  await flush();
  const canvas = host.querySelector<HTMLCanvasElement>("[data-preview-canvas]")!;
  canvas.setPointerCapture = () => {};
  return { sock, canvas };
}

function resizeTo(width: number, height: number) {
  act(() => resizeCb?.([{ contentRect: { width, height } } as ResizeObserverEntry], {} as ResizeObserver));
}

describe("PreviewPanel stream canvas stability", () => {
  it("keeps the canvas CSS box on the requested viewport when frames or backing sizes change", async () => {
    const { sock, canvas } = await live();
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");

    sock.receiveBinary(framePacket(1, 600, 800, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");

    // A one-pixel backing difference (fractional DPR rounding) must not move the CSS layout box.
    bitmapSize = { width: 1201, height: 1600 };
    sock.receiveBinary(framePacket(2, 600, 800, JPEG_BYTES));
    await flush();
    expect(canvas.width).toBe(1201);
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");

    // A physical-pixel frame header from a pre-change node (1200x1600 at dpr 2) is accepted and normalized to the
    // requested logical 600x800 viewport, so an older node is not stuck on Connecting.
    bitmapSize = { width: 1200, height: 1600 };
    sock.receiveBinary(framePacket(3, 1200, 1600, JPEG_BYTES));
    await flush();
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");
    expect(sock.sent).toContainEqual({ t: "ack", seq: 3 });

    // Phone mode fits 390x844 into the same panel and stays stable across frame/backing changes.
    const phoneBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("preview.size_desktop")}"]`)!;
    act(() => phoneBtn.click());
    await flush();
    expect(canvas.style.width).toBe("369px");
    expect(canvas.style.height).toBe("800px");

    bitmapSize = { width: 780, height: 1688 };
    sock.receiveBinary(framePacket(4, 390, 844, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(780);
    expect(canvas.height).toBe(1688);
    expect(canvas.style.width).toBe("369px");
    expect(canvas.style.height).toBe("800px");

    // A stale desktop frame arriving after the phone switch is discarded.
    bitmapSize = { width: 1200, height: 1600 };
    sock.receiveBinary(framePacket(5, 600, 800, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(780);
    expect(sock.sent).toContainEqual({ t: "ack", seq: 5 });
  });
});

describe("PreviewPanel stream resize debounce and stale frames", () => {
  it("sends the initial connect size immediately and debounces panel resizes", async () => {
    const { sock, canvas } = await live();
    const initial = new URL(sock.url);
    expect(initial.searchParams.get("w")).toBe("600");
    expect(initial.searchParams.get("h")).toBe("800");
    expect(initial.searchParams.get("dpr")).toBe("2");
    expect(sock.sent.filter((m) => m.t === "size")).toHaveLength(0);

    resizeTo(500, 700);
    await flush();
    expect(canvas.style.width).toBe("500px");
    expect(canvas.style.height).toBe("700px");
    await tick(PREVIEW_RESIZE_DEBOUNCE_MS - 1);
    expect(sock.sent.filter((m) => m.t === "size")).toHaveLength(0);
    await tick(2);
    expect(sock.sent.filter((m) => m.t === "size")).toEqual([{ t: "size", w: 500, h: 700, dpr: 2, mobile: false }]);

    // Rapid resizes collapse into one message with the final size.
    sock.sent.length = 0;
    resizeTo(520, 700);
    await tick(50);
    resizeTo(540, 720);
    await tick(50);
    resizeTo(560, 740);
    await tick(PREVIEW_RESIZE_DEBOUNCE_MS - 1);
    expect(sock.sent.filter((m) => m.t === "size")).toHaveLength(0);
    await tick(2);
    expect(sock.sent.filter((m) => m.t === "size")).toEqual([{ t: "size", w: 560, h: 740, dpr: 2, mobile: false }]);
  });

  it("discards stale frames from the previous viewport after a resize", async () => {
    const { sock, canvas } = await live();
    sock.receiveBinary(framePacket(1, 600, 800, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);

    resizeTo(500, 700);
    await flush();
    expect(canvas.style.width).toBe("500px");
    expect(canvas.style.height).toBe("700px");

    // The old viewport's logical frame and its legacy physical-pixel header both arrive before the node applies the
    // new size: acked, not drawn.
    bitmapSize = { width: 1200, height: 1600 };
    sock.receiveBinary(framePacket(2, 600, 800, JPEG_BYTES));
    await flush();
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);
    expect(sock.sent).toContainEqual({ t: "ack", seq: 2 });
    sock.receiveBinary(framePacket(3, 1200, 1600, JPEG_BYTES));
    await flush();
    expect(sock.sent).toContainEqual({ t: "ack", seq: 3 });

    // The new viewport's frame is drawn and updates the backing store.
    bitmapSize = { width: 1000, height: 1400 };
    sock.receiveBinary(framePacket(4, 500, 700, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(1000);
    expect(canvas.height).toBe(1400);
    expect(canvas.style.width).toBe("500px");
    expect(canvas.style.height).toBe("700px");
  });
});

describe("PreviewPanel stream input mapping", () => {
  it("maps pointer coordinates exactly on the stable desktop and phone canvas boxes", async () => {
    const { sock, canvas } = await live();
    const rect = { left: 10, top: 20, right: 610, bottom: 820, width: 600, height: 800, x: 10, y: 20, toJSON() {} };
    vi.spyOn(canvas, "getBoundingClientRect").mockReturnValue(rect);
    sock.receiveBinary(framePacket(1, 600, 800, PNG_BYTES));
    await flush();

    sock.sent.length = 0;
    act(() => void canvas.dispatchEvent(new PointerEvent("pointerdown", {
      clientX: 310, clientY: 420, pointerId: 1, pointerType: "mouse", button: 0, buttons: 1, detail: 1, bubbles: true, cancelable: true,
    })));
    expect(sock.sent).toContainEqual(expect.objectContaining({ t: "mouse", type: "down", x: 300, y: 400 }));
    act(() => void canvas.dispatchEvent(new PointerEvent("pointerup", {
      clientX: 310, clientY: 420, pointerId: 1, pointerType: "mouse", button: 0, buttons: 0, detail: 1, bubbles: true, cancelable: true,
    })));

    const phoneBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("preview.size_desktop")}"]`)!;
    act(() => phoneBtn.click());
    await flush();
    const phoneRect = { left: 10, top: 20, right: 379, bottom: 820, width: 369, height: 800, x: 10, y: 20, toJSON() {} };
    vi.spyOn(canvas, "getBoundingClientRect").mockReturnValue(phoneRect);
    sock.receiveBinary(framePacket(2, 390, 844, PNG_BYTES));
    await flush();

    sock.sent.length = 0;
    act(() => void canvas.dispatchEvent(new PointerEvent("pointerdown", {
      clientX: 194.5, clientY: 420, pointerId: 2, pointerType: "mouse", button: 0, buttons: 1, detail: 1, bubbles: true, cancelable: true,
    })));
    expect(sock.sent).toContainEqual(expect.objectContaining({ t: "mouse", type: "down", x: 195, y: 422 }));
  });

  it("maps pointer coordinates through the logical viewport for legacy physical-pixel frames", async () => {
    const { sock, canvas } = await live();
    const rect = { left: 10, top: 20, right: 610, bottom: 820, width: 600, height: 800, x: 10, y: 20, toJSON() {} };
    vi.spyOn(canvas, "getBoundingClientRect").mockReturnValue(rect);
    bitmapSize = { width: 1200, height: 1600 };
    // A pre-change node emits physical pixels (600 * dpr 2 = 1200, 800 * 2 = 1600) in the frame header.
    sock.receiveBinary(framePacket(1, 1200, 1600, PNG_BYTES));
    await flush();
    expect(canvas.width).toBe(1200);
    expect(canvas.height).toBe(1600);
    expect(canvas.style.width).toBe("600px");
    expect(canvas.style.height).toBe("800px");

    sock.sent.length = 0;
    act(() => void canvas.dispatchEvent(new PointerEvent("pointerdown", {
      clientX: 310, clientY: 420, pointerId: 1, pointerType: "mouse", button: 0, buttons: 1, detail: 1, bubbles: true, cancelable: true,
    })));
    expect(sock.sent).toContainEqual(expect.objectContaining({ t: "mouse", type: "down", x: 300, y: 400 }));
  });
});
