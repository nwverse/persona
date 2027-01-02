// "Browser" (ego lite) on a computer's page (docs/plans/plan-ego-browser.md, iOS BrowserSection; G107): what the hub says
// the computer has of its browser (GET/PUT /api/v1/machines/{mid}/browser, POST .../browser/{install|open|cancel}) and
// what the section shows for it. macOS and Windows use ego lite (Windows installs it with winget); Linux uses a local
// loopback Chromium browser over the Chrome DevTools Protocol (CDP). Copy follows the machine's OS, so Windows and Linux
// pages never show macOS-only guidance.
import { t } from "../i18n";
import type { ComputerJob } from "./computer";

export interface MachineBrowser {
  enabled: boolean;
  installed?: boolean;
  version?: string;
  /** Its first-run setup is done; `imported`, that setup took another browser's data. */
  set_up?: boolean;
  imported?: boolean;
  /** Chromium's usage statistics: on | off | unknown. */
  analytics?: string;
  ready?: boolean;
  note?: string;
  screen_sharing?: boolean;
  job?: ComputerJob;
}

export type BrowserAction = "install" | "open" | "cancel";

/** The OS family the browser section reads: "darwin", "linux", "windows", or "unknown". */
export type BrowserOS = "darwin" | "linux" | "windows" | "unknown";

/** Machine.os (runtime.GOOS, or osFamily's "macos") as the browser section's OS family; anything else is "unknown". */
export function browserOS(os?: string): BrowserOS {
  const value = (os ?? "").trim().toLowerCase();
  if (value === "darwin" || value === "macos" || value === "mac") return "darwin";
  if (value === "linux") return "linux";
  if (value.startsWith("win")) return "windows";
  return "unknown";
}

export interface BrowserStep {
  id: string;
  done: boolean;
  text: string;
}

/** What the section shows below the switch (nothing while it is off). The live screen is the page's (showsScreen).
 *  `hint` adds OS guidance under an unready state (Linux CDP setup, Windows desktop unlock). */
export type BrowserView =
  | { kind: "off" }
  | { kind: "offline" }
  | { kind: "installing"; text: string }
  | { kind: "install"; text: string; retry: boolean }
  | { kind: "setup"; text: string; running: boolean; steps: BrowserStep[] }
  | { kind: "unready"; text: string; hint?: string }
  | { kind: "ready"; text: string; steps: BrowserStep[]; recheck: boolean };

/** ego lite's first-run setup, done on the computer (checked on macOS 0.6.2, 2026-11-04; Windows installs ego-browser.exe
 *  the same way). Linux has no first-run setup: it uses a local Chromium CDP browser. */
export function setUpSteps(os: BrowserOS = "darwin"): BrowserStep[] {
  if (os === "linux") return [];
  return [
    { id: "open", done: false, text: t(os === "windows" ? "lib-browser.step_open_windows" : os === "unknown" ? "lib-browser.step_open_generic" : "lib-browser.step_open") },
    { id: "import", done: false, text: t(os === "darwin" ? "lib-browser.step_import" : "lib-browser.step_import_generic") },
    { id: "finish", done: false, text: t("lib-browser.step_finish") },
    { id: "recheck", done: false, text: t("lib-browser.step_recheck") },
  ];
}

/** What is left once it is ready: the browser data imported (or not), its usage statistics. Linux has no ego lite setup
 *  or usage statistics: it lists the local Chromium CDP connection instead. */
export function readySteps(b: MachineBrowser, os: BrowserOS = "darwin"): BrowserStep[] {
  if (os === "linux") return [{ id: "setup", done: true, text: t("lib-browser.ready_linux_cdp") }];
  const out: BrowserStep[] = [
    { id: "setup", done: true, text: t("lib-browser.ready_setup") },
    { id: "import", done: true, text: b.imported ? t("lib-browser.ready_imported") : t("lib-browser.ready_not_imported") },
  ];
  if (b.analytics === "on") {
    out.push({ id: "analytics", done: false, text: t(os === "windows" ? "lib-browser.ready_analytics_on_windows" : os === "unknown" ? "lib-browser.ready_analytics_on_generic" : "lib-browser.ready_analytics_on") });
  } else if (b.analytics === "off") {
    out.push({ id: "analytics", done: true, text: t("lib-browser.ready_analytics_off") });
  }
  return out;
}

export function browserView(b: MachineBrowser, online: boolean, os: BrowserOS = "darwin"): BrowserView {
  if (!b.enabled) return { kind: "off" };
  if (!online) return { kind: "offline" };
  // Linux uses a local Chromium CDP browser: there is no ego lite install or first-run setup to offer.
  if (os === "linux") {
    if (b.ready) {
      return { kind: "ready", text: b.version ? t("lib-browser.ready_version_linux", { version: b.version }) : t("lib-browser.ready_linux"), steps: readySteps(b, os), recheck: b.analytics === "on" };
    }
    return { kind: "unready", text: b.note || t("lib-browser.not_ready_linux"), hint: t("lib-browser.linux_guidance") };
  }
  const job = b.job;
  if (job?.state === "running" && job.kind === "install") return { kind: "installing", text: job.step || t("lib-browser.installing") };
  if (!b.installed) {
    const failed = job?.kind === "install" && job.state === "failed";
    const notInstalled = t(os === "windows" ? "lib-browser.not_installed_windows" : os === "unknown" ? "lib-browser.not_installed_generic" : "lib-browser.not_installed");
    return { kind: "install", text: failed ? t("lib-browser.install_failed", { error: job.error || t("lib-browser.installer_error") }) : notInstalled, retry: job?.state === "failed" };
  }
  if (!b.set_up) {
    const opened = t(os === "windows" ? "lib-browser.setup_opened_windows" : os === "unknown" ? "lib-browser.setup_opened_generic" : "lib-browser.setup_opened");
    return { kind: "setup", text: job?.kind === "open" ? opened : t("lib-browser.setup_needed"), running: job?.state === "running", steps: setUpSteps(os) };
  }
  if (!b.ready) {
    const notReady = b.note || t(os === "windows" ? "lib-browser.not_ready" : os === "unknown" ? "lib-browser.not_ready_generic" : "lib-browser.not_ready");
    return { kind: "unready", text: notReady, ...(os === "windows" ? { hint: t("lib-browser.windows_unready_hint") } : {}) };
  }
  const text = b.version
    ? t(os === "windows" ? "lib-browser.ready_version_windows" : os === "unknown" ? "lib-browser.ready_version_generic" : "lib-browser.ready_version", { version: b.version })
    : t(os === "windows" ? "lib-browser.ready_windows" : os === "unknown" ? "lib-browser.ready_generic" : "lib-browser.ready");
  return { kind: "ready", text, steps: readySteps(b, os), recheck: b.analytics === "on" };
}

/** Asked again every 2 s: a job runs, or the setup was opened on the computer and is not done yet. Linux has no ego lite
 *  install or setup jobs. */
export function browserWatching(b: MachineBrowser, online: boolean, os: BrowserOS = "darwin"): boolean {
  if (!online || !b.enabled || os === "linux") return false;
  if (b.job?.state === "running") return true;
  return !!b.installed && !b.set_up && b.job?.kind === "open";
}
