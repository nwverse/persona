// @vitest-environment jsdom
// The engine matrix is optional and rarely adjusted: with "Advanced options" off the workbench leaves it out, and the
// owner reaches it with that switch or by searching for its name in any language of the app.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n } from "../../../i18n";
import { loadPages } from "../../../lib/lazy-page";
import * as client from "../../../lib/ui-placements-client";
import { uIPlacementManagerID, uIPlacementRevision } from "../../../lib/ui-placements-wire";
import { MODEL_ENGINE_MATRIX, MODEL_PICKER_VIEWS_REGION } from "../../chat/engine-matrix-placements";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";

vi.setConfig({ testTimeout: 30_000 });

const NAMES = { en: "Engine and model matrix", ja: "エンジンとモデルの表", "zh-Hans": "引擎和模型矩阵" } as const;

const find = (selector: string) => document.querySelector<HTMLElement>(selector);
const byId = (id: string) => find(`[data-testid="${id}"]`);
const settle = async (ms = 0, times = 14) => { for (let i = 0; i < times; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); }); };
const click = async (element: HTMLElement | null) => { expect(element).not.toBeNull(); await act(async () => element!.click()); await settle(); };
const isOn = () => byId("uil-advanced-toggle")!.getAttribute("aria-checked") === "true";
const row = () => find(`[data-deck-row="${MODEL_ENGINE_MATRIX}"]`);
const search = async (text: string) => {
  const input = byId("uil-search-input") as HTMLInputElement;
  await act(async () => {
    input.focus();
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
};

let host: HTMLDivElement;
let root: Root;
const mount = async (lang: keyof typeof NAMES) => {
  await initI18n(lang);
  root = createRoot(host);
  await act(async () => root.render(<InterfaceLayoutPage />));
  await settle();
};

beforeAll(async () => { await loadPages(); }, 60_000);

beforeEach(() => {
  localStorage.clear();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("IntersectionObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  vi.spyOn(client, "usePublicUIPlacements").mockReturnValue({
    layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") }, revision: uIPlacementRevision("r1"), baseline: [], overrides: [] },
    recommendation: { digest: "d1", baseline: [] },
  });
  vi.spyOn(client, "usePublicUIPlacementsReadOnly").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacements").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacementsReadOnly").mockReturnValue("not_ready");
  host = document.body.appendChild(document.createElement("div"));
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("the engine matrix in the layout workbench", () => {
  it("is left out until the owner turns on advanced options, and then starts hidden", async () => {
    await mount("en");
    await click(byId("uil-show-hidden-toggle"));
    expect(isOn()).toBe(false);
    expect(row()).toBeNull();
    expect(find(`[data-feed-slot="${MODEL_PICKER_VIEWS_REGION}"]`)).toBeNull();
    await click(byId("uil-advanced-toggle"));
    expect(row()?.textContent).toContain(NAMES.en);
    expect(find(`[data-vis-btn="${MODEL_ENGINE_MATRIX}:hidden"]`)?.getAttribute("aria-pressed")).toBe("true");
  });

  it.each(Object.entries(NAMES) as [keyof typeof NAMES, string][])("is found by its name in %s and selected", async (lang, name) => {
    await mount(lang);
    expect(isOn()).toBe(false);
    expect(row()).toBeNull();
    await search(name);
    const hit = find(`[data-search-result="${MODEL_ENGINE_MATRIX}"]`);
    expect(hit?.textContent).toContain(name);
    expect(hit?.querySelector("[data-search-advanced]")).not.toBeNull();
    await click(hit);
    await settle(60, 4);
    expect(isOn()).toBe(true);
    expect(find(`[data-feed-slot="${MODEL_PICKER_VIEWS_REGION}"]`)?.dataset.selectedItem).toBe(MODEL_ENGINE_MATRIX);
    expect(row()?.textContent).toContain(name);
  });
});
