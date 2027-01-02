// OS-aware browser section copy and live-screen offer (RFC #51834 Stage 5): Windows, Linux and unknown machines never
// show macOS-only ego lite guidance, while darwin keeps the existing macOS copy. Every state is checked in all three
// client languages (en, zh-Hans, ja).
import { describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { browserOS, browserView, browserWatching, readySteps, setUpSteps, type BrowserOS, type BrowserView, type MachineBrowser } from "./browser";
import { desktopEntry } from "./desktop";
import { showsScreen } from "./screen-offer";

const LANGS = ["en", "zh-Hans", "ja"] as const;
const on = (patch: Partial<MachineBrowser> = {}): MachineBrowser => ({ enabled: true, ...patch });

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

function macOnlyPhrases(text: string): string[] {
  return MAC_ONLY.filter((re) => re.test(text)).map(String);
}

function expectNoMacOnly(text: string, label: string) {
  expect(macOnlyPhrases(text), `${label}: ${text}`).toEqual([]);
  expect(text, `${label} leaked a raw i18n key`).not.toMatch(/(?:lib-browser|machines-browsersection)\./);
}

function viewTexts(v: BrowserView): string[] {
  switch (v.kind) {
    case "off":
    case "offline":
      return [];
    case "installing":
      return [v.text];
    case "unready":
      return v.hint ? [v.text, v.hint] : [v.text];
    case "install":
      return [v.text];
    case "setup":
    case "ready":
      return [v.text, ...v.steps.map((s) => s.text)];
  }
}

function expectViewTextsClean(v: BrowserView, label: string) {
  for (const text of viewTexts(v)) expectNoMacOnly(text, label);
}

describe("browserOS", () => {
  it("maps Machine.os values to darwin, linux, windows or unknown", () => {
    expect(browserOS("darwin")).toBe("darwin");
    expect(browserOS("Darwin")).toBe("darwin");
    expect(browserOS("macos")).toBe("darwin");
    expect(browserOS("linux")).toBe("linux");
    expect(browserOS("windows")).toBe("windows");
    expect(browserOS("win32")).toBe("windows");
    expect(browserOS(undefined)).toBe("unknown");
    expect(browserOS("")).toBe("unknown");
    expect(browserOS("freebsd")).toBe("unknown");
    expect(browserOS("unknown")).toBe("unknown");
  });
});

describe.each(LANGS)("OS-aware browser copy in %s", (lang) => {
  const withLocale = async (body: () => void) => {
    try {
      await initI18n(lang);
      body();
    } finally {
      await initI18n("zh-Hans");
    }
  };

  it("keeps the existing macOS copy for darwin", () => withLocale(() => {
    const install = browserView(on(), true, "darwin");
    expect(install.kind).toBe("install");
    expect(viewTexts(install).join(" ")).toContain("Mac");
    expect(browserView(on(), true).kind).toBe("install"); // omitted OS keeps the macOS copy
    const setup = browserView(on({ installed: true, set_up: false }), true, "darwin");
    expect(setup.kind).toBe("setup");
    expect(setUpSteps("darwin").map((s) => s.id)).toEqual(["open", "import", "finish", "recheck"]);
    const ready = browserView(on({ installed: true, set_up: true, ready: true, version: "0.6.2", analytics: "on", imported: true }), true, "darwin");
    expect(ready.kind).toBe("ready");
    expect(viewTexts(ready).join(" ")).toContain("Mac");
    expect(readySteps(on({ imported: true, analytics: "off" }), "darwin").map((s) => s.id)).toEqual(["setup", "import", "analytics"]);
    expect(readySteps(on({ analytics: "on" }), "darwin")[2]?.text).toContain("Mac");
  }));

  it("gives Windows install, setup and takeover guidance without macOS phrases", () => withLocale(() => {
    const states: [string, BrowserView][] = [
      ["install", browserView(on(), true, "windows")],
      ["install-failed", browserView(on({ job: { kind: "install", state: "failed", error: "winget failed" } }), true, "windows")],
      ["installing", browserView(on({ job: { kind: "install", state: "running" } }), true, "windows")],
      ["setup", browserView(on({ installed: true, set_up: false }), true, "windows")],
      ["setup-opened", browserView(on({ installed: true, set_up: false, job: { kind: "open", state: "running" } }), true, "windows")],
      ["unready", browserView(on({ installed: true, set_up: true, ready: false }), true, "windows")],
      ["ready", browserView(on({ installed: true, set_up: true, ready: true, version: "1.2.3", analytics: "on" }), true, "windows")],
      ["ready-off", browserView(on({ installed: true, set_up: true, ready: true, version: "1.2.3", analytics: "off", imported: true }), true, "windows")],
    ];
    expect(states.map(([name, v]) => [name, v.kind])).toEqual([
      ["install", "install"],
      ["install-failed", "install"],
      ["installing", "installing"],
      ["setup", "setup"],
      ["setup-opened", "setup"],
      ["unready", "unready"],
      ["ready", "ready"],
      ["ready-off", "ready"],
    ]);
    for (const [name, v] of states) expectViewTextsClean(v, `${lang} windows ${name}`);
    expect(viewTexts(states[0]![1]).join(" ")).toContain("Windows");
    expect(viewTexts(states[3]![1]).join(" ")).toContain("Windows");
    expect(viewTexts(states[4]![1]).join(" ")).toContain("Windows");
    expect(viewTexts(states[6]![1]).join(" ")).toContain("Windows");
    expect(viewTexts(states[6]![1]).join(" ")).toContain("1.2.3");
    const unready = states[5]![1];
    expect(unready.kind === "unready" && unready.hint).toContain("Windows");
    const steps = setUpSteps("windows");
    expect(steps.map((s) => s.id)).toEqual(["open", "import", "finish", "recheck"]);
    expect(steps[0]?.text).toContain("Windows");
    for (const step of steps) expectNoMacOnly(step.text, `${lang} windows setup step ${step.id}`);
    const ready = readySteps(on({ analytics: "on", imported: true }), "windows");
    expect(ready.map((s) => s.id)).toEqual(["setup", "import", "analytics"]);
    expect(ready[2]?.text).toContain("Windows");
    for (const step of ready) expectNoMacOnly(step.text, `${lang} windows ready step ${step.id}`);
    expect(readySteps(on({ analytics: "off" }), "windows").map((s) => s.id)).toEqual(["setup", "import", "analytics"]);
  }));

  it("gives Linux local Chromium CDP guidance without macOS phrases", () => withLocale(() => {
    const unconfigured = browserView(on(), true, "linux");
    expect(unconfigured.kind).toBe("unready");
    if (unconfigured.kind !== "unready") return;
    expect(unconfigured.hint).toContain("Chromium");
    expect(unconfigured.hint).toContain("CDP");
    expect(unconfigured.hint).toContain("PERSONA_BROWSER_CDP_PORT");
    expect(unconfigured.hint).toContain("PERSONA_BROWSER_CDP_URL");
    expectViewTextsClean(unconfigured, `${lang} linux unconfigured`);

    // Linux never offers an ego lite install or first-run setup, whatever the hub reported.
    const noInstall = browserView(on({ installed: false }), true, "linux");
    expect(noInstall.kind).toBe("unready");
    const noSetup = browserView(on({ installed: true, set_up: false }), true, "linux");
    expect(noSetup.kind).toBe("unready");
    const job = browserView(on({ job: { kind: "install", state: "running", step: "Installing ego lite" } }), true, "linux");
    expect(job.kind).toBe("unready");
    expectViewTextsClean(job, `${lang} linux job`);
    const noted = browserView(on({ installed: true, set_up: true, ready: false, note: "Local Chromium CDP is unreachable" }), true, "linux");
    expect(noted.kind === "unready" && noted.text).toBe("Local Chromium CDP is unreachable");
    expectViewTextsClean(noted, `${lang} linux note`);

    const ready = browserView(on({ installed: true, set_up: true, ready: true, version: "Chrome/142.0", analytics: "on" }), true, "linux");
    expect(ready.kind).toBe("ready");
    expect(viewTexts(ready).join(" ")).toContain("Linux");
    expect(viewTexts(ready).join(" ")).toContain("Chrome/142.0");
    expect(ready.kind === "ready" && ready.recheck).toBe(true);
    expectViewTextsClean(ready, `${lang} linux ready`);
    const readyNoVersion = browserView(on({ installed: true, set_up: true, ready: true }), true, "linux");
    expect(viewTexts(readyNoVersion).join(" ")).toContain("Linux");
    expectViewTextsClean(readyNoVersion, `${lang} linux ready without version`);

    const steps = setUpSteps("linux");
    expect(steps).toEqual([]);
    const readyList = readySteps(on({ analytics: "on", imported: true }), "linux");
    expect(readyList.map((s) => s.id)).toEqual(["setup"]);
    expect(readyList[0]?.done).toBe(true);
    expectNoMacOnly(readyList[0]?.text ?? "", `${lang} linux ready step`);
    expect(browserWatching(on({ job: { kind: "install", state: "running" } }), true, "linux")).toBe(false);
    expect(browserWatching(on({ installed: true, set_up: false, job: { kind: "open", state: "running" } }), true, "linux")).toBe(false);
  }));

  it("gives generic guidance for an unknown OS without macOS phrases", () => withLocale(() => {
    const states: [string, BrowserView][] = [
      ["install", browserView(on(), true, "unknown")],
      ["installing", browserView(on({ job: { kind: "install", state: "running" } }), true, "unknown")],
      ["setup", browserView(on({ installed: true, set_up: false }), true, "unknown")],
      ["setup-opened", browserView(on({ installed: true, set_up: false, job: { kind: "open", state: "done" } }), true, "unknown")],
      ["unready", browserView(on({ installed: true, set_up: true, ready: false }), true, "unknown")],
      ["ready", browserView(on({ installed: true, set_up: true, ready: true, version: "1.2.3", analytics: "on" }), true, "unknown")],
    ];
    expect(states.map(([name, v]) => [name, v.kind])).toEqual([
      ["install", "install"],
      ["installing", "installing"],
      ["setup", "setup"],
      ["setup-opened", "setup"],
      ["unready", "unready"],
      ["ready", "ready"],
    ]);
    for (const [name, v] of states) expectViewTextsClean(v, `${lang} unknown ${name}`);
    expect(viewTexts(states[0]![1]).join(" ")).toContain("ego lite");
    expect(viewTexts(states[5]![1]).join(" ")).toContain("1.2.3");
    const unready = states[4]![1];
    expect(unready.kind === "unready" && unready.hint).toBeFalsy();
    const steps = setUpSteps("unknown");
    expect(steps.map((s) => s.id)).toEqual(["open", "import", "finish", "recheck"]);
    for (const step of steps) expectNoMacOnly(step.text, `${lang} unknown setup step ${step.id}`);
    const ready = readySteps(on({ analytics: "on", imported: true }), "unknown");
    expect(ready.map((s) => s.id)).toEqual(["setup", "import", "analytics"]);
    for (const step of ready) expectNoMacOnly(step.text, `${lang} unknown ready step ${step.id}`);
    expect(browserWatching(on({ installed: true, job: { kind: "open", state: "done" } }), true, "unknown")).toBe(true);
  }));

  it("keeps offline and disabled states free of OS copy", () => withLocale(() => {
    for (const os of ["darwin", "linux", "windows", "unknown"] as BrowserOS[]) {
      expect(browserView({ enabled: false }, true, os)).toEqual({ kind: "off" });
      expect(browserView(on({ installed: true }), false, os)).toEqual({ kind: "offline" });
    }
  }));
});

describe("showsScreen OS awareness", () => {
  const sharing = { enabled: true, screen_sharing: true };
  const vnc = { vnc: true, port: 5900 };

  it("offers macOS Screen Sharing for darwin or an unreported OS (older hubs)", () => {
    expect(showsScreen({ online: true, os: "darwin", browser: sharing })).toBe(true);
    expect(showsScreen({ online: true, os: "macos", computer: sharing })).toBe(true);
    expect(showsScreen({ online: true, browser: sharing })).toBe(true);
    expect(showsScreen({ online: false, os: "darwin", browser: sharing })).toBe(false);
  });

  it("never offers macOS Screen Sharing for Windows, Linux or another reported OS", () => {
    expect(showsScreen({ online: true, os: "windows", browser: sharing })).toBe(false);
    expect(showsScreen({ online: true, os: "windows", computer: sharing })).toBe(false);
    expect(showsScreen({ online: true, os: "linux", browser: sharing })).toBe(false);
    expect(showsScreen({ online: true, os: "linux", computer: sharing })).toBe(false);
    expect(showsScreen({ online: true, os: "freebsd", browser: sharing })).toBe(false);
    expect(showsScreen({ online: true, os: "unknown", computer: sharing })).toBe(false);
  });

  it("offers a Linux or Windows computer's own desktop over VNC on any OS", () => {
    expect(showsScreen({ online: true, os: "linux", desktop: vnc, browser: { enabled: true, screen_sharing: false } })).toBe(true);
    expect(showsScreen({ online: true, os: "windows", desktop: vnc })).toBe(true);
    expect(showsScreen({ online: true, os: "windows", desktop: vnc, browser: sharing })).toBe(true);
    expect(showsScreen({ online: false, os: "windows", desktop: vnc })).toBe(false);
    expect(desktopEntry({ online: true, desktop: vnc }, true)).toBe("vnc");
  });
});
