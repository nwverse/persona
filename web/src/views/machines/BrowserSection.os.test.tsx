// @vitest-environment jsdom
// OS-aware copy in the machine page's Browser section (RFC #51834 Stage 5): Windows, Linux and unknown machines render
// no macOS-only phrases in any client language, while darwin keeps the existing macOS copy and first-run guidance.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
// api() reads the token from localStorage, which this jsdom has none of
vi.hoisted(() => {
  const kept = new Map<string, string>();
  const g = globalThis as unknown as { localStorage: Pick<Storage, "getItem" | "setItem" | "removeItem"> };
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
});

vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/atoms")>()),
  toast: () => {},
}));
// the sign-ins are their own component (and their own requests); only the browser section's copy is checked here
vi.mock("./BrowserLogins", () => ({ BrowserLogins: () => <div data-testid="browser-logins" /> }));

import { initI18n } from "../../i18n";
import type { MachineBrowser } from "../../lib/browser";
import { BrowserSection } from "./BrowserSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const LANGS = ["en", "zh-Hans", "ja"] as const;

// Phrases that only belong to macOS ego lite guidance (Mac, Apple notarization, Applications, Touch ID, keychain,
// Screen Sharing), in every client language. Written with escapes so this test file stays ASCII.
const MAC_ONLY: readonly RegExp[] = [
  /\bMac\b/i,
  /macOS/i,
  /Apple/i,
  /notari[sz]/i,
  /\bApplications\b/i,
  /\/Applications/,
  /Touch ID/i,
  /biometrickitd/i,
  /keychain/i,
  /Screen Sharing/i,
  /\u94a5\u5319\u4e32/, // keychain (zh-Hans)
  /\u89e6\u63a7\s*ID/, // Touch ID (zh-Hans)
  /\u516c\u8bc1/, // notarization (zh-Hans)
  /\u5e94\u7528\u7a0b\u5e8f/, // Applications (zh-Hans)
  /\u5c4f\u5e55\u5171\u4eab/, // Screen Sharing (zh-Hans)
  /\u30ad\u30fc\u30c1\u30a7\u30fc\u30f3/, // keychain (ja)
  /\u516c\u8a3c/, // notarization (ja)
  /\u30a2\u30d7\u30ea\u30b1\u30fc\u30b7\u30e7\u30f3/, // Applications (ja)
  /\u753b\u9762\u5171\u6709/, // Screen Sharing (ja)
];

// The generic unknown-OS allow copy per language, escaped so this test file stays ASCII.
const GENERIC_ALLOW: Record<(typeof LANGS)[number], string> = {
  en: "Let the assistant use this computer's browser",
  "zh-Hans": "\u5141\u8bb8\u52a9\u624b\u4f7f\u7528\u8fd9\u53f0\u7535\u8111\u7684\u6d4f\u89c8\u5668",
  ja: "\u30a2\u30b7\u30b9\u30bf\u30f3\u30c8\u306b\u3053\u306e\u30b3\u30f3\u30d4\u30e5\u30fc\u30bf\u30fc\u306e\u30d6\u30e9\u30a6\u30b6\u3092\u4f7f\u308f\u305b\u308b",
};

let state: MachineBrowser = { enabled: false };
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const path = String(input).split("?")[0]!;
  const method = init?.method ?? "GET";
  if (path === "/api/v1/machines/m1/browser" && method === "GET") return Promise.resolve(json(state));
  if (path === "/api/v1/machines/m1/browser" && method === "PUT") {
    state = { ...state, enabled: (JSON.parse(String(init!.body)) as { enabled: boolean }).enabled };
    return Promise.resolve(json(state));
  }
  return Promise.resolve(json({ error: "not found" }, 404));
}

let host: HTMLDivElement;
let root: Root | null = null;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};

async function render(os: string | undefined, b: MachineBrowser): Promise<string> {
  state = b;
  if (root) act(() => root!.unmount());
  root = createRoot(host);
  const current = root;
  await act(async () => { current.render(<BrowserSection mid="m1" browser={b} online os={os} />); });
  await flush();
  return host.textContent ?? "";
}

beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
});

afterEach(async () => {
  if (root) {
    const current = root;
    act(() => current.unmount());
    root = null;
  }
  host.remove();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("BrowserSection OS copy", () => {
  it.each(LANGS)("renders no macOS-only phrases for Windows, Linux and unknown in %s", async (lang) => {
    await initI18n(lang);
    const states: [string, MachineBrowser][] = [
      ["install", { enabled: true, installed: false }],
      ["setup", { enabled: true, installed: true, set_up: false }],
      ["unready", { enabled: true, installed: true, set_up: true, ready: false }],
      ["ready", { enabled: true, installed: true, set_up: true, ready: true, version: "1.2.3", analytics: "on" }],
    ];
    for (const os of ["windows", "linux", "unknown"]) {
      for (const [name, b] of states) {
        const text = await render(os, b);
        expect(text.trim().length, `${lang} ${os} ${name} rendered nothing`).toBeGreaterThan(0);
        expect(MAC_ONLY.filter((re) => re.test(text)).map(String), `${lang} ${os} ${name}: ${text}`).toEqual([]);
        expect(text, `${lang} ${os} ${name} leaked a raw i18n key`).not.toMatch(/(?:lib-browser|machines-browsersection)\./);
      }
    }
  });

  it.each(LANGS)("keeps the existing macOS copy and setup steps for darwin in %s", async (lang) => {
    await initI18n(lang);
    const install = await render("darwin", { enabled: true, installed: false });
    expect(install).toContain("Mac");
    expect(MAC_ONLY.some((re) => re.test(install))).toBe(true);
    const setup = await render("darwin", { enabled: true, installed: true, set_up: false });
    expect(setup).toContain("Mac");
    expect(host.querySelectorAll("[data-step]")).toHaveLength(4);
    const ready = await render("darwin", { enabled: true, installed: true, set_up: true, ready: true, version: "0.6.2" });
    expect(ready).toContain("Mac");
    expect(ready).toContain("0.6.2");
  });

  it.each(LANGS)("keeps the older-hub macOS copy when os is absent or blank in %s", async (lang) => {
    await initI18n(lang);
    const darwinInstall = await render("darwin", { enabled: true, installed: false });
    const darwinSetup = await render("darwin", { enabled: true, installed: true, set_up: false });
    for (const missing of [undefined, "", "   "]) {
      const install = await render(missing, { enabled: true, installed: false });
      expect(install, `${lang} os=${JSON.stringify(missing)} install`).toBe(darwinInstall);
      expect(install).toContain("Mac");
      expect(MAC_ONLY.some((re) => re.test(install))).toBe(true);
      const setup = await render(missing, { enabled: true, installed: true, set_up: false });
      expect(setup, `${lang} os=${JSON.stringify(missing)} setup`).toBe(darwinSetup);
      expect(setup).toContain("Mac");
      expect(MAC_ONLY.some((re) => re.test(setup))).toBe(true);
      expect(host.querySelectorAll("[data-step]")).toHaveLength(4);
    }
  });

  it.each(LANGS)("renders the generic copy for a reported unrecognized OS in %s", async (lang) => {
    await initI18n(lang);
    const darwinInstall = await render("darwin", { enabled: true, installed: false });
    for (const os of ["freebsd", "unknown"]) {
      const states: [string, MachineBrowser][] = [
        ["install", { enabled: true, installed: false }],
        ["setup", { enabled: true, installed: true, set_up: false }],
        ["unready", { enabled: true, installed: true, set_up: true, ready: false }],
        ["ready", { enabled: true, installed: true, set_up: true, ready: true, version: "1.2.3", analytics: "on" }],
      ];
      for (const [name, b] of states) {
        const text = await render(os, b);
        expect(text.trim().length, `${lang} ${os} ${name} rendered nothing`).toBeGreaterThan(0);
        expect(MAC_ONLY.filter((re) => re.test(text)).map(String), `${lang} ${os} ${name}: ${text}`).toEqual([]);
        expect(text, `${lang} ${os} ${name} leaked a raw i18n key`).not.toMatch(/(?:lib-browser|machines-browsersection)\./);
        if (name === "install") {
          expect(text, `${lang} ${os} install uses the generic allow copy`).toContain(GENERIC_ALLOW[lang]);
          expect(text, `${lang} ${os} install differs from the macOS copy`).not.toBe(darwinInstall);
        }
        if (name === "setup") {
          expect(host.querySelectorAll("[data-step]")).toHaveLength(4);
          expect(text, `${lang} ${os} setup uses generic steps`).not.toContain("Mac");
        }
      }
    }
  });

  it("shows OS-specific install, setup and takeover guidance", async () => {
    await initI18n("en");
    const windowsInstall = await render("windows", { enabled: true, installed: false });
    expect(windowsInstall).toContain("Windows");
    expect(windowsInstall).toContain("winget");
    expect(windowsInstall).toContain("https://lite.ego.app/");
    const windowsSetup = await render("windows", { enabled: true, installed: true, set_up: false });
    expect(windowsSetup).toContain("Windows");
    expect(windowsSetup).toContain("unlocked and signed in");
    expect(host.querySelectorAll("[data-step]")).toHaveLength(4);
    const windowsUnready = await render("windows", { enabled: true, installed: true, set_up: true, ready: false });
    expect(windowsUnready).toContain("unlocked and signed in");

    const linux = await render("linux", { enabled: true, installed: true, set_up: true, ready: false });
    expect(linux).toContain("Linux");
    expect(linux).toContain("Chromium");
    expect(linux).toContain("--remote-debugging-port");
    expect(linux).not.toContain("Install ego lite");
    expect(host.querySelectorAll("[data-step]")).toHaveLength(0);
    const linuxReady = await render("linux", { enabled: true, installed: true, set_up: true, ready: true, version: "Chrome/142.0" });
    expect(linuxReady).toContain("Linux");
    expect(linuxReady).toContain("Chrome/142.0");
    expect(host.querySelectorAll("[data-step]")).toHaveLength(1);

    const unknownInstall = await render("unknown", { enabled: true, installed: false });
    expect(unknownInstall).toContain("ego lite");
    expect(unknownInstall).toContain("https://lite.ego.app/");
  });
});
