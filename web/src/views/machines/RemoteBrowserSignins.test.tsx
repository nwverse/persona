// @vitest-environment jsdom
// Remote browser profiles remain reachable when the assistant browser extension is off and the hub omits the machine's
// browser object: the management page mounts Browser sign-ins from the capability alone, skips the assistant profile,
// and loads the strict remote profile without ever calling the legacy assistant cookie route.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import type { Machine } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const kept = new Map<string, string>();
  g.localStorage = {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => void kept.set(k, v),
    removeItem: (k: string) => void kept.delete(k),
  };
});

const fake = vi.hoisted(() => ({ machines: [] as Machine[] }));
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: true, machines: fake.machines }),
  };
});

const { MachineDetail } = await import("./MachineDetail");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Seen = { method: string; path: string; search: string };
const legacyPath = "/api/v1/machines/mac/browser/cookies";
const strictPath = "/api/v1/machines/mac/browser/profiles/remote_strict/cookies";
const privatePath = "/api/v1/machines/mac/browser/profiles/remote_private_allowed/cookies";
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;
let seen: Seen[] = [];
let scrollIntoView: ReturnType<typeof vi.fn>;
const browserInfo = { enabled: true, installed: true, set_up: true, ready: true, version: "0.6.2", imported: false, analytics: "off" };

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const select = () => host.querySelector<HTMLSelectElement>("select[data-browser-logins-profile-select]");
const optionValues = () => [...(select()?.options ?? [])].map((o) => o.value);

function serveBrowser(browser = browserInfo) {
  seen = [];
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://hub");
    const method = init?.method ?? "GET";
    seen.push({ method, path: url.pathname, search: url.search });
    if (url.pathname === strictPath) return Promise.resolve(json({ sites: [{ domain: "strict.example", count: 2 }] }));
    if (url.pathname === privatePath) return Promise.resolve(json({ sites: [{ domain: "private.example", count: 1 }] }));
    if (url.pathname === legacyPath) return Promise.resolve(json({ sites: [{ domain: "assistant.example", count: 1 }] }));
    if (url.pathname === "/api/v1/machines/mac/browser") return Promise.resolve(json(browser));
    if (url.pathname.endsWith("/launchers")) return Promise.resolve(json({ launchers: [] }));
    if (url.pathname.includes("/execution/health")) return Promise.resolve(json({ records: [] }));
    return Promise.resolve(json({}));
  }));
}

beforeEach(async () => {
  await initI18n("en");
  setToken("mock");
  scrollIntoView = vi.fn();
  Element.prototype.scrollIntoView = scrollIntoView as unknown as typeof Element.prototype.scrollIntoView;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  window.history.replaceState(null, "", "/");
  vi.unstubAllGlobals();
});

describe("MachineDetail remote browser sign-ins without the assistant browser", () => {
  it("mounts #browser-signins and defaults to remote_strict with only remote profiles", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true }];
    serveBrowser();
    window.history.replaceState(null, "", "/machines/mac/management");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("#browser-signins")).not.toBeNull();
    expect(host.querySelector('[data-testid="browser-section"]')).toBeNull();
    expect(optionValues()).toEqual(["remote_strict", "remote_private_allowed"]);
    expect(select()?.value).toBe("remote_strict");
    expect(host.querySelectorAll("[data-browser-logins-site]")).toHaveLength(1);
    expect(seen).toContainEqual({ method: "GET", path: strictPath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
    expect(seen.some((r) => r.method === "GET" && r.path === "/api/v1/machines/mac/browser")).toBe(false);
  });

  it("opens the hash-targeted strict profile and scrolls it into view", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true }];
    serveBrowser();
    window.history.replaceState(null, "", "/machines/mac/management#browser-signins=remote_strict");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("#browser-signins")).not.toBeNull();
    expect(select()?.value).toBe("remote_strict");
    expect(optionValues()).toEqual(["remote_strict", "remote_private_allowed"]);
    expect(scrollIntoView).toHaveBeenCalled();
    expect(seen).toContainEqual({ method: "GET", path: strictPath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
  });

  it("opens a hash-targeted private-network profile without falling back to the assistant route", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true }];
    serveBrowser();
    window.history.replaceState(null, "", "/machines/mac/management#browser-signins=remote_private_allowed");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(select()?.value).toBe("remote_private_allowed");
    expect(seen).toContainEqual({ method: "GET", path: privatePath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
  });

  it("hides the unavailable assistant profile when the browser exists but setup is not done", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true, browser: { ...browserInfo, set_up: false, ready: false } }];
    serveBrowser({ ...browserInfo, set_up: false, ready: false });
    window.history.replaceState(null, "", "/machines/mac/management");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("#browser-signins")).not.toBeNull();
    expect(optionValues()).toEqual(["remote_strict", "remote_private_allowed"]);
    expect(select()?.value).toBe("remote_strict");
    expect(seen).toContainEqual({ method: "GET", path: strictPath, search: "" });
    expect(seen.some((r) => r.path === legacyPath)).toBe(false);
  });

  it("keeps all three profiles with the assistant default when the browser is set up and remote profiles exist", async () => {
    fake.machines = [{ id: "mac", name: "Demo Mac", online: true, remote_browser_cookies: true, browser: browserInfo }];
    serveBrowser(browserInfo);
    window.history.replaceState(null, "", "/machines/mac/management");
    act(() => root.render(<MachineDetail mid="mac" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector('[data-testid="browser-section"]')).not.toBeNull();
    expect(optionValues()).toEqual(["", "remote_strict", "remote_private_allowed"]);
    expect(select()?.value).toBe("");
    expect(seen).toContainEqual({ method: "GET", path: legacyPath, search: "" });
    expect(seen.some((r) => r.path.startsWith("/api/v1/machines/mac/browser/profiles/"))).toBe(false);
  });
});
