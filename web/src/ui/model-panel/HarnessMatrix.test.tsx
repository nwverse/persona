// @vitest-environment jsdom
// A gateway's engines × models in the model panel: one cell picks both, one that can't run or isn't known never does and
// says why, the columns sort by use with missing figures last, and arrow keys walk the grid. It is an optional view:
// hidden, or not known to the hub, it leaves each engine a row of its own.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { matrixColumns, matrixCurrent, type LauncherGateway } from "../../lib/launcher-gateways";
import type { PanelProvider, PanelState } from "../../lib/model-panel";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { t } from "../../i18n";

const wide = vi.hoisted(() => {
  const w = { on: true };
  (globalThis as Record<string, unknown>).matchMedia = (q: string) => ({ get matches() { return q === "(any-pointer: fine)" || (w.on && q === "(min-width: 768px)"); }, media: q, addEventListener() {}, removeEventListener() {} });
  return w;
});
const { ModelPanel } = await import("./ModelPanel");
const { panelStoreKey } = await import("./store");
const client = await import("../../lib/ui-placements-client");
const { MODEL_ENGINE_MATRIX, MODEL_PICKER_VIEWS_REGION, engineMatrixPlacementBinding, projectModelPickerViews } = await import("../../views/chat/engine-matrix-placements");
const placed = (visibility: "hidden" | "more" | "pinned", chosen?: "hidden" | "pinned") => {
  const regions = (value: string) => ["web:regular", "web:compact"].map((scope) => ({ scope, region_id: MODEL_PICKER_VIEWS_REGION, entries: [{ id: MODEL_ENGINE_MATRIX, visibility: value, binding: { hosts: ["web"] } }] }));
  return { layout: { baseline: [], overrides: chosen ? regions(chosen) : [] }, recommendation: { baseline: regions(visibility) } } as unknown as PublicPlacements;
};
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView ??= () => {};

const gateway: LauncherGateway = {
  id: "team", name: "Team Gateway", use_days: 30, uses_at: new Date().toISOString(),
  models: [{ id: "claude-opus-5-5", name: "Opus 5.5", uses: 3 }, { id: "gpt-6.1-sol", name: "GPT-6.1 Sol", uses: 40 }, { id: "gemini-4-neon", name: "Gemini 4 Neon" }],
  harnesses: [
    { runtime: "claude", name: "Claude Code", launcher: "team", state: "ready", cells: {
      "claude-opus-5-5": { state: "ready", model: "claude-opus-5-5" }, "gpt-6.1-sol": { state: "unavailable", model: "gpt-6.1-sol", reason: "not offered" }, "gemini-4-neon": { state: "unknown", model: "gemini-4-neon", reason: "not said" } } },
    { runtime: "codex", name: "Codex", launcher: "team-codex", state: "ready", cells: {
      "claude-opus-5-5": { state: "unavailable", model: "claude-opus-5-5", reason: "not offered" }, "gpt-6.1-sol": { state: "ready", model: "gpt-6.1-sol" } } },
    { runtime: "cursor", name: "Cursor", state: "unavailable", reason: "own account only" },
  ],
};
const providers: PanelProvider[] = [
  { id: "claude", name: "Claude Code", engine: "claude", models: [{ id: "opus", name: "Opus", efforts: [] }] },
  { id: "team", name: "Team Gateway", engine: "claude", models: [{ id: "claude-opus-5-5", name: "Opus 5.5", efforts: [] }] },
  { id: "team-codex", name: "Codex · Team Gateway", engine: "codex", models: [{ id: "gpt-6.1-sol", name: "GPT-6.1 Sol", efforts: ["low", "high"] }] },
];
const state: PanelState = { current: { provider: "team", model: "claude-opus-5-5" }, recommended: ["team"] };

let host: HTMLDivElement, root: Root, anchor: HTMLButtonElement;
beforeEach(() => {
  vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(placed("hidden", "pinned"));
  wide.on = true;
  localStorage.clear();
  host = document.body.appendChild(document.createElement("div"));
  anchor = document.body.appendChild(document.createElement("button"));
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); document.body.innerHTML = ""; vi.restoreAllMocks(); });

const show = async (o: { providers?: PanelProvider[]; state?: PanelState; gateways?: LauncherGateway[] } = {}) => {
  const onPick = vi.fn(async () => true);
  await act(async () => root.render(<ModelPanel anchor={anchor} onClose={() => {}} providers={o.providers ?? providers} state={o.state ?? state} scope="assistant" gateways={o.gateways ?? [gateway]} onPick={onPick} />));
  return onPick;
};
const cell = (id: string) => document.querySelector<HTMLButtonElement>(`[data-matrix-cell="${id}"]`)!;
const columns = () => [...document.querySelectorAll("[data-matrix-model]")].map((x) => x.getAttribute("data-matrix-model"));
const said = () => document.querySelector("[data-matrix-said]")!.textContent;

describe("the matrix", () => {
  it("lists the gateway once and picks engine and model with one cell", async () => {
    const onPick = await show();
    expect([...document.querySelectorAll("[data-panel-side]")].map((x) => x.getAttribute("data-panel-side"))).toEqual(["claude", "team"]);
    expect(cell("claude:claude-opus-5-5").dataset.state).toBe("current");
    await act(async () => cell("codex:gpt-6.1-sol").click());
    expect(onPick).toHaveBeenCalledTimes(1);
    expect(onPick).toHaveBeenCalledWith(expect.objectContaining({ provider: "team-codex", model: "gpt-6.1-sol" }));
  });

  it("never picks a cell that can't run or isn't known, and says why", async () => {
    const onPick = await show();
    for (const [id, state, why] of [["claude:gpt-6.1-sol", "unavailable", "not offered"], ["claude:gemini-4-neon", "unknown", "not said"], ["codex:gemini-4-neon", "unknown", t("ui-modelpanel.matrix_unknown")]]) {
      expect(cell(id!).dataset.state).toBe(state);
      expect(cell(id!).getAttribute("aria-disabled")).toBe("true");
      await act(async () => cell(id!).click());
      expect(said()).toContain(why);
    }
    expect(onPick).not.toHaveBeenCalled();
    const cursor = document.querySelector('[data-matrix-row="cursor"]')!;
    expect(cursor.textContent).toContain("own account only");
    expect(cursor.querySelector("button")).toBeNull();
  });

  it("keeps an engine this chat can't take from being picked", async () => {
    const onPick = await show({ providers: providers.map((p) => (p.id === "team-codex" ? { ...p, unavailable: "needs a new chat" } : p)) });
    expect(document.querySelector('[data-matrix-row="codex"]')!.textContent).toContain("needs a new chat");
    expect(cell("codex:gpt-6.1-sol")).toBeNull();
    expect(onPick).not.toHaveBeenCalled();
  });

  it("keeps a provider saved for one engine in its own row, its engine pickable and the others saying why", async () => {
    const solo: LauncherGateway = { id: "solo", name: "Solo Gateway", models: [{ id: "claude-opus-5-5", name: "Opus 5.5" }, { id: "claude-sonnet-5-5", name: "Sonnet 5.5" }], harnesses: [
      { runtime: "claude", name: "Claude Code", launcher: "solo", state: "ready", cells: { "claude-opus-5-5": { state: "ready", model: "claude-opus-5-5" }, "claude-sonnet-5-5": { state: "ready", model: "claude-sonnet-5-5" } } },
      { runtime: "codex", name: "Codex", state: "unavailable", reason: "added for Claude Code only" },
    ] };
    const own: PanelProvider = { id: "solo", name: "Solo Gateway", engine: "claude", models: [{ id: "claude-opus-5-5", name: "Opus 5.5", efforts: [] }, { id: "claude-sonnet-5-5", name: "Sonnet 5.5", efforts: [] }] };
    const onPick = await show({ providers: [...providers, own], gateways: [gateway, solo], state: { ...state, current: { provider: "solo", model: "claude-opus-5-5" } } });
    expect([...document.querySelectorAll("[data-panel-side]")].map((x) => x.getAttribute("data-panel-side"))).toEqual(expect.arrayContaining(["team", "solo"]));
    expect(document.querySelector("[data-harness-matrix]")!.getAttribute("data-harness-matrix")).toBe("solo");
    expect(document.querySelector('[data-matrix-row="codex"]')!.textContent).toContain("added for Claude Code only");
    expect(document.querySelector('[data-matrix-row="codex"] button')).toBeNull();
    await act(async () => cell("claude:claude-sonnet-5-5").click());
    expect(onPick).toHaveBeenCalledWith(expect.objectContaining({ provider: "solo", model: "claude-sonnet-5-5" }));
  });

  it("picks nothing while the chat is busy", async () => {
    const onPick = await show({ state: { ...state, busy: "working" } });
    await act(async () => cell("codex:gpt-6.1-sol").click());
    expect(onPick).not.toHaveBeenCalled();
    expect(said()).toContain("working");
  });

  it("sorts by use with every missing figure said", async () => {
    await show();
    expect(columns()).toEqual(["gpt-6.1-sol", "claude-opus-5-5", "gemini-4-neon"]);
    expect(document.querySelector("[data-harness-matrix]")!.textContent).toContain(t("ui-modelpanel.matrix_uses_scope", { days: 30 }));
    expect(document.querySelector("[data-harness-matrix]")!.textContent).toMatch(new RegExp(t("ui-modelpanel.matrix_updated", { when: ".+" })));
    expect(document.querySelector('[data-matrix-model="gemini-4-neon"]')!.textContent).toContain(t("ui-modelpanel.matrix_no_data"));
    expect(matrixColumns([{ id: "a" }, { id: "b", uses: 0 }, { id: "c", uses: 6 }], "").map((m) => m.id)).toEqual(["c", "b", "a"]);
    expect(matrixColumns(gateway.models!, "gpt sol").map((m) => m.id)).toEqual(["gpt-6.1-sol"]);
  });

  it("walks by arrow keys with one tab stop", async () => {
    await show();
    const stops = () => [...document.querySelectorAll<HTMLElement>("[data-matrix-at]")].filter((x) => x.tabIndex === 0);
    expect(stops()).toEqual([cell("claude:claude-opus-5-5")]);
    const press = (key: string) => act(async () => { document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true })); });
    await act(async () => cell("claude:claude-opus-5-5").focus());
    await press("ArrowLeft");
    expect(document.activeElement).toBe(cell("claude:gpt-6.1-sol"));
    await press("ArrowDown");
    expect(document.activeElement).toBe(cell("codex:gpt-6.1-sol"));
    expect(stops()).toEqual([cell("codex:gpt-6.1-sol")]);
    await press("End");
    await press("ArrowDown");
    expect(document.activeElement!.textContent).toContain("own account only");
  });

  it("works on a narrow screen, and an older hub's list is as before", async () => {
    wide.on = false;
    const onPick = await show();
    expect(document.querySelectorAll('[data-panel-launcher="team"], [data-panel-launcher="team-codex"]').length).toBe(1);
    await act(async () => cell("codex:gpt-6.1-sol").click());
    expect(onPick).toHaveBeenCalledWith(expect.objectContaining({ provider: "team-codex" }));
    await show({ gateways: [] });
    expect(document.querySelector("[data-harness-matrix]")).toBeNull();
    expect(document.querySelectorAll('[data-panel-launcher="team"], [data-panel-launcher="team-codex"]').length).toBe(2);
  });

  it("keeps every favorite beside it, and goes back to the matrix once the last one is removed", async () => {
    const saved = [
      { uid: "f1", provider: "team", model: "claude-opus-5-5" },
      { uid: "f2", provider: "team-codex", model: "gpt-6.1-sol", effort: "low" },
      { uid: "f3", provider: "team-codex", model: "gpt-6.1-sol", effort: "high" },
      { uid: "f4", provider: "claude", model: "opus" },
    ];
    localStorage.setItem(panelStoreKey("assistant", "favorites"), JSON.stringify(saved));
    const onPick = await show();
    expect(document.querySelector("[data-harness-matrix]")).not.toBeNull();
    await act(async () => [...document.querySelectorAll<HTMLElement>("[data-panel-side]")].find((x) => x.dataset.panelSide === "\nsaved")!.click());
    const rows = () => [...document.querySelectorAll<HTMLElement>("[data-panel-quick] [data-panel-row]")];
    expect(rows().map((x) => x.dataset.panelRow)).toEqual(["fav:f1", "fav:f2", "fav:f3", "fav:f4"]);
    expect(document.querySelector("[data-harness-matrix]")).toBeNull();
    for (let left = saved.length; left > 0; left--) {
      expect(rows()).toHaveLength(left);
      const star = rows()[0]!.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-modelpanel.remove_favorite")}"]`)!;
      expect(star.getAttribute("aria-pressed")).toBe("true");
      await act(async () => star.click());
    }
    expect(JSON.parse(localStorage.getItem(panelStoreKey("assistant", "favorites")) ?? "[]")).toEqual([]);
    expect([...document.querySelectorAll<HTMLElement>("[data-panel-side]")].map((x) => x.dataset.panelSide)).toEqual(["claude", "team"]);
    expect(cell("claude:claude-opus-5-5").dataset.state).toBe("current");
    expect(onPick).not.toHaveBeenCalled();
  });

  it("stays off until the owner turns it on, each engine a launcher of its own", async () => {
    expect(engineMatrixPlacementBinding.entries[MODEL_ENGINE_MATRIX].defaultVisibility).toBe("hidden");
    for (const [feed, on] of [[undefined, false], [placed("hidden"), false], [placed("more"), false], [placed("hidden", "pinned"), true], [placed("pinned", "hidden"), false]] as const) {
      expect(projectModelPickerViews(feed, "regular").showEngineMatrix).toBe(on);
      expect(projectModelPickerViews(feed, "compact").showEngineMatrix).toBe(on);
    }
    for (const [feed, w] of [[undefined, true], [placed("hidden"), true], [placed("hidden"), false]] as const) {
      wide.on = w;
      vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(feed);
      const onPick = await show();
      expect(document.querySelector("[data-harness-matrix], [data-matrix-cell]")).toBeNull();
      const rows = w ? "data-panel-side" : "data-panel-launcher";
      expect([...document.querySelectorAll(`[${rows}]`)].map((x) => x.getAttribute(rows))).toEqual(expect.arrayContaining(["claude", "team", "team-codex"]));
      expect(onPick).not.toHaveBeenCalled();
    }
  });

  it("finds the column that runs through a level suffix or a window marker", () => {
    expect(matrixCurrent(gateway, "team", ["opus", "claude-opus-5-5[1m]"])).toEqual({ runtime: "claude", model: "claude-opus-5-5" });
    expect(matrixCurrent(gateway, "team-codex", ["gpt-6.1-sol-high"])).toEqual({ runtime: "codex", model: "gpt-6.1-sol" });
    expect(matrixCurrent(gateway, "claude", ["opus"])).toBeUndefined();
  });
});
