// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { READ_TIMEOUT_MS, setToken } from "../lib/api";
import { AGENT_EMBED_MAX_HEIGHT_WIDE, GSTATIC_TAILWIND_URL } from "../lib/agent-embed-doc";
import { clearAgentEmbedPathApprovals } from "../lib/agent-embed-trust";
import { closePanel, getPanel } from "../lib/panel";
import { resetPathPresence } from "../lib/path-presence";
import { applyMachine, getState } from "../lib/store";
import { AgentEmbed, AGENT_EMBED_SANDBOX } from "./AgentEmbed";
import { Markdown } from "./Markdown";
import { forgetMarkdown } from "./markdown-cache";

vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  api: async () => ({ stats: [] }),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
(globalThis as { ResizeObserver?: unknown }).ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
};

function makeHtmlResponse(html: string, status = 200, contentType = "text/html; charset=utf-8"): Response {
  const bytes = new TextEncoder().encode(html);
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(bytes);
      controller.close();
    },
  });
  return new Response(stream, {
    status,
    headers: {
      "Content-Type": contentType,
      "Content-Length": String(bytes.byteLength),
    },
  });
}

let host: HTMLDivElement;
let root: Root;

const settle = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

beforeEach(async () => {
  localStorage.clear();
  clearAgentEmbedPathApprovals();
  resetPathPresence();
  forgetMarkdown();
  closePanel();
  Object.assign(getState(), { machines: [] });
  setToken("tok-embed-test");
  await import("./AgentEmbed");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.unstubAllGlobals();
  closePanel();
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { machines: [] });
  clearAgentEmbedPathApprovals();
  localStorage.clear();
  resetPathPresence();
  vi.restoreAllMocks();
});

describe("Markdown <agent-embed> integration", () => {
  it("auto-fetches and renders trusted brain HTML inside an opaque-origin srcdoc iframe", async () => {
    const sampleHtml = `<!DOCTYPE html><html><head><script src="${GSTATIC_TAILWIND_URL}"></script></head><body><div id="ok">Hello</div></body></html>`;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse(sampleHtml));

    const md = "Summary above.\n\n<agent-embed src=\"file:///Users/alice/.gemini/antigravity/brain/conv-1/demo.html\"></agent-embed>\n\nNotes below.";
    await act(async () => {
      root.render(<Markdown text={md} mid="m1" cwd="/Users/alice/repo" />);
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(String(fetchSpy.mock.calls[0]?.[0])).toContain("/api/v1/machines/m1/file/download?");
    const iframe = host.querySelector("iframe");
    expect(iframe).not.toBeNull();
    expect(iframe?.getAttribute("sandbox")).toBe(AGENT_EMBED_SANDBOX);
    expect(iframe?.getAttribute("sandbox")).not.toContain("allow-same-origin");
    const srcDoc = iframe?.getAttribute("srcdoc") ?? "";
    expect(srcDoc).toContain("default-src 'none'");
    expect(srcDoc).toContain("/agent-embed/tailwindcss.min.js");
    expect(srcDoc).not.toContain(GSTATIC_TAILWIND_URL);
    expect(srcDoc).toContain('<div id="ok">Hello</div>');
  });

  it("ignores <agent-embed> inside fenced and inline code, without mid, in outward mode, or in sharePreview", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>nope</div>"));

    const codeMd = [
      "Inline example: `<agent-embed src=\"file:///Users/alice/.gemini/antigravity/brain/c1/a.html\"></agent-embed>`",
      "",
      "```html",
      "<agent-embed src=\"file:///Users/alice/.gemini/antigravity/brain/c1/b.html\"></agent-embed>",
      "```",
    ].join("\n");

    await act(async () => {
      root.render(<Markdown text={codeMd} mid="m1" cwd="/Users/alice/repo" />);
    });
    await settle();
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector("iframe")).toBeNull();

    // Without mid: stays literal text.
    const rawMd = "<agent-embed src=\"file:///Users/alice/.gemini/antigravity/brain/c1/c.html\"></agent-embed>";
    await act(async () => {
      root.render(<Markdown text={rawMd} />);
    });
    await settle();
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector("iframe")).toBeNull();

    // Outward mode: never executes embeds.
    await act(async () => {
      root.render(<Markdown text={rawMd} mid="m1" outward />);
    });
    await settle();
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector("iframe")).toBeNull();

    // Share preview mode: never executes embeds.
    await act(async () => {
      root.render(<Markdown text={rawMd} mid="m1" sharePreview />);
    });
    await settle();
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector("iframe")).toBeNull();
  });

  it("gates untrusted paths behind a click-to-load placeholder until clicked", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>External path</div>"));
    const md = "<agent-embed src=\"file:///tmp/untrusted-widget.html\" />";

    await act(async () => {
      root.render(<Markdown text={md} mid="m1" cwd="/tmp" />);
    });
    await settle();

    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector('[data-agent-embed="gated"]')).not.toBeNull();
    const loadBtn = host.querySelector<HTMLButtonElement>("[data-agent-embed-load]");
    expect(loadBtn).not.toBeNull();

    await act(async () => {
      loadBtn?.click();
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")).not.toBeNull();
  });

  it("waits until streaming ends before fetching once", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>Done</div>"));
    const md = "<agent-embed src=\"file:///Users/alice/.gemini/antigravity/brain/c1/stream.html\"></agent-embed>";

    await act(async () => {
      root.render(<Markdown text={md} mid="m1" streaming />);
    });
    await settle();

    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector('[data-agent-embed="streaming"]')).not.toBeNull();

    await act(async () => {
      root.render(<Markdown text={md} mid="m1" streaming={false} />);
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")).not.toBeNull();
  });

  it("degrades to a clickable local file card on fetch failure and supports retry", async () => {
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(makeHtmlResponse("not found", 404, "text/plain"))
      .mockResolvedValueOnce(makeHtmlResponse("<div>Recovered</div>"));

    const md = "<agent-embed src=\"file:///Users/alice/.gemini/antigravity/brain/c1/missing.html\"></agent-embed>";
    await act(async () => {
      root.render(<Markdown text={md} mid="m1" cwd="/Users/alice" />);
    });
    await settle();

    expect(host.querySelector('[data-agent-embed="error"]')).not.toBeNull();
    const fallbackLink = host.querySelector<HTMLButtonElement>("[data-agent-embed-fallback-link]");
    expect(fallbackLink).not.toBeNull();
    await act(async () => {
      fallbackLink?.click();
    });
    expect(getPanel()).toMatchObject({
      kind: "file",
      mid: "m1",
      path: "/Users/alice/.gemini/antigravity/brain/c1/missing.html",
    });

    const retryBtn = host.querySelector<HTMLButtonElement>("[data-agent-embed-retry]");
    await act(async () => {
      retryBtn?.click();
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(host.querySelector("iframe")).not.toBeNull();
  });

  it("applies clamped resize messages for the matching nonce and forwards theme updates", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>Resizable</div>"));
    const md = "<agent-embed src=\"file:///Users/alice/.gemini/antigravity/brain/c1/resize.html\"></agent-embed>";

    await act(async () => {
      root.render(<Markdown text={md} mid="m1" />);
    });
    await settle();

    const iframe = host.querySelector("iframe")!;
    expect(iframe).not.toBeNull();
    const srcDoc = iframe.getAttribute("srcdoc") ?? "";
    const nonceMatch = /"nonce":"([^"]+)"/.exec(srcDoc);
    expect(nonceMatch?.[1]).toBeTruthy();
    const nonce = nonceMatch![1];

    const postSpy = vi.fn();
    Object.defineProperty(iframe, "contentWindow", {
      configurable: true,
      value: { postMessage: postSpy },
    });

    // Wrong nonce is ignored.
    await act(async () => {
      window.dispatchEvent(
        new MessageEvent("message", {
          source: iframe.contentWindow as Window,
          data: { __personaAgentEmbed: true, nonce: "wrong-nonce", kind: "resize", height: 500 },
        }),
      );
    });
    expect(iframe.style.height).toBe("160px");

    // Matching nonce expands naturally past 800px and clamps at 20,000px on wide viewport.
    await act(async () => {
      window.dispatchEvent(
        new MessageEvent("message", {
          source: iframe.contentWindow as Window,
          data: { __personaAgentEmbed: true, nonce, kind: "resize", height: 3200 },
        }),
      );
    });
    expect(iframe.style.height).toBe("3200px");

    await act(async () => {
      window.dispatchEvent(
        new MessageEvent("message", {
          source: iframe.contentWindow as Window,
          data: { __personaAgentEmbed: true, nonce, kind: "resize", height: 28000 },
        }),
      );
    });
    expect(iframe.style.height).toBe(`${AGENT_EMBED_MAX_HEIGHT_WIDE}px`);

    // Theme class toggle triggers postMessage to iframe without recreating srcdoc.
    const beforeSrcDoc = iframe.getAttribute("srcdoc");
    await act(async () => {
      document.documentElement.classList.toggle("dark", true);
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(iframe.getAttribute("srcdoc")).toBe(beforeSrcDoc);
    expect(postSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        __personaAgentEmbed: true,
        nonce,
        kind: "theme",
        dark: true,
      }),
      "*",
    );
    document.documentElement.classList.remove("dark");
  });

  it("transitions to the error fallback instead of hanging in loading when a read times out", async () => {
    vi.useFakeTimers();
    try {
      const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
        const signal = init?.signal;
        return new Promise<Response>((_resolve, reject) => {
          const onAbort = () => reject(new DOMException("aborted", "AbortError"));
          if (signal?.aborted) {
            onAbort();
            return;
          }
          signal?.addEventListener("abort", onAbort, { once: true });
        });
      });

      await act(async () => {
        root.render(
          <AgentEmbed
            mid="m1"
            cwd="/Users/alice"
            path="/Users/alice/.gemini/antigravity/brain/c1/slow.html"
          />,
        );
      });

      expect(fetchSpy).toHaveBeenCalledTimes(1);
      expect(host.querySelector('[data-agent-embed="loading"]')).not.toBeNull();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(READ_TIMEOUT_MS + 1);
      });

      expect(host.querySelector('[data-agent-embed="loading"]')).toBeNull();
      expect(host.querySelector('[data-agent-embed="error"]')).not.toBeNull();
      expect(host.querySelector("[data-agent-embed-retry]")).not.toBeNull();
      expect(host.querySelector("[data-agent-embed-fallback-link]")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not fetch an untrusted path without approval when switching from a trusted or approved path", async () => {
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(makeHtmlResponse("<div>Trusted</div>"))
      .mockResolvedValueOnce(makeHtmlResponse("<div>Approved untrusted</div>"));

    await act(async () => {
      root.render(
        <AgentEmbed
          mid="m1"
          cwd="/Users/alice"
          path="/Users/alice/.gemini/antigravity/brain/c1/trusted.html"
        />,
      );
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")).not.toBeNull();

    // Switch props in place to an untrusted path: must gate immediately without issuing a fetch.
    await act(async () => {
      root.render(
        <AgentEmbed
          mid="m1"
          cwd="/tmp"
          path="/tmp/untrusted-after-switch.html"
        />,
      );
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")).toBeNull();
    expect(host.querySelector('[data-agent-embed="gated"]')).not.toBeNull();

    // Explicit approval loads the new untrusted path, and switching again to another untrusted path re-gates.
    const loadBtn = host.querySelector<HTMLButtonElement>("[data-agent-embed-load]");
    expect(loadBtn).not.toBeNull();
    await act(async () => {
      loadBtn?.click();
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(host.querySelector("iframe")).not.toBeNull();

    await act(async () => {
      root.render(
        <AgentEmbed
          mid="m1"
          cwd="/tmp"
          path="/tmp/second-untrusted.html"
        />,
      );
    });
    await settle();

    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(host.querySelector("iframe")).toBeNull();
    expect(host.querySelector('[data-agent-embed="gated"]')).not.toBeNull();
  });

  it("dispatches persona:html-card-resize after initial settle, compensates top drift, and defers bottom-edge shrink until scrolled away", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>Tabbed widget</div>"));

    const sc = document.createElement("div");
    sc.setAttribute("data-chat-scroll", "");
    let scScrollHeight = 1200;
    const scClientHeight = 600;
    let scScrollTop = 600; // pinned at bottom (belowSpace = 0)
    Object.defineProperty(sc, "scrollHeight", { configurable: true, get: () => scScrollHeight });
    Object.defineProperty(sc, "clientHeight", { configurable: true, get: () => scClientHeight });
    Object.defineProperty(sc, "scrollTop", {
      configurable: true,
      get: () => scScrollTop,
      set: (v: number) => {
        scScrollTop = Math.max(0, Math.min(v, Math.max(0, scScrollHeight - scClientHeight)));
      },
    });
    host.append(sc);

    const resizeEvents: Event[] = [];
    sc.addEventListener("persona:html-card-resize", (e) => resizeEvents.push(e));

    const localRoot = createRoot(sc);
    try {
      await act(async () => {
        localRoot.render(
          <AgentEmbed
            mid="m1"
            cwd="/Users/alice"
            path="/Users/alice/.gemini/antigravity/brain/c1/tabs.html"
          />,
        );
      });
      await settle();

      const box = sc.querySelector<HTMLElement>('[data-agent-embed="ready"]')!;
      const iframe = sc.querySelector("iframe")!;
      expect(box).not.toBeNull();
      expect(iframe).not.toBeNull();
      const nonceMatch = /"nonce":"([^"]+)"/.exec(iframe.getAttribute("srcdoc") ?? "");
      const nonce = nonceMatch![1];
      const fakeWindow = { postMessage: vi.fn() };
      Object.defineProperty(iframe, "contentWindow", { configurable: true, value: fakeWindow });

      const sendResize = async (height: number) => {
        await act(async () => {
          window.dispatchEvent(
            new MessageEvent("message", {
              source: fakeWindow as unknown as Window,
              data: { __personaAgentEmbed: true, nonce, kind: "resize", height },
            }),
          );
        });
      };

      // Initial settle applies measured height without firing a post-settle resize event.
      await sendResize(320);
      expect(iframe.style.height).toBe("320px");
      expect(resizeEvents).toHaveLength(0);

      // Post-settle tab growth dispatches persona:html-card-resize and compensates top-edge drift.
      let boxTop = 180;
      vi.spyOn(sc, "getBoundingClientRect").mockImplementation(() => new DOMRect(0, 0, 800, scClientHeight));
      let reads = 0;
      const boxRectSpy = vi.spyOn(box, "getBoundingClientRect").mockImplementation(() => {
        reads += 1;
        // First read (before render) sees boxTop; second read (in useLayoutEffect) simulates +24px drift.
        return reads === 1 ? new DOMRect(0, boxTop, 800, 320) : new DOMRect(0, boxTop + 24, 800, 600);
      });
      scScrollHeight = 1480;

      await sendResize(600);
      expect(iframe.style.height).toBe("600px");
      expect(resizeEvents).toHaveLength(1);
      expect(resizeEvents[0].target).toBe(box);
      expect(scScrollTop).toBe(624);

      // Reset rect spy to steady geometry for shrink checks.
      boxTop = 180;
      boxRectSpy.mockImplementation(() => new DOMRect(0, boxTop, 800, 600));

      // At the bottom of the scrollable container (belowSpace = 0), shrinking from 600 -> 260 is fully deferred
      // without dispatching persona:html-card-resize (appliedH === currH), so ChatView keeps following.
      scScrollTop = scScrollHeight - scClientHeight;
      await sendResize(260);
      expect(resizeEvents).toHaveLength(1);
      expect(iframe.style.height).toBe("600px");

      // Scrolling up creates space below the viewport (belowSpace = 400 >= 340) and releases the deferred shrink
      // without dispatching persona:html-card-resize (so scroll-driven releases never cancel active navigation).
      scScrollTop = scScrollHeight - scClientHeight - 400;
      await act(async () => {
        sc.dispatchEvent(new Event("scroll"));
      });
      expect(iframe.style.height).toBe("260px");
      expect(resizeEvents).toHaveLength(1);
    } finally {
      await act(async () => {
        localRoot.unmount();
      });
    }
  });

  it("applies height shrink immediately when the scroll container is not scrollable", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>Short chat</div>"));

    const sc = document.createElement("div");
    sc.setAttribute("data-chat-scroll", "");
    Object.defineProperty(sc, "scrollHeight", { configurable: true, value: 500 });
    Object.defineProperty(sc, "clientHeight", { configurable: true, value: 500 });
    Object.defineProperty(sc, "scrollTop", { configurable: true, writable: true, value: 0 });
    host.append(sc);

    const localRoot = createRoot(sc);
    try {
      await act(async () => {
        localRoot.render(
          <AgentEmbed
            mid="m1"
            cwd="/Users/alice"
            path="/Users/alice/.gemini/antigravity/brain/c1/non-scrollable.html"
          />,
        );
      });
      await settle();

      const iframe = sc.querySelector("iframe")!;
      const nonce = /"nonce":"([^"]+)"/.exec(iframe.getAttribute("srcdoc") ?? "")![1];
      const fakeWindow = { postMessage: vi.fn() };
      Object.defineProperty(iframe, "contentWindow", { configurable: true, value: fakeWindow });

      const sendResize = async (height: number) => {
        await act(async () => {
          window.dispatchEvent(
            new MessageEvent("message", {
              source: fakeWindow as unknown as Window,
              data: { __personaAgentEmbed: true, nonce, kind: "resize", height },
            }),
          );
        });
      };

      await sendResize(360);
      expect(iframe.style.height).toBe("360px");

      await sendResize(200);
      expect(iframe.style.height).toBe("200px");
    } finally {
      await act(async () => {
        localRoot.unmount();
      });
    }
  });

  it("skips resize anchoring and deferred shrink when the embed is off-screen above the viewport", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>Off-screen widget</div>"));

    const sc = document.createElement("div");
    sc.setAttribute("data-chat-scroll", "");
    Object.defineProperty(sc, "scrollHeight", { configurable: true, value: 1800 });
    Object.defineProperty(sc, "clientHeight", { configurable: true, value: 600 });
    let scScrollTop = 1200;
    Object.defineProperty(sc, "scrollTop", {
      configurable: true,
      get: () => scScrollTop,
      set: (v: number) => {
        scScrollTop = v;
      },
    });
    host.append(sc);

    const resizeEvents: Event[] = [];
    sc.addEventListener("persona:html-card-resize", (e) => resizeEvents.push(e));

    const localRoot = createRoot(sc);
    try {
      await act(async () => {
        localRoot.render(
          <AgentEmbed
            mid="m1"
            cwd="/Users/alice"
            path="/Users/alice/.gemini/antigravity/brain/c1/offscreen.html"
          />,
        );
      });
      await settle();

      const box = sc.querySelector<HTMLElement>('[data-agent-embed="ready"]')!;
      const iframe = sc.querySelector("iframe")!;
      const nonce = /"nonce":"([^"]+)"/.exec(iframe.getAttribute("srcdoc") ?? "")![1];
      const fakeWindow = { postMessage: vi.fn() };
      Object.defineProperty(iframe, "contentWindow", { configurable: true, value: fakeWindow });

      vi.spyOn(sc, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 800, 600));
      // Completely above the scroll viewport (bottom = -180 <= scRect.top = 0).
      vi.spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, -500, 800, 320));

      const sendResize = async (height: number) => {
        await act(async () => {
          window.dispatchEvent(
            new MessageEvent("message", {
              source: fakeWindow as unknown as Window,
              data: { __personaAgentEmbed: true, nonce, kind: "resize", height },
            }),
          );
        });
      };

      // Initial settle
      await sendResize(320);
      expect(iframe.style.height).toBe("320px");

      // Post-settle growth while completely off-screen above viewport must NOT dispatch persona:html-card-resize or touch scrollTop.
      await sendResize(640);
      expect(iframe.style.height).toBe("640px");
      expect(resizeEvents).toHaveLength(0);
      expect(scScrollTop).toBe(1200);

      // Post-settle shrink while completely off-screen above viewport applies immediately without deferring or dispatching.
      await sendResize(240);
      expect(iframe.style.height).toBe("240px");
      expect(resizeEvents).toHaveLength(0);
      expect(scScrollTop).toBe(1200);
    } finally {
      await act(async () => {
        localRoot.unmount();
      });
    }
  });

  it("shares the per-scroller shrink budget across multiple embeds and releases pending shrink when scroller stops scrolling", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(() => Promise.resolve(makeHtmlResponse("<div>Multi embed</div>")));

    const roCallbacks: Array<() => void> = [];
    const origRO = globalThis.ResizeObserver;
    globalThis.ResizeObserver = class {
      constructor(cb: ResizeObserverCallback) {
        roCallbacks.push(() => cb([], this as unknown as ResizeObserver));
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    } as unknown as typeof ResizeObserver;

    const sc = document.createElement("div");
    sc.setAttribute("data-chat-scroll", "");
    let scScrollHeight = 1400;
    let scClientHeight = 600;
    let scScrollTop = 800; // pinned at bottom (belowSpace = 0)
    Object.defineProperty(sc, "scrollHeight", { configurable: true, get: () => scScrollHeight });
    Object.defineProperty(sc, "clientHeight", { configurable: true, get: () => scClientHeight });
    Object.defineProperty(sc, "scrollTop", {
      configurable: true,
      get: () => scScrollTop,
      set: (v: number) => {
        scScrollTop = Math.max(0, Math.min(v, Math.max(0, scScrollHeight - scClientHeight)));
      },
    });
    host.append(sc);

    const localRoot = createRoot(sc);
    try {
      await act(async () => {
        localRoot.render(
          <div>
            <AgentEmbed mid="m1" cwd="/Users/alice" path="/Users/alice/.gemini/antigravity/brain/c1/a.html" />
            <AgentEmbed mid="m1" cwd="/Users/alice" path="/Users/alice/.gemini/antigravity/brain/c1/b.html" />
          </div>,
        );
      });
      await settle();

      const boxes = [...sc.querySelectorAll<HTMLElement>('[data-agent-embed="ready"]')];
      const iframes = [...sc.querySelectorAll("iframe")];
      expect(boxes).toHaveLength(2);
      expect(iframes).toHaveLength(2);

      vi.spyOn(sc, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 800, 600));
      vi.spyOn(boxes[0]!, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 40, 800, 500));
      vi.spyOn(boxes[1]!, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 320, 800, 500));

      const nonces = iframes.map((f) => /"nonce":"([^"]+)"/.exec(f.getAttribute("srcdoc") ?? "")![1]);
      const fakeWindows = iframes.map((f) => {
        const w = { postMessage: vi.fn() };
        Object.defineProperty(f, "contentWindow", { configurable: true, value: w });
        return w;
      });
      const sendResize = async (idx: number, height: number) => {
        await act(async () => {
          window.dispatchEvent(
            new MessageEvent("message", {
              source: fakeWindows[idx] as unknown as Window,
              data: { __personaAgentEmbed: true, nonce: nonces[idx], kind: "resize", height },
            }),
          );
        });
      };

      // Initial settle both embeds to 500px, then request a 300px shrink on each while at the bottom (belowSpace = 0).
      await sendResize(0, 500);
      await sendResize(1, 500);
      await sendResize(0, 200);
      await sendResize(1, 200);
      expect(iframes[0]!.style.height).toBe("500px");
      expect(iframes[1]!.style.height).toBe("500px");

      // User scrolls up by 150px (belowSpace = 150). Both listeners fire in the same scroll event before React commits:
      // total shrink across BOTH embeds must NOT exceed 150px.
      scScrollTop = 650;
      await act(async () => {
        sc.dispatchEvent(new Event("scroll"));
      });
      const h0 = parseInt(iframes[0]!.style.height, 10);
      const h1 = parseInt(iframes[1]!.style.height, 10);
      expect((500 - h0) + (500 - h1)).toBe(150);
      expect(h0).toBe(350);
      expect(h1).toBe(500);

      // Now the viewport grows so the scroller is no longer scrollable (scrollHeight <= clientHeight);
      // ResizeObserver releases both remaining pending shrinks immediately without needing another scroll event.
      scScrollHeight = 800;
      scClientHeight = 900;
      scScrollTop = 0;
      await act(async () => {
        for (const cb of roCallbacks) cb();
      });
      expect(iframes[0]!.style.height).toBe("200px");
      expect(iframes[1]!.style.height).toBe("200px");
    } finally {
      globalThis.ResizeObserver = origRO;
      await act(async () => {
        localRoot.unmount();
      });
    }
  });

  it("inlines relative sibling images/CSS within htmlReadScope and blocks path traversal / dotfiles", async () => {
    const OrigBlob = globalThis.Blob;
    class JsdomTextBlob extends OrigBlob {
      override text(): Promise<string> {
        return new Promise((resolve, reject) => {
          const reader = new FileReader();
          reader.onload = () => resolve(String(reader.result ?? ""));
          reader.onerror = () => reject(reader.error ?? new Error("blob read failed"));
          reader.readAsText(this, "utf-8");
        });
      }
    }
    vi.stubGlobal("Blob", JsdomTextBlob);
    const html = [
      "<!DOCTYPE html><html><head>",
      '<link rel="stylesheet" href="assets/style.css">',
      "</head><body>",
      '<img src="shots/overview.png" alt="Overview">',
      '<img src="../secret.png" alt="Traversal">',
      '<img src=".hidden/key.png" alt="Hidden">',
      "</body></html>",
    ].join("");
    const requestedUrls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      requestedUrls.push(url);
      if (url.includes("report.html")) return makeHtmlResponse(html);
      if (url.includes("assets%2Fstyle.css")) return makeHtmlResponse("body{color:red}", 200, "text/css");
      if (url.includes("shots%2Foverview.png")) return makeHtmlResponse("PNGDATA", 200, "image/png");
      return makeHtmlResponse("not found", 404, "text/plain");
    });

    await act(async () => {
      root.render(
        <AgentEmbed
          mid="m1"
          cwd="/Users/alice/repo"
          path="/Users/alice/.persona/assistant/reports/report.html"
        />,
      );
    });
    await settle();

    // Auto-loaded from trusted ~/.persona/assistant/ without clicking.
    const iframe = host.querySelector("iframe");
    expect(iframe).not.toBeNull();
    const srcDoc = iframe?.getAttribute("srcdoc") ?? "";
    expect(srcDoc).toContain("body{color:red}");
    expect(srcDoc).toContain("data:image/png;base64,");
    // Out-of-scope parent traversal and dotfile paths were never fetched.
    expect(requestedUrls.some((u) => u.includes("secret.png"))).toBe(false);
    expect(requestedUrls.some((u) => u.includes(".hidden"))).toBe(false);
    // Sibling fetches carry the `within` confinement parameter matching the page's folder.
    const siblingRequests = requestedUrls.filter((u) => !u.includes("report.html"));
    expect(siblingRequests.length).toBe(2);
    for (const u of siblingRequests) {
      expect(u).toContain(`within=${encodeURIComponent("/Users/alice/.persona/assistant/reports")}`);
    }
  });

  it("includes conversation cwd in htmlReadScope for subfolder reports and re-inlines when cwd or machineHome changes", async () => {
    const OrigBlob = globalThis.Blob;
    class JsdomTextBlob extends OrigBlob {
      override text(): Promise<string> {
        return new Promise((resolve, reject) => {
          const reader = new FileReader();
          reader.onload = () => resolve(String(reader.result ?? ""));
          reader.onerror = () => reject(reader.error ?? new Error("blob read failed"));
          reader.readAsText(this, "utf-8");
        });
      }
    }
    vi.stubGlobal("Blob", JsdomTextBlob);
    Object.assign(getState(), {
      machines: [{ id: "m1", name: "Mac", online: true, home: "/Users/alice" }],
    });

    const reportPath = "/Users/alice/repo/reports/report.html";
    const html = [
      "<!DOCTYPE html><html><head>",
      '<link rel="stylesheet" href="../css/x.css">',
      "</head><body>",
      '<img src="../assets/logo.png" alt="Logo">',
      '<img src="../../outside.png" alt="Outside">',
      '<img src="../.secret/key.png" alt="Hidden">',
      "</body></html>",
    ].join("");
    const requestedUrls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      requestedUrls.push(url);
      if (url.includes("report.html")) return makeHtmlResponse(html);
      if (url.includes("css%2Fx.css")) return makeHtmlResponse("h1{color:teal}", 200, "text/css");
      if (url.includes("assets%2Flogo.png")) return makeHtmlResponse("LOGOPNG", 200, "image/png");
      return makeHtmlResponse("not found", 404, "text/plain");
    });

    // Render through Markdown to verify cwd is forwarded from Markdown -> AgentEmbed -> htmlReadScope.
    const md = `<agent-embed src="file://${reportPath}"></agent-embed>`;
    await act(async () => {
      root.render(<Markdown text={md} mid="m1" cwd="/Users/alice/other-repo" />);
    });
    await settle();

    // Approve the untrusted project report path once.
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-agent-embed-load]")?.click();
    });
    await settle();

    // Under a different conversation cwd, ../css/x.css and ../assets/logo.png lie outside both roots.
    const firstSrcDoc = host.querySelector("iframe")?.getAttribute("srcdoc") ?? "";
    expect(firstSrcDoc).not.toContain("h1{color:teal}");
    expect(firstSrcDoc).not.toContain("data:image/png;base64,");
    expect(requestedUrls.some((u) => u.includes("css%2Fx.css"))).toBe(false);
    expect(requestedUrls.some((u) => u.includes("assets%2Flogo.png"))).toBe(false);

    // Switching conversation cwd to the report's project root re-runs inlining and allows sibling assets inside cwd.
    requestedUrls.length = 0;
    await act(async () => {
      root.render(<Markdown text={md} mid="m1" cwd="/Users/alice/repo" />);
    });
    await settle();

    const secondSrcDoc = host.querySelector("iframe")?.getAttribute("srcdoc") ?? "";
    expect(secondSrcDoc).toContain("h1{color:teal}");
    expect(secondSrcDoc).toContain("data:image/png;base64,");
    // Parent traversal outside cwd and hidden directories inside cwd remain blocked.
    expect(requestedUrls.some((u) => u.includes("outside.png"))).toBe(false);
    expect(requestedUrls.some((u) => u.includes(".secret"))).toBe(false);

    const siblingRequests = requestedUrls.filter((u) => !u.includes("report.html"));
    expect(siblingRequests).toHaveLength(2);
    const expectedWithin = `&within=${encodeURIComponent("/Users/alice/repo/reports")}&within=${encodeURIComponent("/Users/alice/repo")}`;
    for (const u of siblingRequests) {
      expect(u).toContain(expectedWithin);
    }

    // Also verify late-arriving machineHome triggers re-inlining for absolute paths when cwd becomes active.
    Object.assign(getState(), {
      machines: [{ id: "m1", name: "Mac", online: true }],
    });
    requestedUrls.length = 0;
    await act(async () => {
      root.render(<AgentEmbed mid="m1" cwd="/Users/alice/repo" path={reportPath} />);
    });
    await settle();
    expect(requestedUrls.some((u) => u.includes("css%2Fx.css"))).toBe(false);

    requestedUrls.length = 0;
    await act(async () => {
      applyMachine({ id: "m1", name: "Mac", online: true, home: "/Users/alice" });
    });
    await settle();
    const afterHomeSrcDoc = host.querySelector("iframe")?.getAttribute("srcdoc") ?? "";
    expect(afterHomeSrcDoc).toContain("h1{color:teal}");
    expect(requestedUrls.some((u) => u.includes("css%2Fx.css") && u.includes(expectedWithin))).toBe(true);
  });

  it("falls back to reading sibling assets without within when an older node responds 409 node_outdated", async () => {
    const OrigBlob = globalThis.Blob;
    class JsdomTextBlob extends OrigBlob {
      override text(): Promise<string> {
        return new Promise((resolve, reject) => {
          const reader = new FileReader();
          reader.onload = () => resolve(String(reader.result ?? ""));
          reader.onerror = () => reject(reader.error ?? new Error("blob read failed"));
          reader.readAsText(this, "utf-8");
        });
      }
    }
    vi.stubGlobal("Blob", JsdomTextBlob);
    const html = '<!DOCTYPE html><html><head><link rel="stylesheet" href="app.css"></head><body>ok</body></html>';
    const urls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      urls.push(url);
      if (url.includes("report.html")) return makeHtmlResponse(html);
      if (url.includes("within=")) {
        return new Response(JSON.stringify({ code: "node_outdated" }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        });
      }
      return makeHtmlResponse("main{display:grid}", 200, "text/css");
    });

    await act(async () => {
      root.render(
        <AgentEmbed
          mid="m1"
          cwd="/Users/alice"
          path="/Users/alice/.persona/assistant/reports/report.html"
        />,
      );
    });
    await settle();

    const cssUrls = urls.filter((u) => u.includes("app.css"));
    expect(cssUrls.map((u) => u.includes("within="))).toEqual([true, false]);
    expect(host.querySelector("iframe")?.getAttribute("srcdoc")).toContain("main{display:grid}");
  });

  it("remembers explicit user click approval for a non-default path across remounts and isolates credential switches", async () => {
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation(() => Promise.resolve(makeHtmlResponse("<div>Custom delivery</div>")));

    await act(async () => {
      root.render(<AgentEmbed mid="m1" cwd="/tmp" path="/tmp/my-delivery.html" />);
    });
    await settle();

    expect(fetchSpy).not.toHaveBeenCalled();
    expect(host.querySelector('[data-agent-embed="gated"]')).not.toBeNull();

    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-agent-embed-load]")?.click();
    });
    await settle();
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")).not.toBeNull();

    // Unmount and remount (simulating page reload): remembered approval auto-loads without clicking again.
    await act(async () => {
      root.render(<div />);
    });
    await act(async () => {
      root.render(<AgentEmbed mid="m1" cwd="/tmp" path="/tmp/my-delivery.html" />);
    });
    await settle();
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(host.querySelector("iframe")).not.toBeNull();
    expect(host.querySelector('[data-agent-embed="gated"]')).toBeNull();

    // Switching credentials (different hub/account token) must NOT inherit prior approvals.
    setToken("tok-other-account");
    await act(async () => {
      root.render(<div />);
    });
    await act(async () => {
      root.render(<AgentEmbed mid="m1" cwd="/tmp" path="/tmp/my-delivery.html" />);
    });
    await settle();
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    expect(host.querySelector('[data-agent-embed="gated"]')).not.toBeNull();
  });

  it("opens Persona native ImageViewer on verified lightbox message and ignores malicious/forged messages", async () => {
    const png1 = "data:image/png;base64,iVBORw0KGgo=";
    const png2 = "data:image/png;base64,R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw==";
    vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse(`<img src="${png1}" alt="Chart 1">`));
    await import("../views/chat/ImageViewer");

    await act(async () => {
      root.render(
        <AgentEmbed
          mid="m1"
          cwd="/Users/alice"
          path="/Users/alice/.gemini/antigravity/brain/c1/gallery.html"
        />,
      );
    });
    await settle();

    const iframe = host.querySelector("iframe")!;
    const nonce = /"nonce":"([^"]+)"/.exec(iframe.getAttribute("srcdoc") ?? "")![1];
    const fakeWindow = { postMessage: vi.fn() };
    Object.defineProperty(iframe, "contentWindow", { configurable: true, value: fakeWindow });

    // Forged nonce and nonce-less compatible notification must not open ImageViewer.
    await act(async () => {
      window.dispatchEvent(
        new MessageEvent("message", {
          source: fakeWindow as unknown as Window,
          data: { __personaAgentEmbed: true, nonce: "bad-nonce", kind: "open-image", src: png1 },
        }),
      );
      window.dispatchEvent(
        new MessageEvent("message", {
          source: fakeWindow as unknown as Window,
          data: { method: "t3/notifications/open-image", params: { src: png1, name: "Spoof" } },
        }),
      );
    });
    await settle();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    // Malicious external / javascript: src must not open ImageViewer.
    await act(async () => {
      window.dispatchEvent(
        new MessageEvent("message", {
          source: fakeWindow as unknown as Window,
          data: {
            __personaAgentEmbed: true,
            nonce,
            kind: "open-image",
            src: "javascript:alert(1)",
            images: [{ src: "https://evil.example/a.png" }],
          },
        }),
      );
    });
    await settle();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    // Verified nonce + valid data:image/* gallery opens Persona native ImageViewer at index 1.
    await act(async () => {
      window.dispatchEvent(
        new MessageEvent("message", {
          source: fakeWindow as unknown as Window,
          data: {
            __personaAgentEmbed: true,
            nonce,
            kind: "open-image",
            src: png2,
            name: "Second Slide",
            images: [
              { src: png1, name: "First Slide" },
              { src: png2, name: "Second Slide" },
            ],
            index: 1,
          },
        }),
      );
    });
    await settle();

    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain("2 / 2");
    expect(dialog?.querySelector("img")?.getAttribute("src")).toBe(png2);

    // Closing the dialog dismisses the lightbox cleanly.
    const closeBtn = dialog?.querySelector<HTMLButtonElement>('button[aria-label]');
    await act(async () => {
      closeBtn?.click();
    });
    await settle();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });

  it("locks iframe height during rapid grow/shrink oscillation so vh feedback loops terminate", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(makeHtmlResponse("<div>Oscillating vh widget</div>"));

    await act(async () => {
      root.render(
        <AgentEmbed
          mid="m1"
          cwd="/Users/alice"
          path="/Users/alice/.gemini/antigravity/brain/c1/osc.html"
        />,
      );
    });
    await settle();

    const iframe = host.querySelector("iframe")!;
    const nonce = /"nonce":"([^"]+)"/.exec(iframe.getAttribute("srcdoc") ?? "")![1];
    const fakeWindow = { postMessage: vi.fn() };
    Object.defineProperty(iframe, "contentWindow", { configurable: true, value: fakeWindow });

    const nowSpy = vi.spyOn(Date, "now");
    let clock = 10_000;
    const sendResize = async (height: number, deltaMs = 40) => {
      clock += deltaMs;
      nowSpy.mockReturnValue(clock);
      await act(async () => {
        window.dispatchEvent(
          new MessageEvent("message", {
            source: fakeWindow as unknown as Window,
            data: { __personaAgentEmbed: true, nonce, kind: "resize", height },
          }),
        );
      });
    };

    await sendResize(800);
    await sendResize(1200);
    await sendResize(820);
    await sendResize(1240);
    await sendResize(840);
    await sendResize(1260);
    expect(iframe.style.height).toBe("1260px");

    // Once locked at peak, further oscillating shrink/grow messages are ignored.
    await sendResize(700);
    expect(iframe.style.height).toBe("1260px");
    await sendResize(2400);
    expect(iframe.style.height).toBe("1260px");
  });
});
