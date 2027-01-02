// @vitest-environment jsdom
// A model listed once per context window (`<base>` and `<base>[1m]`) is one row with an independent Context control,
// in the wide columns and in the narrow flyout; a pick sends the chosen window's own model ID and keeps the effort.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PanelProvider, PanelState } from "../../lib/model-panel";

let wide = true;
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({
    get matches() {
      return q === "(any-pointer: fine)" || (wide && q === "(min-width: 768px)");
    },
    media: q,
    addEventListener() {},
    removeEventListener() {},
  });
  Element.prototype.scrollIntoView ??= () => {};
});

const { ModelPanel } = await import("./ModelPanel");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = () => act(async () => {
  for (let i = 0; i < 6; i++) await Promise.resolve();
});

const LEVELS = ["low", "medium", "high", "xhigh"];
const cursor: PanelProvider = {
  id: "cursor",
  name: "Cursor",
  engine: "cursor",
  models: [
    {
      id: "gemini-4-neon",
      name: "Gemini Neon",
      efforts: LEVELS,
      defaultEffort: "high",
      context: 300_000,
      aliases: LEVELS.map((e) => `gemini-4-neon-${e}`),
    },
    {
      id: "gemini-4-neon[1m]",
      name: "Gemini Neon (1M)",
      efforts: LEVELS,
      defaultEffort: "high",
      context: 1_000_000,
      aliases: LEVELS.map((e) => `gemini-4-neon-${e}[1m]`),
    },
  ],
};
const state: PanelState = { current: { provider: "cursor", model: "gemini-4-neon", effort: "high" }, recommended: ["cursor"] };

let host: HTMLDivElement;
let root: Root;
let anchor: HTMLButtonElement;

beforeEach(() => {
  localStorage.clear();
  wide = true;
  anchor = document.createElement("button");
  document.body.append(anchor);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  anchor.remove();
});

async function open(stateOver: PanelState = state) {
  const onPick = vi.fn(async () => true);
  act(() => root.render(<ModelPanel anchor={anchor} onClose={vi.fn()} providers={[cursor]} state={stateOver} scope="assistant" onPick={onPick} />));
  await flush();
  return onPick;
}

const rows = () => [...document.body.querySelectorAll<HTMLElement>("[data-panel-row]")];
const contextButtons = (root: ParentNode = document.body) => [...root.querySelectorAll<HTMLButtonElement>("[data-panel-context]")];
const labels = (buttons: HTMLButtonElement[]) => buttons.map((b) => b.textContent);

describe("the model panel's independent Context control", () => {
  it("folds the windows into one row and switches them from the columns, keeping the effort", async () => {
    const onPick = await open();
    expect(rows()).toHaveLength(1);
    expect(rows()[0].textContent).toContain("Gemini Neon");
    expect(rows()[0].textContent).not.toContain("(1M)");
    expect(rows()[0].querySelector("[data-row-context]")?.textContent).toBe("300K");
    expect(labels(contextButtons())).toEqual(["300K", "1M"]);
    expect(contextButtons().find((b) => b.getAttribute("aria-pressed") === "true")?.dataset.panelContext).toBe("gemini-4-neon");

    act(() => contextButtons().find((b) => b.dataset.panelContext === "gemini-4-neon[1m]")!.click());
    await flush();
    expect(onPick).toHaveBeenCalledWith({ provider: "cursor", model: "gemini-4-neon[1m]", effort: "high" });
  });

  it("offers the same independent switch in the narrow flyout", async () => {
    wide = false;
    const onPick = await open();
    act(() => document.querySelector<HTMLButtonElement>("[data-row-customize]")!.click());
    await flush();
    const flyout = document.querySelector<HTMLElement>("[data-model-flyout]")!;
    expect(flyout).toBeTruthy();
    expect(labels(contextButtons(flyout))).toEqual(["300K", "1M"]);
    act(() => contextButtons(flyout).find((b) => b.dataset.panelContext === "gemini-4-neon[1m]")!.click());
    await flush();
    expect(onPick).toHaveBeenCalledWith({ provider: "cursor", model: "gemini-4-neon[1m]", effort: "high" });
  });
});