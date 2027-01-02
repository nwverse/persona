// @vitest-environment jsdom
// OS-aware copy in the machine page's Browser section and its Browser sign-ins (RFC #51834 Stage 5): Windows, Linux
// and unknown machines render no macOS-only phrases in any client language, while darwin and an absent or blank os
// (older hubs) keep the existing macOS copy, first-run guidance and ego lite sign-ins wording.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
// api() reads the token from localStorage, which this jsdom has none of
vi.hoisted(() => {
  const kept = new Map<string, string>();
  const g = globalThis as unknown as {
    localStorage: Pick<Storage, "getItem" | "setItem" | "removeItem">;
    matchMedia?: () => { matches: boolean; addEventListener: () => void; removeEventListener: () => void };
  };
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});

const loginsProps = vi.hoisted(() => [] as { os?: string; remoteBrowserCookies?: boolean; assistantAvailable?: boolean }[]);
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../ui/atoms")>()),
  toast: () => {},
}));
// the sign-ins are their own component; here the mock records the props BrowserSection hands it, and the real component
// is loaded below for the sign-ins copy tests
vi.mock("./BrowserLogins", () => ({
  BrowserLogins: (props: { os?: string; remoteBrowserCookies?: boolean; assistantAvailable?: boolean }) => {
    loginsProps.push({ os: props.os, remoteBrowserCookies: props.remoteBrowserCookies, assistantAvailable: props.assistantAvailable });
    return <div data-testid="browser-logins" data-os={props.os ?? "none"} />;
  },
}));

import { initI18n, t } from "../../i18n";
import type { MachineBrowser } from "../../lib/browser";
import type { CookieSiteNow } from "../../lib/cookies";
import { BrowserSection, REMOTE_ONLY_BROWSER } from "./BrowserSection";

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
let cookieSites: CookieSiteNow[] = [];
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const url = new URL(String(input), "http://hub");
  const path = url.pathname;
  const method = init?.method ?? "GET";
  if (path === "/api/v1/machines/m1/browser" && method === "GET") return Promise.resolve(json(state));
  if (path === "/api/v1/machines/m1/browser" && method === "PUT") {
    state = { ...state, enabled: (JSON.parse(String(init!.body)) as { enabled: boolean }).enabled };
    return Promise.resolve(json(state));
  }
  // the sign-ins list (assistant browser and remote browser profiles)
  if (path.startsWith("/api/v1/machines/m1/browser") && path.endsWith("/cookies")) {
    if (method === "DELETE") {
      const gone = url.searchParams.getAll("site");
      const removed = cookieSites.filter((s) => gone.includes(s.domain)).reduce((n, s) => n + s.count, 0);
      cookieSites = cookieSites.filter((s) => !gone.includes(s.domain));
      return Promise.resolve(json({ sites: cookieSites, removed }));
    }
    if (method === "GET") return Promise.resolve(json({ sites: cookieSites }));
  }
  return Promise.resolve(json({ error: "not found" }, 404));
}

let host: HTMLDivElement;
let root: Root | null = null;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const flushLogins = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};

function unmount(): void {
  if (root) {
    const current = root;
    act(() => current.unmount());
    root = null;
  }
}

async function render(os: string | undefined, b: MachineBrowser): Promise<string> {
  state = b;
  unmount();
  root = createRoot(host);
  const current = root;
  await act(async () => { current.render(<BrowserSection mid="m1" browser={b} online os={os} />); });
  await flush();
  return host.textContent ?? "";
}

type LoginsProps = { remoteBrowserCookies?: boolean; initialProfile?: "remote_strict" | "remote_private_allowed"; assistantAvailable?: boolean };

/** Mounts the real BrowserLogins component (not the mock above) with the given machine os. */
async function renderLogins(os: string | undefined, online: boolean, props: LoginsProps = {}): Promise<void> {
  const { BrowserLogins: Real } = await vi.importActual<typeof import("./BrowserLogins")>("./BrowserLogins");
  unmount();
  root = createRoot(host);
  const current = root;
  await act(async () => { current.render(<Real mid="m1" online={online} os={os} {...props} />); });
  await flushLogins();
}

async function openImportDialog(): Promise<void> {
  const fileInput = host.querySelector<HTMLInputElement>('input[type="file"]')!;
  const cookieJson = JSON.stringify([{ name: "sid", value: "v1", domain: "imported.example", path: "/" }]);
  const file = new File([cookieJson], "cookies.json", { type: "application/json" });
  Object.defineProperty(file, "text", { value: async () => cookieJson });
  Object.defineProperty(fileInput, "files", { configurable: true, value: [file] });
  await act(async () => { fileInput.dispatchEvent(new Event("change", { bubbles: true })); });
  await flushLogins();
}

async function openSingleClearDialog(): Promise<void> {
  const label = t("machines-browserlogins.more", { site: "a.example" });
  const more = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.getAttribute("aria-label") === label);
  expect(more, `row menu button ${label}`).toBeTruthy();
  await act(async () => { more!.click(); });
  await flushLogins();
  const clearLabel = t("machines-browserlogins.clear_site");
  const item = [...document.body.querySelectorAll<HTMLElement>("[role=menuitem]")].find((e) => e.textContent?.includes(clearLabel));
  expect(item, `menu item ${clearLabel}`).toBeTruthy();
  await act(async () => { item!.click(); });
  await flushLogins();
}

async function openMultiClearDialog(): Promise<void> {
  const summary = host.querySelector<HTMLButtonElement>("[data-browser-logins-summary]")!;
  expect(summary).toBeTruthy();
  await act(async () => { summary.click(); });
  await flushLogins();
  const boxes = [...host.querySelectorAll<HTMLInputElement>("li input[type=checkbox]")];
  expect(boxes.length).toBeGreaterThanOrEqual(2);
  await act(async () => { boxes[0]!.click(); boxes[1]!.click(); });
  await flushLogins();
  const clear = host.querySelector<HTMLButtonElement>('[data-testid="browser-logins-clear-selected"]');
  expect(clear, "clear selected button").toBeTruthy();
  await act(async () => { clear!.click(); });
  await flushLogins();
}

beforeEach(() => {
  cookieSites = [];
  loginsProps.length = 0;
  Element.prototype.scrollIntoView = vi.fn() as unknown as typeof Element.prototype.scrollIntoView;
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
});

afterEach(async () => {
  unmount();
  host.remove();
  document.body.innerHTML = "";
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

  it("forwards the machine os to the sign-ins in the assistant browser and remote-only layouts", async () => {
    await initI18n("en");
    const ready: MachineBrowser = { enabled: true, installed: true, set_up: true, ready: true };
    for (const os of ["linux", "windows", "freebsd", undefined] as const) {
      loginsProps.length = 0;
      await render(os, ready);
      expect(loginsProps.at(-1), `os=${JSON.stringify(os)}`).toMatchObject({ os, remoteBrowserCookies: false, assistantAvailable: true });
      expect(host.querySelector('[data-testid="browser-logins"]')?.getAttribute("data-os")).toBe(os ?? "none");
    }
    // sign-ins stay hidden until the first-run setup is done
    loginsProps.length = 0;
    await render("linux", { enabled: true, installed: true, set_up: false });
    expect(loginsProps).toEqual([]);

    for (const os of ["linux", "windows", "darwin", undefined] as const) {
      loginsProps.length = 0;
      unmount();
      root = createRoot(host);
      const current = root;
      await act(async () => {
        current.render(<BrowserSection mid="m1" browser={REMOTE_ONLY_BROWSER} online os={os} remoteBrowserCookies />);
      });
      await flush();
      expect(loginsProps.at(-1), `remote-only os=${JSON.stringify(os)}`).toMatchObject({ os, remoteBrowserCookies: true, assistantAvailable: false });
      expect(host.querySelector('[data-testid="browser-logins"]')?.getAttribute("data-os")).toBe(os ?? "none");
    }
  });
});

// Phrases that only belong to the macOS ego lite sign-ins wording (Mac, macOS, ego lite, ego), in every client language.
const SIGNINS_MAC_ONLY: readonly RegExp[] = [/\bMac\b/i, /macOS/i, /ego\s*lite/i, /\bego\b/i];
const FOUR_SITES: readonly CookieSiteNow[] = ["a.example", "b.example", "c.example", "d.example"].map((domain) => ({ domain, count: 1 }));

describe("BrowserLogins OS copy", () => {
  const NON_MAC: readonly (string | undefined)[] = ["windows", "linux", "unknown", "freebsd"];
  const MAC_FALLBACK: readonly (string | undefined)[] = ["darwin", undefined, "", "   "];
  const signinsMac = (text: string) => SIGNINS_MAC_ONLY.filter((re) => re.test(text)).map(String);

  it.each(LANGS)("uses the neutral sign-ins copy for Windows, Linux and unrecognized OSes in %s", async (lang) => {
    await initI18n(lang);
    for (const os of NON_MAC) {
      const tag = `${lang} os=${JSON.stringify(os)}`;

      // offline
      cookieSites = [];
      await renderLogins(os, false);
      let text = host.textContent ?? "";
      expect(text, `${tag} offline`).toContain(t("machines-browserlogins.offline_remote"));
      expect(text, `${tag} offline`).not.toContain(t("machines-browserlogins.offline"));
      expect(signinsMac(text), `${tag} offline: ${text}`).toEqual([]);

      // empty list and the privacy footnote
      await renderLogins(os, true);
      text = host.textContent ?? "";
      expect(text, `${tag} empty`).toContain(t("machines-browserlogins.empty_remote"));
      expect(text, `${tag} empty`).not.toContain(t("machines-browserlogins.empty"));
      expect(text, `${tag} privacy`).toContain(t("machines-browserlogins.privacy_remote"));
      expect(text, `${tag} privacy`).not.toContain(t("machines-browserlogins.privacy"));
      expect(signinsMac(text), `${tag} empty: ${text}`).toEqual([]);

      // import confirmation note
      await renderLogins(os, true);
      await openImportDialog();
      let body = document.body.textContent ?? "";
      expect(body, `${tag} import`).toContain(t("machines-browserlogins.import_note_generic"));
      expect(body, `${tag} import`).not.toContain(t("machines-browserlogins.import_note"));
      expect(signinsMac(body), `${tag} import: ${body}`).toEqual([]);

      // single-site clear confirmation
      cookieSites = [{ domain: "a.example", count: 3 }];
      await renderLogins(os, true);
      await openSingleClearDialog();
      body = document.body.textContent ?? "";
      expect(body, `${tag} clear one`).toContain(t("machines-browserlogins.clear_site_body_generic"));
      expect(body, `${tag} clear one`).not.toContain(t("machines-browserlogins.clear_site_body"));
      expect(signinsMac(body), `${tag} clear one: ${body}`).toEqual([]);

      // several-site clear confirmation
      cookieSites = FOUR_SITES.map((s) => ({ ...s }));
      await renderLogins(os, true);
      await openMultiClearDialog();
      body = document.body.textContent ?? "";
      expect(body, `${tag} clear many`).toContain(t("machines-browserlogins.clear_sites_body_generic"));
      expect(body, `${tag} clear many`).not.toContain(t("machines-browserlogins.clear_sites_body"));
      expect(signinsMac(body), `${tag} clear many: ${body}`).toEqual([]);
    }
  });

  it.each(LANGS)("keeps the existing macOS sign-ins copy for darwin and an absent or blank os in %s", async (lang) => {
    await initI18n(lang);
    for (const os of MAC_FALLBACK) {
      const tag = `${lang} os=${JSON.stringify(os)}`;

      cookieSites = [];
      await renderLogins(os, false);
      let text = host.textContent ?? "";
      expect(text, `${tag} offline`).toContain(t("machines-browserlogins.offline"));
      expect(text, `${tag} offline`).not.toContain(t("machines-browserlogins.offline_remote"));
      expect(signinsMac(text).length, `${tag} offline: ${text}`).toBeGreaterThan(0);

      await renderLogins(os, true);
      text = host.textContent ?? "";
      expect(text, `${tag} empty`).toContain(t("machines-browserlogins.empty"));
      expect(text, `${tag} empty`).not.toContain(t("machines-browserlogins.empty_remote"));
      expect(text, `${tag} privacy`).toContain(t("machines-browserlogins.privacy"));
      expect(text, `${tag} privacy`).not.toContain(t("machines-browserlogins.privacy_remote"));
      expect(signinsMac(text).length, `${tag} empty: ${text}`).toBeGreaterThan(0);

      await renderLogins(os, true);
      await openImportDialog();
      let body = document.body.textContent ?? "";
      expect(body, `${tag} import`).toContain(t("machines-browserlogins.import_note"));
      expect(body, `${tag} import`).not.toContain(t("machines-browserlogins.import_note_generic"));
      expect(body, `${tag} import`).not.toContain(t("machines-browserlogins.import_note_remote"));
      expect(signinsMac(body).length, `${tag} import: ${body}`).toBeGreaterThan(0);

      cookieSites = [{ domain: "a.example", count: 3 }];
      await renderLogins(os, true);
      await openSingleClearDialog();
      body = document.body.textContent ?? "";
      expect(body, `${tag} clear one`).toContain(t("machines-browserlogins.clear_site_body"));
      expect(body, `${tag} clear one`).not.toContain(t("machines-browserlogins.clear_site_body_generic"));
      expect(body, `${tag} clear one`).not.toContain(t("machines-browserlogins.clear_site_body_remote"));

      cookieSites = FOUR_SITES.map((s) => ({ ...s }));
      await renderLogins(os, true);
      await openMultiClearDialog();
      body = document.body.textContent ?? "";
      expect(body, `${tag} clear many`).toContain(t("machines-browserlogins.clear_sites_body"));
      expect(body, `${tag} clear many`).not.toContain(t("machines-browserlogins.clear_sites_body_generic"));
      expect(body, `${tag} clear many`).not.toContain(t("machines-browserlogins.clear_sites_body_remote"));
    }
  });

  it.each(LANGS)("keeps the remote profile sign-ins copy unchanged for every os in %s", async (lang) => {
    await initI18n(lang);
    const remote: LoginsProps = { remoteBrowserCookies: true, initialProfile: "remote_strict" };
    for (const os of ["linux", "windows", "darwin"]) {
      const tag = `${lang} remote os=${os}`;

      cookieSites = [];
      await renderLogins(os, false, remote);
      let text = host.textContent ?? "";
      expect(text, `${tag} offline`).toContain(t("machines-browserlogins.offline_remote"));
      expect(text, `${tag} offline`).not.toContain(t("machines-browserlogins.offline"));

      await renderLogins(os, true, remote);
      text = host.textContent ?? "";
      expect(text, `${tag} empty`).toContain(t("machines-browserlogins.empty_remote"));
      expect(text, `${tag} empty`).not.toContain(t("machines-browserlogins.empty"));
      expect(text, `${tag} privacy`).toContain(t("machines-browserlogins.privacy_remote"));
      expect(text, `${tag} privacy`).not.toContain(t("machines-browserlogins.privacy"));

      await renderLogins(os, true, remote);
      await openImportDialog();
      let body = document.body.textContent ?? "";
      expect(body, `${tag} import`).toContain(t("machines-browserlogins.import_note_remote"));
      expect(body, `${tag} import`).not.toContain(t("machines-browserlogins.import_note_generic"));
      expect(body, `${tag} import`).not.toContain(t("machines-browserlogins.import_note"));

      cookieSites = [{ domain: "a.example", count: 3 }];
      await renderLogins(os, true, remote);
      await openSingleClearDialog();
      body = document.body.textContent ?? "";
      expect(body, `${tag} clear one`).toContain(t("machines-browserlogins.clear_site_body_remote"));
      expect(body, `${tag} clear one`).not.toContain(t("machines-browserlogins.clear_site_body_generic"));
      expect(body, `${tag} clear one`).not.toContain(t("machines-browserlogins.clear_site_body"));

      cookieSites = FOUR_SITES.map((s) => ({ ...s }));
      await renderLogins(os, true, remote);
      await openMultiClearDialog();
      body = document.body.textContent ?? "";
      expect(body, `${tag} clear many`).toContain(t("machines-browserlogins.clear_sites_body_remote"));
      expect(body, `${tag} clear many`).not.toContain(t("machines-browserlogins.clear_sites_body_generic"));
      expect(body, `${tag} clear many`).not.toContain(t("machines-browserlogins.clear_sites_body"));
    }
  });

  it("renders the required English generic sign-ins wording on non-macOS machines", async () => {
    await initI18n("en");

    cookieSites = [{ domain: "a.example", count: 2 }];
    await renderLogins("linux", true);
    await openSingleClearDialog();
    expect(document.body.textContent).toContain("This site is signed out in the assistant browser on this computer.");
    expect(document.body.textContent).not.toMatch(/\bMac\b|ego lite/i);

    cookieSites = [];
    await renderLogins("windows", true);
    await openImportDialog();
    expect(document.body.textContent).toContain("These go into the assistant browser on this computer. Clear them here when you no longer need them.");
    expect(document.body.textContent).not.toMatch(/\bMac\b|ego lite/i);

    cookieSites = FOUR_SITES.map((s) => ({ ...s }));
    await renderLogins("freebsd", true);
    await openMultiClearDialog();
    expect(document.body.textContent).toContain("These sites are signed out in the assistant browser on this computer.");
    expect(document.body.textContent).not.toMatch(/\bMac\b|ego lite/i);
  });
});
