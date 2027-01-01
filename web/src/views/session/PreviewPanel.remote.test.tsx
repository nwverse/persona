// @vitest-environment jsdom
// Remote URL browser mode of the preview panel: target machine + safe origin in the header, the explicit private
// network confirmation gate under the default hidden placement configuration (regular and compact viewports),
// blocked schemes/metadata, the blocked-navigation bar, URL-mode socket parameters, and coexistence with port mode.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

interface MockSocket {
  url: string;
  readyState: number;
  sent: string[];
  onopen: (() => void) | null;
  onmessage: ((ev: { data: string | ArrayBuffer }) => void) | null;
  onclose: (() => void) | null;
  open: () => void;
  message: (msg: Record<string, unknown>) => void;
}

const sockets = vi.hoisted(() => ({ list: [] as MockSocket[] }));
const capability = vi.hoisted(() => ({ remoteBrowserCookies: true as boolean | undefined }));
const machineCaps = vi.hoisted(() => ({ capabilities: undefined as string[] | undefined }));
const placementState = vi.hoisted(() => ({
  previewSignins: "hidden" as "hidden" | "pinned" | "more",
  previewPort: "pinned" as "pinned" | "more" | "hidden",
}));
let phoneScope = false;

// Default production placements: the optional link-routing picker and preview sign-ins entries are hidden.
// Only an explicit user override turns the preview sign-ins shortcut on.
vi.mock("../../lib/ui-placements-client", async (original) => {
  const real = await original<typeof import("../../lib/ui-placements-client")>();
  const baseline = [
    {
      scope: "global",
      region_id: "core/link-routing",
      entries: [{ id: "core/link-routing.choose-machine", visibility: "hidden", binding: { hosts: ["web"] } }],
    },
    {
      scope: "global",
      region_id: "core/files.preview-toolbar",
      entries: [
        { id: "core/files.preview-port", visibility: "pinned", binding: { hosts: ["web"] } },
        { id: "core/files.preview-signins", visibility: "hidden", binding: { hosts: ["web"] } },
      ],
    },
  ];
  const makePlacements = () => {
    const entries = [
      ...(placementState.previewSignins === "hidden" ? [] : [{ id: "core/files.preview-signins", visibility: placementState.previewSignins, binding: { hosts: ["web"] } }]),
      ...(placementState.previewPort === "pinned" ? [] : [{ id: "core/files.preview-port", visibility: placementState.previewPort, binding: { hosts: ["web"] } }]),
    ];
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "hub-1", manager_id: "default" },
        revision: "rev-1",
        baseline,
        overrides: entries.length === 0 ? [] : [{
          scope: "web:regular",
          region_id: "core/files.preview-toolbar",
          entries,
        }],
      },
      recommendation: {
        digest: "digest-1",
        baseline,
      },
    };
  };
  return { ...real, usePublicUIPlacements: () => makePlacements() };
});

vi.mock("../../lib/api", async (original) => {
  const real = await original<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn(async (path: string) => {
      if (path.includes("/preview/servers")) return { servers: [{ name: "web", port: 5173, listening: true }] };
      return {};
    }),
  };
});

vi.mock("../../lib/url-sign", async (original) => ({
  ...(await original<typeof import("../../lib/url-sign")>()),
  signSocketURL: vi.fn(async (url: string) => url),
}));
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const state = {
    ...real.getState(),
    sessions: {},
    get machines() {
      return [{
        id: "m1", name: "MacBook", online: true, preview_url: true,
        remote_browser_cookies: capability.remoteBrowserCookies,
        ...(machineCaps.capabilities ? { capabilities: machineCaps.capabilities } : {}),
      }];
    },
  };
  return { ...real, useStore: <T,>(select: (s: typeof state) => T): T => select(state) };
});

import { api, ApiError } from "../../lib/api";
import { t } from "../../i18n";
import { PreviewPanel } from "./PreviewPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

class RemoteSocket implements MockSocket {
  static OPEN = 1;
  readyState = 1;
  sent: string[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string | ArrayBuffer }) => void) | null = null;
  onclose: (() => void) | null = null;
  send = vi.fn((raw: string) => { this.sent.push(raw); });
  close = vi.fn(() => { this.readyState = 3; });
  constructor(public url: string) { sockets.list.push(this); }
  open() { this.readyState = 1; this.onopen?.(); }
  message(msg: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}

beforeEach(() => {
  sockets.list = [];
  phoneScope = false;
  capability.remoteBrowserCookies = true;
  machineCaps.capabilities = undefined;
  placementState.previewSignins = "hidden";
  placementState.previewPort = "pinned";
  vi.mocked(api).mockClear();
  window.history.replaceState(null, "", "/");
  sessionStorage.clear();
  localStorage.clear();
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() { return phoneScope && (query.includes("max-width: 639px") || query.includes("max-width: 1023px")); },
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }));
  vi.stubGlobal("ResizeObserver", class {
    constructor(private readonly cb: (entries: { contentRect: { width: number; height: number } }[]) => void) {}
    observe() { this.cb([{ contentRect: { width: 800, height: 600 } }]); }
    unobserve() {}
    disconnect() {}
  });
  vi.stubGlobal("WebSocket", RemoteSocket);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => await Promise.resolve());
};

const allowPrivateButton = () =>
  [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.allow_private")) as HTMLButtonElement | undefined;

describe("PreviewPanel remote URL mode", () => {
  it("shows the target machine and safe origin and opens the URL-mode stream", async () => {
    act(() => root.render(<PreviewPanel key="a" mid="m1" sid="s1" cwd="" url="https://example.com/docs?x=1#top" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    expect(host.textContent).toContain("MacBook");
    expect(host.textContent).toContain("https://example.com");
    expect(host.textContent).not.toContain("?x=1");
    expect(sockets.list.length).toBeGreaterThan(0);
    const u = new URL(sockets.list[0].url);
    expect(u.pathname).toBe("/api/v1/machines/m1/preview/connect");
    expect(u.searchParams.get("url")).toBe("https://example.com/docs?x=1#top");
    expect(u.searchParams.get("allow_private_network")).toBeNull();
    expect(u.searchParams.get("port")).toBeNull();
  });

  it("blocks metadata and unsafe schemes without opening a socket", async () => {
    act(() => root.render(<PreviewPanel key="b" mid="m1" sid="s1" cwd="" url="http://169.254.169.254/latest/meta-data/" onClose={() => {}} />));
    await flush();
    expect(host.textContent).toContain(t("preview.blocked_metadata"));
    expect(allowPrivateButton()).toBeUndefined();
    expect(sockets.list).toHaveLength(0);

    act(() => root.render(<PreviewPanel key="c" mid="m1" sid="s1" cwd="" url="file:///etc/passwd" onClose={() => {}} />));
    await flush();
    expect(host.textContent).toContain(t("preview.blocked_invalid"));
    expect(allowPrivateButton()).toBeUndefined();
    expect(sockets.list).toHaveLength(0);
  });

  it.each(["regular", "compact"] as const)("renders the private-network confirmation under the default hidden placement in a %s viewport and reconnects with allow_private_network=1", async (scope) => {
    phoneScope = scope === "compact";
    act(() => root.render(<PreviewPanel key={`d-${scope}`} mid="m1" sid="s1" cwd="" url="http://127.0.0.1:8080/admin" onClose={() => {}} />));
    await flush();
    expect(host.textContent).toContain(t("preview.private_confirm_title"));
    expect(sockets.list).toHaveLength(0);

    const allow = allowPrivateButton();
    expect(allow).toBeTruthy();
    if (!allow) throw new Error("missing allow private network button");
    await act(async () => allow.click());
    await flush();
    expect(sockets.list.length).toBeGreaterThan(0);
    expect(new URL(sockets.list[0].url).searchParams.get("allow_private_network")).toBe("1");
  });

  it("opens a private address directly when the owner already confirmed", async () => {
    act(() => root.render(<PreviewPanel key="e" mid="m1" sid="s1" cwd="" url="http://127.0.0.1:8080/admin" allowPrivateNetwork onClose={() => {}} />));
    await flush();
    expect(sockets.list.length).toBeGreaterThan(0);
    expect(new URL(sockets.list[0].url).searchParams.get("allow_private_network")).toBe("1");
  });

  it("offers the private-network confirmation on a blocked navigation under the default hidden placement", async () => {
    act(() => root.render(<PreviewPanel key="f" mid="m1" sid="s1" cwd="" url="https://example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    expect(sockets.list).toHaveLength(1);
    const first = sockets.list[0];
    await act(async () => {
      first.open();
      first.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      first.message({ t: "blocked", code: "link_private_network_blocked", error: "private", host: "10.0.0.5", url: "http://10.0.0.5/admin" });
    });
    await flush();
    expect(host.textContent).toContain(t("preview.blocked_private"));
    expect(new URL(first.url).searchParams.get("allow_private_network")).toBeNull();

    const allow = allowPrivateButton();
    expect(allow).toBeTruthy();
    if (!allow) throw new Error("missing allow private network button");
    await act(async () => allow.click());
    await flush();
    expect(sockets.list).toHaveLength(2);
    const second = sockets.list[1];
    expect(new URL(second.url).searchParams.get("allow_private_network")).toBe("1");
    await act(async () => {
      second.open();
      second.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
    });
    await flush();
    const nav = second.sent.map((raw) => JSON.parse(raw) as Record<string, unknown>).find((m) => m.t === "nav");
    expect(nav?.url).toBe("http://10.0.0.5/admin");
  });

  it.each(["policy error", "private page URL"])("offers the reconnect confirmation after %s under the default hidden placement and recovers with allow_private_network=1", async (trigger) => {
    act(() => root.render(<PreviewPanel key={`reconnect-${trigger}`} mid="m1" sid="s1" cwd="" url="https://example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    expect(sockets.list).toHaveLength(1);
    const first = sockets.list[0];
    await act(async () => {
      first.open();
      first.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      if (trigger === "policy error") {
        first.message({ t: "error", code: "link_private_network_blocked", error: "private or local network" });
      } else {
        first.message({ t: "page", url: "http://10.0.0.5/admin", title: "Private", loading: false, back: false, forward: false });
        first.message({ t: "error", code: "failed", error: "private or local network" });
      }
    });
    await flush();
    expect(host.textContent).toContain(t("preview.blocked_private"));
    expect(sockets.list).toHaveLength(1);

    const allow = allowPrivateButton();
    expect(allow).toBeTruthy();
    if (!allow) throw new Error("missing allow private network button");
    await act(async () => allow.click());
    await flush();
    expect(sockets.list).toHaveLength(2);
    const second = sockets.list[1];
    const reopened = new URL(second.url);
    expect(reopened.searchParams.get("url")).toBe(trigger === "private page URL" ? "http://10.0.0.5/admin" : "https://example.com/start");
    expect(reopened.searchParams.get("allow_private_network")).toBe("1");

    await act(async () => {
      second.open();
      second.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
    });
    await flush();
    const sentTypes = second.sent.map((raw) => (JSON.parse(raw) as { t?: string }).t);
    expect(sentTypes).toContain("features");
    expect(allowPrivateButton()).toBeUndefined();
    expect(host.textContent).not.toContain(t("preview.open_failed"));
  });

  it("reopens the confirmed private page URL on manual retry instead of the initial public URL", async () => {
    act(() => root.render(<PreviewPanel key="manual-retry-private" mid="m1" sid="s1" cwd="" url="https://example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    expect(sockets.list).toHaveLength(1);
    const first = sockets.list[0];
    await act(async () => {
      first.open();
      first.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      first.message({ t: "blocked", code: "link_private_network_blocked", error: "private", host: "10.0.0.5", url: "http://10.0.0.5/admin" });
    });
    await flush();
    const allow = allowPrivateButton();
    expect(allow).toBeTruthy();
    if (!allow) throw new Error("missing allow private network button");
    await act(async () => allow.click());
    await flush();
    expect(sockets.list).toHaveLength(2);
    const second = sockets.list[1];
    expect(new URL(second.url).searchParams.get("allow_private_network")).toBe("1");
    await act(async () => {
      second.open();
      second.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      second.message({ t: "page", url: "http://10.0.0.5/admin", title: "Private", loading: false, back: false, forward: false });
      second.message({ t: "error", code: "failed", error: "stream dropped" });
    });
    await flush();
    const retry = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.retry")) as HTMLButtonElement | undefined;
    expect(retry).toBeTruthy();
    if (!retry) throw new Error("missing retry button");
    await act(async () => retry.click());
    await flush();
    expect(sockets.list).toHaveLength(3);
    const third = new URL(sockets.list[2].url);
    expect(third.searchParams.get("url")).toBe("http://10.0.0.5/admin");
    expect(third.searchParams.get("allow_private_network")).toBe("1");
    expect(allowPrivateButton()).toBeUndefined();
  });

  it("offers the private-network reconnect confirmation when the hub refuses a public domain resolved to a private address with an error frame", async () => {
    act(() => root.render(<PreviewPanel key="pub-private" mid="m1" sid="s1" cwd="" url="https://docs.example.com/guide" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    expect(sockets.list).toHaveLength(1);
    const first = sockets.list[0];
    // The hub upgrades the WebSocket and immediately sends the structured refusal frame, then closes cleanly.
    await act(async () => {
      first.open();
      first.message({ t: "error", code: "link_private_network_blocked", error: "private or local network addresses require explicit confirmation" });
      first.onclose?.();
    });
    await flush();
    expect(host.textContent).toContain(t("preview.private_confirm_title"));

    const allow = allowPrivateButton();
    expect(allow).toBeTruthy();
    if (!allow) throw new Error("missing allow private network button");
    await act(async () => allow.click());
    await flush();
    expect(sockets.list).toHaveLength(2);
    const second = sockets.list[1];
    const reopened = new URL(second.url);
    expect(reopened.searchParams.get("url")).toBe("https://docs.example.com/guide");
    expect(reopened.searchParams.get("allow_private_network")).toBe("1");
    await act(async () => {
      second.open();
      second.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
    });
    await flush();
    expect(allowPrivateButton()).toBeUndefined();
    expect(host.textContent).not.toContain(t("preview.open_failed"));
    const sentTypes = second.sent.map((raw) => (JSON.parse(raw) as { t?: string }).t);
    expect(sentTypes).toContain("features");
  });

  it("hides the browser sign-ins entry under default production placements", async () => {
    capability.remoteBrowserCookies = true;
    placementState.previewSignins = "hidden";
    act(() => root.render(<PreviewPanel key="signins-default-hidden" mid="m1" sid="s1" cwd="" url="https://example.com/a" onClose={() => {}} />));
    await flush();
    expect(host.querySelector('[data-testid="preview-browser-signins"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/files.preview-signins"]')).toBeNull();
  });

  it("hides the browser sign-ins entry in the header and overflow menu when the machine does not advertise remote browser cookies", async () => {
    capability.remoteBrowserCookies = false;
    placementState.previewSignins = "pinned";
    act(() => root.render(<PreviewPanel key="signins-missing" mid="m1" sid="s1" cwd="" url="https://example.com/a" onClose={() => {}} />));
    await flush();
    expect(host.querySelector('[data-testid="preview-browser-signins"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/files.preview-signins"]')).toBeNull();
    placementState.previewSignins = "more";
    act(() => root.render(<PreviewPanel key="signins-missing-more" mid="m1" sid="s1" cwd="" url="https://example.com/a" onClose={() => {}} />));
    await flush();
    expect(host.querySelector('[data-testid="preview-browser-signins"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/files.preview-signins"]')).toBeNull();
    expect(host.querySelector(`button[aria-label="${t("preview.more")}"]`)).toBeNull();
  });

  it("hides the browser sign-ins entry outside remote URL mode", async () => {
    capability.remoteBrowserCookies = true;
    placementState.previewSignins = "pinned";
    act(() => root.render(<PreviewPanel key="signins-port" mid="m1" sid="s1" cwd="" port={5173} path="/app" onClose={() => {}} />));
    await flush();
    expect(host.querySelector('[data-testid="preview-browser-signins"]')).toBeNull();
  });

  it("opens the machine's browser sign-ins preselected to the strict remote profile when enabled by a user override", async () => {
    capability.remoteBrowserCookies = true;
    placementState.previewSignins = "pinned";
    let closed = 0;
    act(() => root.render(<PreviewPanel key="signins-strict" mid="m1" sid="s1" cwd="" url="https://example.com/a" onClose={() => { closed++; }} />));
    await flush();
    const entry = host.querySelector<HTMLButtonElement>('[data-testid="preview-browser-signins"]');
    expect(entry).toBeTruthy();
    expect(entry?.closest('[data-ui-placement="core/files.preview-signins"]')).not.toBeNull();
    expect(entry?.getAttribute("aria-label")).toBe(t("machines-browserlogins.title"));
    act(() => entry!.click());
    await flush();
    expect(closed).toBe(1);
    expect(location.pathname).toBe("/machines/m1/management");
    expect(location.hash).toBe("#browser-signins=remote_strict");
  });

  it("opens the machine's browser sign-ins preselected to the private-network profile when enabled by a user override", async () => {
    capability.remoteBrowserCookies = true;
    placementState.previewSignins = "pinned";
    act(() => root.render(<PreviewPanel key="signins-private" mid="m1" sid="s1" cwd="" url="http://127.0.0.1:8080/app" allowPrivateNetwork onClose={() => {}} />));
    await flush();
    const entry = host.querySelector<HTMLButtonElement>('[data-testid="preview-browser-signins"]');
    expect(entry).toBeTruthy();
    expect(entry?.closest('[data-ui-placement="core/files.preview-signins"]')).not.toBeNull();
    act(() => entry!.click());
    await flush();
    expect(location.pathname).toBe("/machines/m1/management");
    expect(location.hash).toBe("#browser-signins=remote_private_allowed");
  });

  it("renders the browser sign-ins entry in the overflow menu when placed in more and navigates from its row", async () => {
    capability.remoteBrowserCookies = true;
    placementState.previewSignins = "more";
    let closed = 0;
    act(() => root.render(<PreviewPanel key="signins-more" mid="m1" sid="s1" cwd="" url="http://127.0.0.1:8080/app" allowPrivateNetwork onClose={() => { closed++; }} />));
    await flush();
    expect(host.querySelector('[data-testid="preview-browser-signins"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/files.preview-signins"]')).not.toBeNull();
    const trigger = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("preview.more")}"]`);
    expect(trigger).not.toBeNull();
    expect(host.textContent).not.toContain(t("machines-browserlogins.title"));
    act(() => trigger!.click());
    await flush();
    const item = [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')]
      .find((el) => el.textContent?.includes(t("machines-browserlogins.title")));
    expect(item).toBeTruthy();
    act(() => item!.click());
    await flush();
    expect(closed).toBe(1);
    expect(location.pathname).toBe("/machines/m1/management");
    expect(location.hash).toBe("#browser-signins=remote_private_allowed");
  });

  it("shows the overflow trigger when either previewPort or previewSignins is placed in more", async () => {
    capability.remoteBrowserCookies = true;
    placementState.previewSignins = "hidden";
    placementState.previewPort = "more";
    act(() => root.render(<PreviewPanel key="more-port" mid="m1" sid="s1" cwd="" url="https://example.com/a" onClose={() => {}} />));
    await flush();
    expect(host.querySelector('[data-ui-placement="core/files.preview-port"]')).not.toBeNull();
    expect(host.querySelector(`button[aria-label="${t("preview.servers")}"]`)).not.toBeNull();

    placementState.previewPort = "hidden";
    placementState.previewSignins = "more";
    act(() => root.render(<PreviewPanel key="more-signins" mid="m1" sid="s1" cwd="" url="https://example.com/a" onClose={() => {}} />));
    await flush();
    expect(host.querySelector('[data-ui-placement="core/files.preview-port"]')).toBeNull();
    expect(host.querySelector(`button[aria-label="${t("preview.more")}"]`)).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/files.preview-signins"]')).not.toBeNull();
  });

  it("shows one overflow trigger and only the sign-ins row when previewPort and previewSignins are both more in remote mode", async () => {
    capability.remoteBrowserCookies = true;
    placementState.previewSignins = "more";
    placementState.previewPort = "more";
    act(() => root.render(<PreviewPanel key="both-more" mid="m1" sid="s1" cwd="" url="https://example.com/a" onClose={() => {}} />));
    await flush();
    const triggers = [...host.querySelectorAll<HTMLButtonElement>("button")].filter((b) => {
      const label = b.getAttribute("aria-label");
      return label === t("preview.servers") || label === t("preview.more");
    });
    expect(triggers).toHaveLength(1);
    act(() => triggers[0]!.click());
    await flush();
    const rows = [...document.body.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(rows.map((r) => r.textContent?.trim())).toEqual([t("machines-browserlogins.title")]);
    expect(document.body.textContent).not.toContain(t("preview.other_port"));
  });

  it("keeps the port/path preview mode alongside URL mode", async () => {
    act(() => root.render(<PreviewPanel key="g" mid="m1" sid="s1" cwd="" port={5173} path="/app" onClose={() => {}} />));
    await flush();
    expect(sockets.list.length).toBeGreaterThan(0);
    const portURL = new URL(sockets.list[0].url);
    expect(portURL.searchParams.get("port")).toBe("5173");
    expect(portURL.searchParams.get("path")).toBe("/app");
    expect(portURL.searchParams.get("url")).toBeNull();

    const before = sockets.list.length;
    act(() => root.render(<PreviewPanel key="h" mid="m1" sid="s1" cwd="" url="https://example.com/app" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    expect(sockets.list.length).toBeGreaterThan(before);
    const urlURL = new URL(sockets.list[before].url);
    expect(urlURL.searchParams.get("url")).toBe("https://example.com/app");
    expect(urlURL.searchParams.get("port")).toBeNull();
    expect(urlURL.searchParams.get("path")).toBeNull();
  });

  it("offers one-click real-browser handoff on a blocked custom app scheme and posts open-url with the http(s) origin", async () => {
    act(() => root.render(<PreviewPanel key="handoff-blocked" mid="m1" sid="s1" cwd="" url="https://docs.example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    const first = sockets.list[0];
    await act(async () => {
      first.open();
      first.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      first.message({
        t: "blocked", code: "link_url_invalid", error: "invalid link URL", host: "applink",
        url: "lark://applink/client/open?url=https%3A%2F%2Fexample.com",
        handoff_eligible: true, handoff_reason: "custom_scheme", handoff_url: "https://docs.example.com/start",
      });
    });
    await flush();
    const bar = host.querySelector('[data-preview-bar="blocked"]');
    expect(bar?.getAttribute("data-preview-handoff-reason")).toBe("custom_scheme");
    expect(bar?.getAttribute("data-preview-handoff-eligible")).toBe("true");
    expect(bar?.textContent).toContain(t("preview.handoff_custom_blocked"));
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.handoff_open_browser"));
    expect(button).toBeTruthy();
    await act(async () => button!.click());
    await flush();
    const call = vi.mocked(api).mock.calls.find(([path]) => String(path).includes("/open-url")) as
      [string, { method: string; json: { url: string; request_id: string } }] | undefined;
    expect(call?.[0]).toBe("/machines/m1/open-url");
    expect(call?.[1].method).toBe("POST");
    expect(call?.[1].json.url).toBe("https://docs.example.com/start");
    expect(call?.[1].json.request_id).toMatch(/^handoff_[0-9a-f]{24}$/);
    expect(Object.keys(call?.[1].json ?? {}).sort()).toEqual(["request_id", "url"]);
    expect(host.querySelector('[data-preview-handoff-status="opened"]')).not.toBeNull();
    expect(host.textContent).toContain(t("preview.handoff_opened"));
  });

  it("handles in-flight, error, retry and a fresh request_id per click", async () => {
    let rejectFirst: (error: unknown) => void = () => {};
    vi.mocked(api).mockImplementationOnce(() => new Promise((_, reject) => { rejectFirst = reject; }) as never);
    act(() => root.render(<PreviewPanel key="handoff-retry" mid="m1" sid="s1" cwd="" url="https://docs.example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    const socket = sockets.list[0];
    await act(async () => {
      socket.open();
      socket.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      socket.message({
        t: "blocked", code: "link_url_invalid", error: "invalid link URL",
        handoff_eligible: true, handoff_reason: "custom_scheme", handoff_url: "https://docs.example.com/start",
      });
    });
    await flush();
    const findButton = () => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.handoff_open_browser"));
    const button = findButton();
    expect(button).toBeTruthy();
    await act(async () => button!.click());
    await flush();
    expect(host.querySelector('[data-preview-handoff-status="sending"]')).not.toBeNull();
    const sendingButton = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.handoff_opening"));
    expect(sendingButton).toBeTruthy();
    expect((sendingButton as HTMLButtonElement).disabled).toBe(true);
    expect(vi.mocked(api).mock.calls.filter(([path]) => String(path).includes("/open-url"))).toHaveLength(1);

    await act(async () => { rejectFirst(new ApiError(503, "node offline", { code: "offline" })); });
    await flush();
    const alert = host.querySelector('[data-preview-handoff-status="error"] [role="alert"]');
    expect(alert?.textContent).toContain(t("preview.handoff_open_failed", { error: "" }).split(":")[0]!);

    const retry = findButton();
    expect(retry).toBeTruthy();
    await act(async () => retry!.click());
    await flush();
    const calls = vi.mocked(api).mock.calls.filter(([path]) => String(path).includes("/open-url")) as
      [string, { json: { url: string; request_id: string } }][];
    expect(calls).toHaveLength(2);
    expect(calls[0][1].json.request_id).not.toBe(calls[1][1].json.request_id);
    expect(calls[0][1].json.url).toBe("https://docs.example.com/start");
    expect(host.querySelector('[data-preview-handoff-status="opened"]')).not.toBeNull();
  });

  it("does not offer handoff for dangerous schemes or when handoff_url is not strict http(s)", async () => {
    act(() => root.render(<PreviewPanel key="handoff-danger" mid="m1" sid="s1" cwd="" url="https://docs.example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    const socket = sockets.list[0];
    await act(async () => {
      socket.open();
      socket.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      socket.message({ t: "blocked", code: "link_url_invalid", error: "invalid link URL", handoff_eligible: false, url: "javascript:alert(1)" });
    });
    await flush();
    expect(host.querySelector('[data-preview-bar="blocked"]')?.textContent).toContain(t("preview.blocked_invalid"));
    expect(host.querySelector("[data-preview-handoff-open]")).toBeNull();
    expect([...host.querySelectorAll("button")].some((b) => b.textContent?.trim() === t("preview.handoff_open_browser"))).toBe(false);

    await act(async () => {
      socket.message({
        t: "blocked", code: "link_url_invalid", error: "invalid link URL",
        handoff_eligible: true, handoff_reason: "custom_scheme", handoff_url: "lark://applink/client/open",
      });
    });
    await flush();
    expect(host.querySelector('[data-preview-handoff-eligible="false"]')).not.toBeNull();
    expect(host.querySelector("[data-preview-handoff-open]")).toBeNull();
    expect([...host.querySelectorAll("button")].some((b) => b.textContent?.trim() === t("preview.handoff_open_browser"))).toBe(false);

    await act(async () => {
      socket.message({
        t: "page", url: "https://applink.larkoffice.com/client/open", title: "App", loading: false, back: false, forward: false,
        handoff_reason: "app_link", handoff_url: "javascript:alert(1)", handoff_host: "applink.larkoffice.com",
      });
    });
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).toBeNull();
    expect(host.querySelector("[data-preview-handoff-open]")).toBeNull();
  });

  it("shows a dismissible non-blocking handoff banner for applink.larkoffice.com and opens it in the real browser", async () => {
    act(() => root.render(<PreviewPanel key="handoff-applink" mid="m1" sid="s1" cwd="" url="https://docs.example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    const socket = sockets.list[0];
    const applink = "https://applink.larkoffice.com/client/moments/detail?postId=7000000000000000001";
    await act(async () => {
      socket.open();
      socket.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      socket.message({
        t: "page", url: applink, title: "Lark", loading: false, back: false, forward: false,
        handoff_reason: "app_link", handoff_url: applink, handoff_host: "applink.larkoffice.com",
      });
    });
    await flush();
    expect(socket.sent.map((raw) => JSON.parse(raw) as Record<string, unknown>).some((m) => m.t === "nav" && m.url === applink)).toBe(false);
    const bar = host.querySelector('[data-preview-bar="handoff"]');
    expect(bar?.getAttribute("data-preview-handoff-reason")).toBe("app_link");
    expect(bar?.getAttribute("data-preview-handoff-host")).toBe("applink.larkoffice.com");
    expect(bar?.textContent).toContain(t("preview.handoff_app_link"));
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.handoff_open_browser"));
    expect(button).toBeTruthy();
    await act(async () => button!.click());
    await flush();
    const call = vi.mocked(api).mock.calls.find(([path]) => String(path).includes("/open-url")) as
      [string, { json: { url: string; request_id: string } }] | undefined;
    expect(call?.[1].json.url).toBe(applink);
    expect(call?.[1].json.request_id).toMatch(/^handoff_[0-9a-f]{24}$/);
    expect(host.querySelector('[data-preview-handoff-status="opened"]')).not.toBeNull();

    const dismiss = host.querySelector('[data-preview-bar="handoff"] button[aria-label="' + t("preview.dismiss") + '"]') as HTMLButtonElement | null;
    expect(dismiss).not.toBeNull();
    await act(async () => dismiss!.click());
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).toBeNull();
  });

  it("shows the sso_device_binding banner, clears it on a normal page, and hides the action on an older node", async () => {
    machineCaps.capabilities = ["preview_url_v1"];
    act(() => root.render(<PreviewPanel key="handoff-sso" mid="m1" sid="s1" cwd="" url="https://docs.example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    const socket = sockets.list[0];
    const sso = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=example";
    await act(async () => {
      socket.open();
      socket.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      socket.message({
        t: "page", url: sso, title: "Sign in", loading: false, back: false, forward: false,
        handoff_reason: "sso_device_binding", handoff_url: sso, handoff_host: "login.microsoftonline.com",
      });
    });
    await flush();
    const bar = host.querySelector('[data-preview-bar="handoff"]');
    expect(bar?.getAttribute("data-preview-handoff-reason")).toBe("sso_device_binding");
    expect(bar?.textContent).toContain(t("preview.handoff_sso_device_binding"));
    expect(host.querySelector("[data-preview-handoff-open]")).toBeNull();
    expect([...host.querySelectorAll("button")].some((b) => b.textContent?.trim() === t("preview.handoff_open_browser"))).toBe(false);

    machineCaps.capabilities = undefined;
    await act(async () => {
      socket.message({ t: "page", url: "https://docs.example.com/next", title: "Next", loading: false, back: false, forward: false });
    });
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).toBeNull();
  });

  it("keeps a dismissed handoff banner dismissed until navigation or a new blocked event changes context", async () => {
    act(() => root.render(<PreviewPanel key="handoff-dismiss" mid="m1" sid="s1" cwd="" url="https://docs.example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    const socket = sockets.list[0];
    const applink = "https://applink.larkoffice.com/client/moments/detail?postId=1";
    const feishu = "https://applink.feishu.cn/client/moments/detail?postId=1";
    const pageEvent = (url: string, hostname: string, reason = "app_link") => ({
      t: "page", url, title: "App", loading: false, back: false, forward: false,
      handoff_reason: reason, handoff_url: url, handoff_host: hostname,
    });
    const dismiss = () =>
      host.querySelector('[data-preview-bar="handoff"] button[aria-label="' + t("preview.dismiss") + '"]') as HTMLButtonElement | null;
    await act(async () => {
      socket.open();
      socket.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      socket.message(pageEvent(applink, "applink.larkoffice.com"));
    });
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).not.toBeNull();
    await act(async () => dismiss()!.click());
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).toBeNull();

    // Repeated page events for the same URL and host do not resurrect the dismissed banner.
    await act(async () => {
      socket.message(pageEvent(applink, "applink.larkoffice.com"));
      socket.message(pageEvent(applink, "applink.larkoffice.com"));
    });
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).toBeNull();

    // Leaving the handoff host resets the dismissal so a later visit can show the banner again.
    await act(async () => socket.message({ t: "page", url: "https://docs.example.com/next", title: "Next", loading: false, back: false, forward: false }));
    await flush();
    await act(async () => socket.message(pageEvent(applink, "applink.larkoffice.com")));
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).not.toBeNull();
    await act(async () => dismiss()!.click());
    await flush();

    // A different handoff host reappears even while the previous dismissal is remembered.
    await act(async () => socket.message(pageEvent(feishu, "applink.feishu.cn")));
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')?.getAttribute("data-preview-handoff-host")).toBe("applink.feishu.cn");
    await act(async () => dismiss()!.click());
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')).toBeNull();

    // A new blocked event clears the dismissal memory, so the same handoff page shows the banner again.
    await act(async () => socket.message({ t: "blocked", code: "link_url_invalid", error: "invalid link URL", url: "lark://applink/client/open" }));
    await flush();
    expect(host.querySelector('[data-preview-bar="blocked"]')).not.toBeNull();
    await act(async () => socket.message(pageEvent(feishu, "applink.feishu.cn")));
    await flush();
    expect(host.querySelector('[data-preview-bar="handoff"]')?.getAttribute("data-preview-handoff-host")).toBe("applink.feishu.cn");
  });

  it("forwards allow_private_network on open-url for an already authorized private preview", async () => {
    act(() => root.render(<PreviewPanel key="handoff-private-on" mid="m1" sid="s1" cwd="" url="http://10.0.0.5/admin" allowPrivateNetwork onClose={() => {}} />));
    await flush();
    const socket = sockets.list[0];
    expect(new URL(socket.url).searchParams.get("allow_private_network")).toBe("1");
    const applink = "https://applink.larkoffice.com/client/moments/detail?postId=2";
    await act(async () => {
      socket.open();
      socket.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      socket.message({
        t: "page", url: applink, title: "Lark", loading: false, back: false, forward: false,
        handoff_reason: "app_link", handoff_url: applink, handoff_host: "applink.larkoffice.com",
      });
    });
    await flush();
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.handoff_open_browser"));
    expect(button).toBeTruthy();
    await act(async () => button!.click());
    await flush();
    const call = vi.mocked(api).mock.calls.find(([path]) => String(path).includes("/open-url")) as
      [string, { json: { url: string; request_id: string; allow_private_network?: boolean } }] | undefined;
    expect(call?.[1].json.allow_private_network).toBe(true);
    expect(Object.keys(call?.[1].json ?? {}).sort()).toEqual(["allow_private_network", "request_id", "url"]);
  });

  it("keeps allow_private_network off on open-url when private access was not authorized", async () => {
    act(() => root.render(<PreviewPanel key="handoff-private-off" mid="m1" sid="s1" cwd="" url="https://docs.example.com/start" allowPrivateNetwork={false} onClose={() => {}} />));
    await flush();
    const socket = sockets.list[0];
    const applink = "https://applink.larkoffice.com/client/moments/detail?postId=3";
    await act(async () => {
      socket.open();
      socket.message({ t: "ready", browser: "Chrome 131", w: 800, h: 600 });
      socket.message({
        t: "page", url: applink, title: "Lark", loading: false, back: false, forward: false,
        handoff_reason: "app_link", handoff_url: applink, handoff_host: "applink.larkoffice.com",
      });
    });
    await flush();
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("preview.handoff_open_browser"));
    expect(button).toBeTruthy();
    await act(async () => button!.click());
    await flush();
    const call = vi.mocked(api).mock.calls.find(([path]) => String(path).includes("/open-url")) as
      [string, { json: Record<string, unknown> }] | undefined;
    expect(call?.[1].json).not.toHaveProperty("allow_private_network");
    expect(Object.keys(call?.[1].json ?? {}).sort()).toEqual(["request_id", "url"]);
  });
});
