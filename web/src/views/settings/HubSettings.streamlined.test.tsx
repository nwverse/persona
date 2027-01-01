// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { ApiError } from "../../lib/api";
import type { HubUpdateBackup, HubUpdateStatus } from "../../lib/hub-update";
import { hubUpgradeCandidateID, hubUpgradeEpoch } from "../../lib/hub-upgrade-wire";

let current: HubUpdateStatus;
let backups: HubUpdateBackup[] = [];
let features: string[] = [];
let readOnlySession = false;
let changelogStatus: number | { auto_popup_enabled: boolean } = { auto_popup_enabled: true };
let settingsErrorToThrow: Error | null = null;

const updateApi = vi.fn(async (path: string, opts?: { method?: string; json?: Record<string, unknown> }) => {
  switch (path) {
    case "/hub/update":
      return current;
    case "/hub/update/backups":
      return { backups };
    case "/hub/update/history":
      return { history: [] };
    case "/hub/update/settings":
      if (settingsErrorToThrow) throw settingsErrorToThrow;
      current = { ...current, ...(opts?.json as Partial<HubUpdateStatus>) };
      return current;
    case "/hub/changelog/settings":
      if (typeof changelogStatus === "number") throw new ApiError(changelogStatus, "Error", {});
      return changelogStatus;
    default:
      return {};
  }
});

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (...args: Parameters<typeof updateApi>) => updateApi(...args),
}));

vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  useStore: (select: (state: { machines: never[]; features: string[]; version: string; readOnlySession: boolean }) => unknown) =>
    select({ machines: [], features, version: current?.version ?? "", readOnlySession }),
}));

await initI18n("en");
const { HubSettings } = await import("./HubSettings");

let root: Root;
let host: HTMLDivElement;

const EPOCH = hubUpgradeEpoch("11111111111111111111111111111111");
const CANDIDATE = hubUpgradeCandidateID("22222222222222222222222222222222");

const webDevStatus = (overrides: Partial<HubUpdateStatus> = {}): HubUpdateStatus => ({
  version: "web-dev-05e7a25b92bc-202612290332",
  build: 202612290332,
  channel: "release",
  source: "web-dev",
  can_update: true,
  supports_preview: true,
  state: "available",
  busy: [],
  auto: false,
  auto_update_nodes: false,
  auto_notice: false,
  hide_update_notice: false,
  check_interval_minutes: 15,
  last_check: new Date(Date.now() - 10_000).toISOString(),
  confirmed: true,
  development: {
    configured: true,
    branch: "main",
    current_commit: "05e7a25b92bc1111111111111111111111111111",
    current_commit_at: "2026-12-29T03:32:18Z",
  },
  latest: {
    version: "web-dev-9f3a1c7d4e21-202701010715",
    build: 202701010715,
    newer: true,
    bad: false,
    commit: "9f3a1c7d4e212222222222222222222222222222",
    branch: "main",
    updated_at: "2027-01-01T07:15:00Z",
    notes: "Device compatibility will be checked after the build.",
  },
  ...overrides,
});

const mount = async (s: HubUpdateStatus, hash = "") => {
  window.history.replaceState(null, "", `/settings?tab=hub${hash}`);
  current = s;
  await act(async () => root.render(<HubSettings />));
};

const settingsGroup = () => host.querySelector<HTMLElement>('[data-settings-group="hub-update-settings"]');
const settingsToggle = () => settingsGroup()?.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]');

beforeEach(async () => {
  await initI18n("en");
  backups = [];
  features = ["hub_changelog"];
  readOnlySession = false;
  changelogStatus = { auto_popup_enabled: true };
  settingsErrorToThrow = null;
  updateApi.mockClear();
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("Settings › Hub streamlined layout", () => {
  it.each([
    { lang: "en", serverNote: "Device compatibility will be checked after the build.", expectedHint: "Compatibility will be checked after building." },
    { lang: "zh-Hans", serverNote: "构建后检查设备兼容性。", expectedHint: "将在构建完成后检查兼容性。" },
    { lang: "ja", serverNote: "ビルド後に端末の互換性を確認します。", expectedHint: "互換性はビルド後に確認されます。" },
  ])("shows current commit, latest commit, and compatibility hint at most once on web-dev ($lang)", async ({ lang, serverNote, expectedHint }) => {
    await initI18n(lang);
    await mount(webDevStatus({
      latest: { ...webDevStatus().latest!, notes: serverNote },
    }));

    const mainCard = host.querySelector('[data-settings-group="hub-update"]')!;
    const text = mainCard.textContent ?? "";
    expect(text.match(/05e7a25b92bc/g)).toHaveLength(1);
    expect(text.match(/9f3a1c7d4e21/g)).toHaveLength(1);
    expect(mainCard.querySelectorAll("[data-webdev-compat-hint]")).toHaveLength(1);
    expect(mainCard.querySelector("[data-webdev-compat-hint]")?.textContent).toBe(expectedHint);
    expect(text).not.toContain(serverNote);

    // Single option (no backups) renders plain text instead of a select dropdown.
    expect(mainCard.querySelector('select[aria-label="Update version"]')).toBeNull();

    // Full build string stays available in tooltip and copy button.
    const versionTooltip = mainCard.querySelector('[data-settings-row="hub-version"] [title="web-dev-05e7a25b92bc-202612290332"]');
    expect(versionTooltip).not.toBeNull();
    const copyBtn = mainCard.querySelector<HTMLButtonElement>('[data-settings-row="hub-version"] button[title="web-dev-05e7a25b92bc-202612290332"]');
    expect(copyBtn).not.toBeNull();
  });

  it("renders a collapsed Update settings summary in en, zh-Hans, and ja by default even on web-dev", async () => {
    const expected: Record<"en" | "zh-Hans" | "ja", string> = {
      en: "Web development · main · Checks every 15 minutes · Auto-update off",
      "zh-Hans": "Web 开发版 · main · 每 15 分钟检查 · 自动更新关",
      ja: "Web開発版 · main · 15分ごとに確認 · 自動更新オフ",
    };

    for (const lang of ["en", "zh-Hans", "ja"] as const) {
      await initI18n(lang);
      await mount(webDevStatus());
      expect(settingsToggle()?.getAttribute("aria-expanded")).toBe("false");
      expect(settingsGroup()?.querySelector("[data-group-summary]")?.textContent).toBe(expected[lang]);
      await act(async () => root.unmount());
      root = createRoot(host);
    }
  });

  it("shows Up to date inline in Update to when no newer version and no backups exist", async () => {
    await mount(webDevStatus({
      state: "idle",
      latest: { ...webDevStatus().latest!, newer: false },
    }));
    const mainCard = host.querySelector('[data-settings-group="hub-update"]')!;
    expect(mainCard.querySelector('select[aria-label="Update version"]')).toBeNull();
    expect(mainCard.textContent).toContain("Up to date");
    expect(mainCard.querySelectorAll('[data-row]')).toHaveLength(2);
  });

  it.each([
    "hub-channel",
    "hub-check-interval",
    "hub-auto-update",
    "hub-computer-auto-update",
    "hub-hide-update-notice",
    "changelog-auto-popup",
  ])("auto-expands Update settings when navigated to #%s", async (anchor) => {
    await mount(webDevStatus(), `#${anchor}`);
    expect(settingsToggle()?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector(`[data-settings-row="${anchor}"]`)?.closest("[inert]")).toBeNull();
  });

  it("keeps paused auto-update and source problems visible without expanding Update settings", async () => {
    await mount(webDevStatus({
      auto: true,
      upgrade: {
        epoch: EPOCH,
        revision: 1,
        candidate_id: CANDIDATE,
        risk: "client_compat_warning",
        newly_incompatible_count: 1,
      },
    }));
    // Auto-reveals because user action is needed.
    expect(settingsToggle()?.getAttribute("aria-expanded")).toBe("true");
    // Manually collapse and verify paused state remains visible on the collapsed header & summary.
    await act(async () => settingsToggle()!.click());
    expect(settingsToggle()?.getAttribute("aria-expanded")).toBe("false");
    expect(settingsGroup()?.textContent).toContain("Paused");
    expect(settingsGroup()?.querySelector("[data-group-summary]")?.textContent).toContain("Auto-update paused");
  });

  it("keeps a settings save failure visible even when Update settings is collapsed", async () => {
    await mount(webDevStatus());
    expect(settingsToggle()?.getAttribute("aria-expanded")).toBe("false");
    await act(async () => settingsToggle()!.click());
    expect(settingsToggle()?.getAttribute("aria-expanded")).toBe("true");

    settingsErrorToThrow = new Error("network down");
    const autoToggle = host.querySelector<HTMLButtonElement>('[data-settings-row="hub-auto-update"] [role="switch"]')!;
    await act(async () => autoToggle.click());

    // Manually collapse: the save error alert stays visible outside DisclosureBody.
    await act(async () => settingsToggle()!.click());
    expect(settingsToggle()?.getAttribute("aria-expanded")).toBe("false");
    const errorEl = settingsGroup()?.querySelector("[data-update-settings-error]");
    expect(errorEl).not.toBeNull();
    expect(errorEl?.closest("[inert]")).toBeNull();
    expect(errorEl?.textContent).toContain("network down");
  });

  it("reports a changelog load failure instead of a save failure when loading the auto-popup preference fails", async () => {
    features = ["hub_changelog"];
    changelogStatus = 500;
    await mount(webDevStatus());
    const errorEl = settingsGroup()?.querySelector("[data-update-settings-error]");
    expect(errorEl).not.toBeNull();
    expect(errorEl?.textContent).toContain("Couldn’t load the update notes.");
    expect(errorEl?.textContent).not.toContain("Couldn’t save the setting");
  });

  it("omits the Update settings group completely when no settings are available (older non-updatable hub)", async () => {
    features = [];
    await mount({
      version: "v1.0.0",
      build: 100,
      channel: "docker",
      can_update: false,
      state: "idle",
      busy: [],
      auto: false,
      auto_notice: false,
      confirmed: true,
    });
    expect(settingsGroup()).toBeNull();
  });

  it("omits Update settings if changelog preference is the only entry and returns 404", async () => {
    features = ["hub_changelog"];
    changelogStatus = 404;
    await mount({
      version: "v1.0.0",
      build: 100,
      channel: "docker",
      can_update: false,
      state: "idle",
      busy: [],
      auto: false,
      auto_notice: false,
      confirmed: true,
    });
    expect(settingsGroup()).toBeNull();
  });
});
