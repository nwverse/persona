// @vitest-environment jsdom
// "Advanced options" (#43015): off, the workbench leaves the rarely adjusted controls out of what it shows. It never
// writes, and every plan and write still covers the complete layout.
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
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket,
} from "../../../lib/ui-placements-wire";
import { resetSidebarRowDisplay, setSidebarRowDisplayOption } from "../../../lib/sidebar-display";
import { WORKBENCH_REGIONS } from "../interface-layout-catalog";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";
import { useWorkbenchController, type WorkbenchController } from "./useWorkbenchController";

// Each test mounts the whole page, some of them twice: more than the default five seconds on a busy machine.
vi.setConfig({ testTimeout: 30_000 });

const KEY = "persona.ui-layout.advanced-options";
const REGULAR = uIPlacementScope("web:regular");
const GLOBAL = uIPlacementScope("global");
const SIDEBAR = "core/navigation.sidebar-conversations";
const CHROME = "core/conversation.chrome";
const TRAY = "core/conversation.task-tray";
const PROCESS = "core/message.process-blocks";
const TASKS = "core/conversation.tasks";
const TIMESTAMP = "core/navigation.conversation-row-timestamp";

const ADVANCED: Record<string, string[]> = {
  [PROCESS]: ["thinking-block", "work-steps", "answer-body", "turn-sources", "turn-changes"].map((id) => `core/message.${id}`),
  [CHROME]: ["running-status-bar", "goal-bar", "queue-strip"].map((id) => `core/conversation.${id}`),
  [TRAY]: ["bar", "needs", "running", "verify", "parked", "review", "finished", "wrapup", "summary"].map((id) => `core/conversation.task-tray-${id}`),
  [SIDEBAR]: ["direction-todos", "direction-details", "row-todo-tag", "row-machine", "row-origin", "row-timestamp", "row-secondary-hints", "row-direction-badge"]
    .map((id) => `core/navigation.conversation-${id}`),
};
const ADVANCED_IDS = Object.values(ADVANCED).flat();
/** Recommended, not adopted yet: the overall recommendation has something to add among the advanced controls. */
const NOT_ADOPTED = new Set(["core/conversation.goal-bar", "core/conversation.task-tray-needs"]);

function snapshot(overrides: UIPlacementBucket[] = [
  { region_id: uIPlacementRegionID("core/conversation.header"), scope: REGULAR, entries: [{ id: uIPlacementID(TASKS), visibility: "hidden" }] },
  { region_id: uIPlacementRegionID(SIDEBAR), scope: REGULAR, entries: [{ id: uIPlacementID(TIMESTAMP), visibility: "hidden" }] },
  { region_id: uIPlacementRegionID(PROCESS), scope: REGULAR, entries: [{ id: uIPlacementID("core/message.work-steps"), visibility: "hidden" }] },
  { region_id: uIPlacementRegionID(TRAY), scope: REGULAR, entries: [{ id: uIPlacementID("core/conversation.task-tray-running"), visibility: "hidden" }] },
]): client.PublicPlacements {
  const buckets = (adoptedOnly: boolean): UIPlacementBucket[] => WORKBENCH_REGIONS
    .filter((region) => region.id in ADVANCED || region.id === "core/conversation.header")
    .map((region) => ({
      region_id: uIPlacementRegionID(region.id), scope: GLOBAL,
      entries: region.items
        .filter((item) => !item.hostProtected && !(adoptedOnly && NOT_ADOPTED.has(item.id)))
        .map((item) => ({ id: uIPlacementID(item.id), visibility: "pinned" as const, binding: { hosts: ["web"] as "web"[] } })),
    }));
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("r1"), baseline: buckets(true), overrides,
    },
    recommendation: { digest: "d1", baseline: buckets(false) },
  };
}

const flush = async (times = 14) => { for (let i = 0; i < times; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); }); };
/** Long enough for the frames in which a located control is looked for. */
const frames = async () => { for (let i = 0; i < 4; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 60)); }); };
const find = (selector: string) => document.querySelector<HTMLElement>(selector);
const byId = (id: string) => find(`[data-testid="${id}"]`);
const canvas = (id: string) => find(`[data-uil-slot] [data-ui-placement="${id}"], [data-uil-slot][data-ui-placement="${id}"]`);
/** Every control on the canvas and in the lists, read in one pass. */
const shownIds = () => ({
  canvas: new Set([...document.querySelectorAll<HTMLElement>("[data-uil-slot] [data-ui-placement]")].map((el) => el.dataset.uiPlacement)),
  lists: new Set([...document.querySelectorAll<HTMLElement>("[data-deck-row]")].map((el) => el.dataset.deckRow)),
});
const advancedSwitch = () => byId("uil-advanced-toggle") as HTMLButtonElement;
const isOn = () => advancedSwitch().getAttribute("aria-checked") === "true";
const click = async (element: Element | null) => { expect(element).not.toBeNull(); await act(async () => (element as HTMLElement).click()); await flush(); };
const hiddenCount = () => Number(byId("uil-hud-hidden-count")?.textContent ?? 0);
const filterText = (filter: string) => find(`[data-feed-filter="${filter}"]`)!.textContent!;
const numberIn = (text: string) => Number(/\d+/.exec(text)![0]);
const search = async (text: string) => {
  const input = byId("uil-search-input") as HTMLInputElement;
  await act(async () => {
    input.focus();
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
};

let host: HTMLDivElement;
let root: Root;
let patch: ReturnType<typeof vi.spyOn>;
let fetchSpy: ReturnType<typeof vi.fn>;

const mount = async () => { root = createRoot(host); await act(async () => root.render(<InterfaceLayoutPage />)); await flush(); };

beforeAll(async () => { await loadPages(); }, 60_000);

beforeEach(async () => {
  localStorage.clear();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("IntersectionObserver", class { observe() {} unobserve() {} disconnect() {} });
  fetchSpy = vi.fn(async () => Response.json({}));
  vi.stubGlobal("fetch", fetchSpy);
  await initI18n("en");
  vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(snapshot());
  vi.spyOn(client, "usePublicUIPlacementsReadOnly").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacements").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacementsReadOnly").mockReturnValue("not_ready");
  patch = vi.spyOn(client, "patchPublicUIPlacements").mockResolvedValue({ status: "saved", revision: uIPlacementRevision("r2") });
  host = document.createElement("div");
  document.body.append(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetSidebarRowDisplay();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

it("marks exactly the agreed controls", () => {
  const marked = WORKBENCH_REGIONS.flatMap((region) => region.items.filter((item) => item.advanced).map((item) => `${region.id} ${item.id}`));
  expect(marked.sort()).toEqual(Object.entries(ADVANCED).flatMap(([region, ids]) => ids.map((id) => `${region} ${id}`)).sort());
  root = createRoot(host);
});

describe("the switch", () => {
  it("is off by default and remembered in this browser", async () => {
    await mount();
    expect(advancedSwitch().getAttribute("role")).toBe("switch");
    expect(advancedSwitch().title).toBe("Show controls that are rarely adjusted");
    expect(isOn()).toBe(false);
    expect(localStorage.getItem(KEY)).toBeNull();
    await click(advancedSwitch());
    expect(isOn()).toBe(true);
    act(() => root.unmount());
    await mount();
    expect(isOn()).toBe(true);
    await click(advancedSwitch());
    act(() => root.unmount());
    await mount();
    expect(isOn()).toBe(false);
  });

  it("starts off and still works when the browser refuses storage", async () => {
    const refuse = () => { throw new Error("refused"); };
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(refuse);
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(refuse);
    await mount();
    expect(isOn()).toBe(false);
    await click(advancedSwitch());
    expect(isOn()).toBe(true);
  });

  it("says how many advanced controls are customized, and nothing when none is", async () => {
    await mount();
    expect(find(".uil-advanced-label")!.textContent).toBe("Advanced options · 3 customized");
    expect(advancedSwitch().getAttribute("aria-label")).toBe("Advanced options · 3 customized");
    // The order of the task tray is a setting of its own: with the region left out, only this tells.
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(snapshot([
      { region_id: uIPlacementRegionID(TRAY), scope: REGULAR, order: [uIPlacementID("core/conversation.task-tray-summary")] },
    ]));
    await act(async () => root.render(<InterfaceLayoutPage />));
    expect(find(".uil-advanced-label")!.textContent).toBe("Advanced options · 1 customized");
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(snapshot([]));
    await act(async () => root.render(<InterfaceLayoutPage />));
    expect(find(".uil-advanced-label")!.textContent).toBe("Advanced options");
  });

  it("writes nothing and keeps the canvas where it is", async () => {
    await mount();
    await click(byId("uil-zoom-in"));
    const frame = () => byId("uil-zoom-reset")!.textContent + [...document.querySelectorAll<HTMLElement>("[class*=uil-stage]")].map((el) => el.getAttribute("style")).join("|");
    const before = frame();
    fetchSpy.mockClear();
    await click(advancedSwitch());
    expect(frame()).toBe(before);
    await click(advancedSwitch());
    expect(frame()).toBe(before);
    expect(patch).not.toHaveBeenCalled();
    expect(fetchSpy).not.toHaveBeenCalled();
  });
});

describe("what the workbench shows", () => {
  it("leaves the advanced controls out of the canvas and lists, and shows them all when on", async () => {
    await mount();
    await click(byId("uil-show-hidden-toggle"));
    const off = shownIds();
    expect(ADVANCED_IDS.filter((id) => off.canvas.has(id) || off.lists.has(id))).toEqual([]);
    expect(find(`[data-uil-slot="${TRAY}"]`)).toBeNull();
    expect(find(`[data-feed-slot="${TRAY}"]`)).toBeNull();
    // Their neighbours stay.
    for (const id of ["core/message.background-activity", "core/conversation.topics-bar", "core/navigation.conversation-recent-section"]) {
      expect(off.canvas.has(id) && off.lists.has(id), id).toBe(true);
    }
    await click(advancedSwitch());
    const on = shownIds();
    // The tray's bar is the tray itself: it has a row, and its capsules stand for it on the canvas.
    expect(ADVANCED_IDS.filter((id) => !on.canvas.has(id))).toEqual(["core/conversation.task-tray-bar"]);
    expect(ADVANCED_IDS.filter((id) => !on.lists.has(id))).toEqual([]);
  });

  it("leaves them out of the filters and counts too", async () => {
    await mount();
    const counts = () => ({ hud: hiddenCount(), hidden: numberIn(filterText("hidden")), modified: numberIn(filterText("modified")), all: numberIn(filterText("all")) });
    const off = counts();
    await click(advancedSwitch());
    // Three advanced controls are hidden, in three regions; the tray adds one region to the list.
    expect(counts()).toEqual({ hud: off.hud + 3, hidden: off.hidden + 3, modified: off.modified + 3, all: off.all + 1 });
    await click(advancedSwitch());
    await click(find('[data-feed-filter="modified"]'));
    expect([...document.querySelectorAll<HTMLElement>("[data-feed-slot]")].map((el) => el.dataset.feedSlot)).toEqual(["core/conversation.header"]);
  });

  it("keeps a plain reply that cannot be selected", async () => {
    await mount();
    const reply = byId("uil-preview-plain-reply")!;
    expect(reply.textContent).not.toBe("");
    expect(reply.closest("[data-uil-slot], [data-ui-placement]")).toBeNull();
    const active = () => [...document.querySelectorAll<HTMLElement>("[data-zone-active]")].map((el) => el.dataset.uilSlot);
    const before = active();
    await click(reply);
    expect(active()).toEqual(before);
    expect(byId("uil-region-popover")).toBeNull();
    expect(canvas("core/message.copy")).not.toBeNull();
    await click(advancedSwitch());
    expect(byId("uil-preview-plain-reply")).toBeNull();
  });

  it("does not mention row details hidden on this browser while they are left out", async () => {
    // Hiding on one browser only applies while the layout is read-only.
    vi.mocked(client.usePublicUIPlacementsReadOnly).mockReturnValue("unsupported");
    setSidebarRowDisplayOption("timestamp", false);
    await mount();
    expect(byId("uil-preview-local-row-mask")).toBeNull();
    await click(advancedSwitch());
    expect(byId("uil-preview-local-row-mask")).not.toBeNull();
  });
});

describe("reaching an advanced control", () => {
  it("search finds it, says it is advanced, turns the switch on and selects it", async () => {
    await mount();
    // Browsing without a query follows the switch.
    await act(async () => byId("uil-search-input")!.focus());
    await flush();
    await click(byId("uil-search-filter-hidden"));
    expect(find(`[data-search-result="${TIMESTAMP}"]`)).toBeNull();
    const browsed = numberIn(byId("uil-search-filter-hidden")!.textContent!);

    await search("timestamp");
    const hit = find(`[data-search-result="${TIMESTAMP}"]`);
    expect(hit?.querySelector("[data-search-advanced]")?.textContent).toBe("Advanced");
    await click(hit);
    await frames();
    expect(isOn()).toBe(true);
    expect(localStorage.getItem(KEY)).toBe("1");
    expect(find(`[data-feed-slot="${SIDEBAR}"]`)!.dataset.selectedItem).toBe(TIMESTAMP);
    expect(canvas(TIMESTAMP)!.dataset.uiFocused).toBe("true");
    expect(byId("uil-quick-popover")).not.toBeNull();

    await act(async () => byId("uil-search-input")!.focus());
    await flush();
    expect(numberIn(byId("uil-search-filter-hidden")!.textContent!)).toBe(browsed + 3);
  });

  it("locating the all-advanced region turns the switch on too", async () => {
    await mount();
    await search("assistant task tray");
    const region = [...document.querySelectorAll<HTMLElement>('[data-search-kind="region"]')].find((el) => el.dataset.searchResult === TRAY);
    expect(region?.querySelector("[data-search-advanced]")).not.toBeNull();
    await click(region!);
    await frames();
    expect(isOn()).toBe(true);
    expect(find(`[data-uil-slot="${TRAY}"]`)!.dataset.zoneActive).toBe("true");
  });
});

describe("turning it off", () => {
  it("clears a selected advanced control and its popover, and keeps the focus on the switch", async () => {
    localStorage.setItem(KEY, "1");
    await mount();
    await click(canvas("core/message.turn-sources"));
    expect(byId("uil-quick-popover")).not.toBeNull();
    await click(advancedSwitch());
    expect(byId("uil-quick-popover")).toBeNull();
    expect(find("[data-selected-item]")).toBeNull();
    expect(find("[data-ui-focused]")).toBeNull();
    expect(isOn()).toBe(false);
    expect(document.activeElement).toBe(advancedSwitch());
  });

  it("leaves the task tray for a region that is still there", async () => {
    localStorage.setItem(KEY, "1");
    await mount();
    await click(canvas("core/conversation.task-tray-finished"));
    await click(advancedSwitch());
    expect(isOn()).toBe(false);
    expect([...document.querySelectorAll<HTMLElement>('[data-feed-slot][data-active="true"]')].map((el) => el.dataset.feedSlot)).toEqual(["core/conversation.header"]);
  });

  it("keeps the selection of any other control", async () => {
    localStorage.setItem(KEY, "1");
    await mount();
    await click(canvas("core/message.copy"));
    await click(advancedSwitch());
    expect(find('[data-feed-slot="core/message.footer"]')!.dataset.selectedItem).toBe("core/message.copy");
  });
});

describe("plans and writes", () => {
  let controller: WorkbenchController;
  function Harness() { controller = useWorkbenchController(); return null; }
  const harness = async () => { root = createRoot(host); await act(async () => root.render(<Harness />)); };
  const lastOps = () => (patch.mock.calls.at(-1) as [{ operations: unknown[] }])[0].operations;
  const opsOf = async (run: () => void) => { patch.mockClear(); await act(async () => run()); await flush(2); expect(patch).toHaveBeenCalledTimes(1); return lastOps(); };

  async function everything(on: boolean) {
    localStorage.setItem(KEY, on ? "1" : "0");
    await harness();
    expect(controller.navigation.advancedOptions).toBe(on);
    await act(async () => controller.navigation.setPendingCopyTarget(uIPlacementScope("web:compact")));
    const shown = (id: string) => controller.layout.shownRegionsById.get(id)!;
    const out = {
      overall: controller.overallAdoption.plan,
      preset: controller.preset.plan,
      restore: controller.restore.resetPlan,
      copy: controller.copyDiff.plan,
      canReset: [PROCESS, SIDEBAR, CHROME].map((id) => controller.status.canResetRegion(shown(id))),
      resetSidebar: await opsOf(() => controller.edits.handleResetRegion(shown(SIDEBAR))),
      resetProcess: await opsOf(() => controller.edits.handleResetRegion(shown(PROCESS))),
    };
    act(() => root.unmount());
    return out;
  }

  it("are the same with the switch off and on", async () => {
    const off = await everything(false);
    const on = await everything(true);
    expect(off).toEqual(on);
    // And they do cover the advanced controls.
    for (const part of [off.overall, off.restore, off.copy]) expect(JSON.stringify(part)).toContain("core/conversation.task-tray-");
    expect(JSON.stringify(off.overall)).toContain("core/conversation.goal-bar");
    expect(JSON.stringify(off.resetSidebar)).toContain(TIMESTAMP);
    expect(off.canReset).toEqual([true, true, false]);
    root = createRoot(host);
  });

  it("moving a control one step passes over the controls that are left out", async () => {
    await harness();
    const recent = "core/navigation.conversation-recent-section";
    const direction = "core/navigation.conversation-create-direction";
    const shown = controller.layout.shownRegionsById.get(SIDEBAR)!;
    const ops = await opsOf(() => controller.edits.handleReorder(shown, direction, -1));
    // Eight advanced controls lie between the two: one step still puts it before the control above it on screen.
    expect(ops).toEqual([expect.objectContaining({ op: "move_before", target: expect.objectContaining({ id: direction }), before_id: recent })]);
  });
});
