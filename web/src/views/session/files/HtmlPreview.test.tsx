// @vitest-environment jsdom
// An HTML preview's reads of the files beside the page: one the machine never answers gives up after READ_TIMEOUT_MS
// and counts as missing, so the page still shows; closing the file or pressing reload aborts the reads still pending.
import { act } from "react";
import { Blob as NodeBlob } from "node:buffer";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { READ_TIMEOUT_MS } from "../../../lib/api";
import { HtmlPreview } from "./HtmlPreview";
import { INLINE_LIMITS } from "../../../lib/html-inline";
import { previewDocument } from "../../../lib/html-preview";

// The Publish button's availability probe (GET /artifacts/config) goes through the same global fetch these tests stub,
// so it would take the single Response a test hands out before the sibling read does. Publishing is off here.
vi.mock("../../../lib/artifacts-availability", async (original) => ({
  ...(await original<typeof import("../../../lib/artifacts-availability")>()),
  useArtifactsEnabled: () => false,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const PAGE = '<html><head><link rel="stylesheet" href="style.css"></head><body>hi</body></html>';
const flush = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
};
const frame = () => document.querySelector("iframe");

let host: HTMLDivElement;
let root: Root;
let signals: AbortSignal[];

/** A fetch that never answers until its signal aborts. */
const stalled = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
  const signal = init?.signal ?? undefined;
  if (signal) signals.push(signal);
  return new Promise<Response>((_resolve, reject) => {
    signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
  });
});

function render(props: Partial<{ html: string; path: string }> = {}) {
  act(() => root.render(<HtmlPreview html={props.html ?? PAGE} title="page" mid="m1" path={props.path ?? "/w/index.html"} />));
}

beforeEach(() => {
  vi.stubGlobal("Blob", NodeBlob);
  signals = [];
  stalled.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("HtmlPreview sibling files", () => {
  it.each([true, false])("stops an oversized sibling read (declared length %s)", async declared => {
    const cancel = vi.fn();
    let pulls = 0;
    const body = new ReadableStream<Uint8Array>({
      pull(controller) {
        if (++pulls === 1) controller.enqueue(Uint8Array.of(1, 2, 3));
        else controller.close();
      }, cancel,
    }, { highWaterMark: 0 });
    const response = new Response(body, { headers: declared ? { "Content-Length": "3" } : {} });
    vi.stubGlobal("fetch", vi.fn(async () => response));
    const original = INLINE_LIMITS.fileBytes;
    try {
      INLINE_LIMITS.fileBytes = 2;
      render();
      await flush();
      expect(cancel).toHaveBeenCalledTimes(1);
      expect(pulls).toBe(declared ? 0 : 1);
      expect(body.locked).toBe(false);
      expect(host.textContent).toContain(t("session-files-htmlpreview.missing", { count: 1 }));
    } finally { INLINE_LIMITS.fileBytes = original; }
  });

  it("shows the page with the file missing once a stalled read times out", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("fetch", stalled);
    render({ html: PAGE.replace("</head>", '<link rel="stylesheet" href="next.css"></head>') });
    await flush();
    expect(stalled).toHaveBeenCalledTimes(1);
    expect(frame()).toBeNull();
    expect(host.textContent).toContain(t("session-files-htmlpreview.loading_local", { count: 2 }));

    await act(async () => { vi.advanceTimersByTime(READ_TIMEOUT_MS - 1); });
    await flush();
    expect(frame(), "still waiting just before the time").toBeNull();

    await act(async () => { vi.advanceTimersByTime(1); });
    await flush();
    expect(signals[0].aborted).toBe(true);
    expect(frame(), "the second stylesheet gets its own timeout").toBeNull();
    expect(signals[1].aborted).toBe(false);
    await act(async () => { vi.advanceTimersByTime(READ_TIMEOUT_MS); });
    await flush();
    expect(frame(), "page shown after both timeouts").not.toBeNull();
    expect(host.textContent).toContain(t("session-files-htmlpreview.missing", { count: 2 }));
    expect(stalled).toHaveBeenCalledTimes(2);
  });

  it("aborts the pending read when the preview closes", async () => {
    vi.stubGlobal("fetch", stalled);
    render();
    await flush();
    expect(signals).toHaveLength(1);
    expect(signals[0].aborted).toBe(false);
    act(() => root.unmount());
    expect(signals[0].aborted).toBe(true);
    root = createRoot(host);
  });

  it("starts no new read after the preview closes", async () => {
    // style.css answers with two imports, read one after the other: a.css stalls until the close aborts it, and
    // the inliner then moves on to b.css, which must not be fetched on an already-closed preview
    const css = '@import "a.css"; @import "b.css";';
    const sheetThenStall = vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      String(input).includes(encodeURIComponent("/w/style.css"))
        ? Promise.resolve(new Response(css))
        : stalled(input, init),
    );
    vi.stubGlobal("fetch", sheetThenStall);
    render();
    await flush();
    expect(sheetThenStall).toHaveBeenCalledTimes(2);
    expect(String(sheetThenStall.mock.calls[1]?.[0])).toContain(encodeURIComponent("/w/a.css"));
    act(() => root.unmount());
    await flush();
    expect(signals[0].aborted).toBe(true);
    expect(sheetThenStall, "no read of b.css after the close").toHaveBeenCalledTimes(2);
    root = createRoot(host);
  });

  it("aborts the pending read on reload and reads again", async () => {
    vi.stubGlobal("fetch", stalled);
    render();
    await flush();
    const reload = host.querySelector(`button[aria-label="${t("session-files-htmlpreview.reload")}"]`) as HTMLButtonElement;
    expect(reload, "reload button").toBeTruthy();
    await act(async () => reload.click());
    await flush();
    expect(signals).toHaveLength(2);
    expect(signals[0].aborted).toBe(true);
    expect(signals[1].aborted).toBe(false);
  });

  it("still inlines a sibling the machine answers", async () => {
    const css = "body { color: red }";
    const ok = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => new Response(css));
    vi.stubGlobal("fetch", ok);
    render();
    await flush();
    expect(ok).toHaveBeenCalledTimes(1);
    expect(String(ok.mock.calls[0]?.[0])).toContain(encodeURIComponent("/w/style.css"));
    const f = frame();
    expect(f).not.toBeNull();
    expect(f!.getAttribute("srcdoc")).toContain("color: red");
    expect(host.textContent).toContain(t("session-files-htmlpreview.loaded", { count: 1 }));
    expect(host.textContent).not.toContain(t("session-files-htmlpreview.missing", { count: 1 }));
  });

  it("inlines a <style> @import sibling when the page has no src or href attributes", async () => {
    const css = "body { background: rgb(1, 2, 3) }";
    const ok = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => new Response(css));
    vi.stubGlobal("fetch", ok);
    render({ html: '<html><head><style>@import "theme.css";</style></head><body>hi</body></html>' });
    await flush();
    expect(ok).toHaveBeenCalledTimes(1);
    expect(String(ok.mock.calls[0]?.[0])).toContain(encodeURIComponent("/w/theme.css"));
    expect(frame()?.getAttribute("srcdoc")).toContain("background: rgb(1, 2, 3)");
  });
});

describe("HtmlPreview script notice and custom sandbox", () => {
  it("shows a one-click enable banner only when executable scripts are blocked", async () => {
    render({ html: '<html><body><script type="application/json">{"a":1}</script><div>static</div></body></html>' });
    await flush();
    expect(host.querySelector('[data-testid="html-scripts-blocked-banner"]')).toBeNull();

    render({ html: "<html><body><div id='root'></div><script>window.boot = true;</script></body></html>" });
    await flush();
    const banner = host.querySelector('[data-testid="html-scripts-blocked-banner"]');
    expect(banner).not.toBeNull();
    const before = frame()!;
    expect(before.getAttribute("sandbox")).not.toContain("allow-scripts");
    expect(before.getAttribute("srcdoc")).toContain("script-src 'none'");

    const enableBtn = banner!.querySelector("button")!;
    expect(enableBtn.textContent?.trim()).toBe(t("session-files-htmlpreview.enable_scripts"));
    await act(async () => enableBtn.click());
    await flush();

    expect(host.querySelector('[data-testid="html-scripts-blocked-banner"]')).toBeNull();
    const after = frame()!;
    expect(after).not.toBe(before);
    expect(after.getAttribute("sandbox")).toContain("allow-scripts");
    expect(after.getAttribute("sandbox")).not.toContain("allow-same-origin");
    expect(after.getAttribute("srcdoc")).toContain("script-src 'unsafe-inline' 'unsafe-eval'");
  });

  it("supports custom sandbox callback, referrerPolicy, and onReload handler", async () => {
    const onReload = vi.fn();
    act(() =>
      root.render(
        <HtmlPreview
          html="<html><body>hi</body></html>"
          title="tab"
          mid="m1"
          path="/w/tab.html"
          sandbox={(p) => `${p.scripts ? "allow-scripts " : ""}allow-top-navigation-by-user-activation`}
          referrerPolicy="no-referrer"
          onReload={onReload}
        />,
      ),
    );
    await flush();
    expect(frame()?.getAttribute("sandbox")).toBe("allow-top-navigation-by-user-activation");
    expect(frame()?.getAttribute("referrerpolicy")).toBe("no-referrer");
    const reload = host.querySelector(`button[aria-label="${t("session-files-htmlpreview.reload")}"]`) as HTMLButtonElement;
    await act(async () => reload.click());
    expect(onReload).toHaveBeenCalledTimes(1);
  });
});

describe("HtmlPreview same-document #hash links", () => {
  it("rewrites static #hash links to about:srcdoc#... with target=_self when scripts are off", () => {
    const raw = `<!doctype html><html><body>
      <a id="hash" href="#sec-2">Jump</a>
      <a id="self-hash" href="#sec-2" target="_self">Self jump</a>
      <a id="srcdoc-hash" href="about:srcdoc#sec-3">Srcdoc jump</a>
      <a id="explicit" href="#sec-2" target="_blank">Explicit blank</a>
      <a id="ext" href="https://example.com#sec-2">External</a>
      <map name="m"><area id="area-hash" href="#sec-2"></map>
      <svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">
        <a id="svg-hash" xlink:href="#sec-2"><rect width="10" height="10"/></a>
      </svg>
    </body></html>`;
    const out = previewDocument(raw, { scripts: false, network: false });
    const doc = new DOMParser().parseFromString(out, "text/html");

    expect(doc.getElementById("hash")?.getAttribute("href")).toBe("about:srcdoc#sec-2");
    expect(doc.getElementById("hash")?.getAttribute("target")).toBe("_self");
    expect(doc.getElementById("self-hash")?.getAttribute("href")).toBe("about:srcdoc#sec-2");
    expect(doc.getElementById("self-hash")?.getAttribute("target")).toBe("_self");
    expect(doc.getElementById("srcdoc-hash")?.getAttribute("href")).toBe("about:srcdoc#sec-3");
    expect(doc.getElementById("srcdoc-hash")?.getAttribute("target")).toBe("_self");
    expect(doc.getElementById("area-hash")?.getAttribute("href")).toBe("about:srcdoc#sec-2");
    expect(doc.getElementById("area-hash")?.getAttribute("target")).toBe("_self");
    expect(doc.getElementById("svg-hash")?.getAttribute("href")).toBe("about:srcdoc#sec-2");
    expect(doc.getElementById("svg-hash")?.getAttribute("xlink:href")).toBeNull();
    expect(doc.getElementById("svg-hash")?.getAttribute("target")).toBe("_self");
    expect(doc.getElementById("explicit")?.getAttribute("href")).toBe("#sec-2");
    expect(doc.getElementById("explicit")?.getAttribute("target")).toBe("_blank");
    expect(doc.getElementById("ext")?.getAttribute("href")).toBe("https://example.com#sec-2");
    expect(doc.getElementById("ext")?.hasAttribute("target")).toBe(false);
  });

  it("keeps fragments relative to an explicit external base with scripts off", () => {
    const out = previewDocument('<base href="https://example.com/docs/"><a href="#section">Docs</a><a href="about:srcdoc#here">Here</a>', { scripts: false, network: false });
    const [docs, here] = new DOMParser().parseFromString(out, "text/html").links;
    expect(docs.href).toBe("https://example.com/docs/#section");
    expect(docs.hasAttribute("target")).toBe(false);
    expect(here.target).toBe("_self");
  });

  it("navigates dynamically inserted #hash links when scripts are enabled without mutating link attributes", () => {
    const out = previewDocument("<!doctype html><html><body></body></html>", { scripts: true, network: false });
    const match = /<script>([\s\S]*?)<\/script>/.exec(out);
    expect(match).not.toBeNull();

    const listeners = new Map<string, EventListener[]>();
    const fakeLocation = { assign: vi.fn() };
    const fakeWin = {
      addEventListener(type: string, fn: EventListener) {
        listeners.set(type, [...(listeners.get(type) ?? []), fn]);
      },
    };
    const sandboxDoc = document.implementation.createHTMLDocument("preview");
    const runShim = new Function("window", "document", "location", match![1]) as (
      win: typeof fakeWin,
      doc: Document,
      loc: typeof fakeLocation,
    ) => void;
    runShim(fakeWin, sandboxDoc, fakeLocation);

    sandboxDoc.body.innerHTML = `
      <a id="dyn-hash" href="#graph"><span id="dyn-label">Graph</span></a>
      <a id="dyn-srcdoc" href="about:srcdoc#proof">Proof</a>
      <a id="dyn-explicit" href="#keep-blank" target="_blank">Blank</a>
      <a id="dyn-ext" href="https://example.com">External</a>
      <map name="m"><area id="dyn-area" href="#region"></map>
      <svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">
        <a id="dyn-svg" xlink:href="#node"><rect id="dyn-rect" width="10" height="10"/></a>
      </svg>
    `;

    const click = (el: Element, init: MouseEventInit = {}) => {
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, ...init });
      el.dispatchEvent(ev);
      for (const fn of listeners.get("click") ?? []) fn(ev);
      return ev;
    };

    // Modifier clicks are not intercepted.
    const dynHash = sandboxDoc.getElementById("dyn-hash")!;
    expect(click(sandboxDoc.getElementById("dyn-label")!, { ctrlKey: true }).defaultPrevented).toBe(false);
    expect(fakeLocation.assign).not.toHaveBeenCalled();

    // Plain left-click intercepts navigation and navigates without mutating href or target.
    expect(click(sandboxDoc.getElementById("dyn-label")!).defaultPrevented).toBe(true);
    expect(fakeLocation.assign).toHaveBeenLastCalledWith("about:srcdoc#graph");
    expect(dynHash.getAttribute("href")).toBe("#graph");
    expect(dynHash.hasAttribute("target")).toBe(false);

    // Reusing the same element for an external URL falls through cleanly to <base target="_blank">.
    dynHash.setAttribute("href", "https://example.com/out");
    expect(click(dynHash).defaultPrevented).toBe(false);
    expect(dynHash.hasAttribute("target")).toBe(false);

    // about:srcdoc#..., <area>, and SVG <a xlink:href="#..."> all navigate in-frame.
    expect(click(sandboxDoc.getElementById("dyn-srcdoc")!).defaultPrevented).toBe(true);
    expect(fakeLocation.assign).toHaveBeenLastCalledWith("about:srcdoc#proof");

    expect(click(sandboxDoc.getElementById("dyn-area")!).defaultPrevented).toBe(true);
    expect(fakeLocation.assign).toHaveBeenLastCalledWith("about:srcdoc#region");

    expect(click(sandboxDoc.getElementById("dyn-rect")!).defaultPrevented).toBe(true);
    expect(fakeLocation.assign).toHaveBeenLastCalledWith("about:srcdoc#node");

    // A base added after the shim runs changes bare fragments, but not absolute srcdoc links.
    sandboxDoc.head.innerHTML = '<base href="https://example.com/docs/">';
    dynHash.setAttribute("href", "#section");
    expect(click(dynHash).defaultPrevented).toBe(false);
    expect(click(sandboxDoc.getElementById("dyn-srcdoc")!).defaultPrevented).toBe(true);
    sandboxDoc.head.innerHTML = '<base href="about:srcdoc#old">';
    for (const fragment of ["#", "#ToP", "#caf%C3%A9", "#café"]) {
      dynHash.setAttribute("href", fragment);
      fakeLocation.assign.mockClear();
      click(dynHash);
      click(dynHash);
      const url = "about:srcdoc" + fragment;
      expect(fakeLocation.assign.mock.calls).toEqual([[url], [url]]);
    }

    // Explicit target="_blank" and external links are not intercepted.
    expect(click(sandboxDoc.getElementById("dyn-explicit")!).defaultPrevented).toBe(false);
    expect(click(sandboxDoc.getElementById("dyn-ext")!).defaultPrevented).toBe(false);
  });
});

describe("HtmlPreview with scripts and network on", () => {
  it("reads again inside the page's and the conversation's folders, sending them as within", async () => {
    const page = '<html><head><link rel="stylesheet" href="../css/x.css"><link rel="stylesheet" href="../../notes/a.css"></head><body>hi</body></html>';
    const answer = (url: string) => new Response(url.includes("x.css") ? "h1 { color: blue }" : "p { color: red }",
                                                 { headers: { "Content-Type": "text/css" } });
    let held: (() => void) | null = null;
    const fetched = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (!url.includes("within=")) return Promise.resolve(answer(url));
      return new Promise<Response>((resolve) => { held = () => resolve(answer(url)); });
    });
    vi.stubGlobal("fetch", fetched);
    act(() => root.render(<HtmlPreview html={page} title="page" mid="m1" path="/home/user/project/site/index.html"
                                       cwd="/home/user/project" home="/home/user" />));
    const settle = async (done: () => boolean) => {
      for (let i = 0; i < 50 && !done(); i++) await flush();
    };
    await settle(() => frame() !== null);
    expect(fetched).toHaveBeenCalledTimes(2); // both switches off: read as before
    expect(fetched.mock.calls.every(([u]) => !String(u).includes("within="))).toBe(true);
    const chip = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === t(label))!;
    await act(async () => chip("session-files-htmlpreview.scripts").click());
    await flush();
    expect(fetched).toHaveBeenCalledTimes(2); // scripts alone: nothing read again
    const added: string[] = [];
    const watch = new MutationObserver((records) => {
      for (const r of records) for (const n of r.addedNodes) if (n instanceof HTMLIFrameElement) added.push(n.getAttribute("srcdoc") ?? "");
    });
    watch.observe(host, { childList: true, subtree: true });
    await act(async () => chip("session-files-htmlpreview.network").click());
    await settle(() => held !== null);
    watch.disconnect();
    expect(added, "the page read in with the switches off was shown with both on").toEqual([]);
    expect(frame()).toBeNull();
    const again = fetched.mock.calls.slice(2).map(([u]) => String(u));
    expect(again).toHaveLength(1); // the style sheet outside both folders is never asked for
    expect(again[0]).toContain(encodeURIComponent("/home/user/project/css/x.css"));
    expect(again[0]).toContain(`&within=${encodeURIComponent("/home/user/project/site")}&within=${encodeURIComponent("/home/user/project")}`);
    await act(async () => held!());
    await settle(() => frame() !== null);
    expect(frame()?.getAttribute("srcdoc")).toContain("color: blue");
    expect(frame()?.getAttribute("srcdoc")).toContain('href="../../notes/a.css"');
    expect(host.textContent).toContain(t("session-files-htmlpreview.missing", { count: 1 }));
  });

  it("reads a file again without within, on purpose, when the computer cannot confine the read", async () => {
    const page = '<html><head><link rel="stylesheet" href="../css/x.css"></head><body>hi</body></html>';
    const fetched = vi.fn(async (input: RequestInfo | URL) => String(input).includes("within=")
      ? new Response(JSON.stringify({ error: "needs a redeploy", code: "node_outdated" }), { status: 409, headers: { "Content-Type": "application/json" } })
      : new Response("h1 { color: green }", { headers: { "Content-Type": "text/css" } }));
    vi.stubGlobal("fetch", fetched);
    act(() => root.render(<HtmlPreview html={page} title="page" mid="m1" path="/home/user/project/site/index.html"
                                       cwd="/home/user/project" home="/home/user" />));
    const chip = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === t(label))!;
    await act(async () => chip("session-files-htmlpreview.scripts").click());
    await act(async () => chip("session-files-htmlpreview.network").click());
    for (let i = 0; i < 50 && !frame()?.getAttribute("srcdoc")?.includes("green"); i++) await flush();
    const urls = fetched.mock.calls.map(([u]) => String(u)).filter((u) => u.includes("x.css"));
    expect(urls.slice(-2).map((u) => u.includes("within="))).toEqual([true, false]);
    expect(frame()?.getAttribute("srcdoc")).toContain("color: green");
  });
});
