// @vitest-environment jsdom
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { acceptBrief } from "../../lib/accept-brief";
import type { TodoAsk } from "../../lib/todos";
import { DecisionRow } from "./DecisionRow";
import { moveDecisionFocus } from "./decision-option-keys";

vi.mock("../../lib/accept-brief", () => ({ acceptBrief: vi.fn() }));

const todo = { id: "schedule", title: "Team walk", origin: "planning" };
const ask: TodoAsk = {
  outcome: "decide", asked_at: "2026-11-10T08:00:00Z", verdict: "Choose a day",
  question: "When should we meet?", recommend: "Monday",
  options: ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday"].map((label) => ({ label, leads_to: "Meet at noon" })),
};
let host: HTMLDivElement;
let root: Root;
const buttons = () => [...host.querySelectorAll("[data-decision-option]")].map((label) => label.closest("button")!);

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("Unexpected request")));
  vi.mocked(acceptBrief).mockReset().mockResolvedValue("accepted");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function render(props: Partial<ComponentProps<typeof DecisionRow>> = {}) {
  act(() => root.render(<DecisionRow todo={todo} ask={ask} trayKeys {...props} />));
}

function press(target: HTMLElement, key: string, init: KeyboardEventInit = {}) {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...init });
  act(() => { target.dispatchEvent(event); });
  return event.defaultPrevented;
}

// jsdom does not synthesize a button's activation click. Supply that default
// only when the key was not consumed, at keydown for Enter and keyup for Space.
async function activate(button: HTMLButtonElement, key: "Enter" | " ") {
  expect(document.activeElement).toBe(button);
  const down = press(button, key);
  await act(async () => {
    if (!down && key === "Enter") button.click();
    const up = button.dispatchEvent(new KeyboardEvent("keyup", { key, bubbles: true, cancelable: true }));
    if (!down && up && key === " ") button.click();
  });
}

describe("Keyboard navigation on a Needs you decision", () => {
  it("only takes an explicit visible recommendation from the open question, with its usual confirmation", async () => {
    const show = (recommend?: string) => {
      act(() => root.render(<div data-choice-start tabIndex={-1} onKeyDown={moveDecisionFocus}>
        <DecisionRow todo={todo} ask={{ ...ask, recommend, why_owner: "visible_to_others" }} trayKeys />
      </div>));
      const row = host.querySelector<HTMLElement>("[data-choice-start]")!;
      act(() => row.focus());
      return row;
    };
    expect(press(show(), "Enter")).toBe(false);
    expect(press(show("Friday"), "Enter")).toBe(false); // overflow
    const row = show("Wednesday");
    press(row, "Enter", { repeat: true });
    expect(document.activeElement).toBe(row);
    expect(press(row, "Enter")).toBe(true);
    expect(document.activeElement).toBe(buttons()[2]);
    expect(host.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
    await activate(buttons()[2], "Enter");
    expect(acceptBrief).toHaveBeenCalledTimes(1);
  });

  it("numbers only the four visible options and wraps in both directions without answering", () => {
    render();
    const options = buttons();
    expect(options).toHaveLength(4);
    for (const [index, button] of options.entries()) {
      const number = button.querySelector("[data-choice-number]")!;
      expect(number.textContent).toBe(String(index + 1));
      expect(number.nextElementSibling?.querySelector("[data-decision-option]")).not.toBeNull();
      expect(button.querySelector("kbd")?.textContent).not.toMatch(/[0-9]/);
    }
    expect(options.map((button) => button.querySelector("kbd[data-choice-key]")?.getAttribute("data-choice-key"))).toEqual(["1", "2", "3", "4"]);
    expect(options.map((button) => button.getAttribute("aria-keyshortcuts"))).toEqual(["1", "2", "3", "4"]);
    act(() => options[0].focus());
    for (const [key, index] of [["4", 3], ["ArrowDown", 0], ["ArrowLeft", 3], ["ArrowRight", 0], ["ArrowUp", 3],
      ["2", 1], ["3", 2], ["1", 0]] as const) {
      expect(press(document.activeElement as HTMLElement, key)).toBe(true);
      expect(document.activeElement).toBe(options[index]);
      expect(options[index].querySelector("kbd")!.textContent).toContain("↵");
      expect(host.querySelector("[data-decision-armed]")).toBeNull();
      expect(acceptBrief).not.toHaveBeenCalled();
    }
    expect(press(options[0], "5")).toBe(false);
    expect(document.activeElement).toBe(options[0]);
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("requires opt-in and focus on this row's own option", () => {
    render({ trayKeys: undefined });
    const [first, second] = buttons();
    act(() => first.focus());
    expect(host.querySelector("[data-choice-key]")).toBeNull();
    expect(press(first, "2")).toBe(false);
    expect(press(first, "ArrowDown")).toBe(false);
    render();
    act(() => first.focus());
    expect(press(second, "3")).toBe(false);
    expect(press(document.body, "2")).toBe(false);
    expect(document.activeElement).toBe(first);
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("keeps the composer dock and the native desktop shell out of the tray shortcuts", () => {
    render({ dock: true });
    expect(host.querySelector("[data-choice-key]")).toBeNull();
    vi.stubGlobal("personaDesktop", {});
    render();
    const [first] = buttons();
    act(() => first.focus());
    expect(host.querySelector("[data-choice-key]")).toBeNull();
    expect(press(first, "2")).toBe(false);
    expect(document.activeElement).toBe(first);
  });

  it("leaves numbers, arrow keys and paste in the written reply", () => {
    render();
    act(() => host.querySelector<HTMLButtonElement>("[data-decision-write]")!.click());
    const reply = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => reply.focus());
    for (const key of ["2", "ArrowDown", "ArrowLeft"]) expect(press(reply, key)).toBe(false);
    const paste = new Event("paste", { bubbles: true, cancelable: true });
    act(() => { reply.dispatchEvent(paste); });
    expect(paste.defaultPrevented).toBe(false);
    expect(document.activeElement).toBe(reply);
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("returns to the question after closing an empty reply without reusing a confirmation", async () => {
    act(() => root.render(<div data-choice-start tabIndex={-1} onKeyDown={moveDecisionFocus}>
      <DecisionRow todo={todo} ask={{ ...ask, why_owner: "visible_to_others" }} trayKeys />
    </div>));
    const row = host.querySelector<HTMLElement>("[data-choice-start]")!;
    const second = buttons()[1];
    act(() => second.focus());
    await activate(second, "Enter");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>("[data-decision-write]")!.click());
    const reply = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => reply.focus());
    expect(host.querySelector("[data-decision-armed]")).toBeNull();
    expect(press(reply, "Escape")).toBe(true);
    expect(document.activeElement).toBe(row);
    expect(press(row, "2")).toBe(true);
    await activate(second, "Enter");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("ignores held, modified and composing keys and yields to a modal", () => {
    render();
    const [first] = buttons();
    act(() => first.focus());
    for (const flags of [{ ctrlKey: true }, { altKey: true }, { shiftKey: true }, { metaKey: true },
      { repeat: true }, { isComposing: true }]) {
      expect(press(first, "2", flags)).toBe(false);
      expect(press(first, "ArrowDown", flags)).toBe(false);
      expect(press(first, "Enter", flags)).toBe(true);
      expect(press(first, " ", flags)).toBe(true);
    }
    const modal = document.createElement("div");
    modal.setAttribute("role", "dialog");
    modal.setAttribute("aria-modal", "true");
    host.append(modal);
    expect(press(first, "2")).toBe(false);
    expect(document.activeElement).toBe(first);
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it.each(["irreversible", "visible_to_others"] as const)("retains both confirmation presses for %s", async (why_owner) => {
    render({ ask: { ...ask, why_owner } });
    const [first, second] = buttons();
    act(() => first.focus());
    press(first, "2");
    expect(host.querySelector("[data-decision-armed]")).toBeNull();
    await activate(second, "Enter");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
    await activate(second, " ");
    expect(acceptBrief).toHaveBeenCalledExactlyOnceWith(todo.id, ask.asked_at, { option: "Tuesday" });
    expect(host.querySelector("[data-decision-done]")).not.toBeNull();
  });

  it.each([["ArrowUp", "ArrowDown"], ["1", "2"]])("disarms the second choice on %s and keeps it disarmed on %s", async (away, back) => {
    render({ ask: { ...ask, options: ask.options?.slice(0, 2), why_owner: "irreversible" } });
    const [first, second] = buttons();
    act(() => first.focus());
    expect(press(first, "2")).toBe(true);
    await activate(second, "Enter");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(second.querySelector('kbd[data-choice-key="2"]')?.textContent).toBe("↵");
    expect(second.querySelector("svg")).toBeNull();
    expect(first.querySelector('kbd[data-choice-key="1"]')?.textContent).toBe("↑");
    expect(press(second, "Enter", { repeat: true })).toBe(true);
    expect(press(second, away)).toBe(true);
    expect(document.activeElement).toBe(first);
    expect(host.querySelector("[data-decision-armed]")).toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
    expect(press(first, back)).toBe(true);
    expect(document.activeElement).toBe(second);
    expect(host.querySelector("[data-decision-armed]")).toBeNull();
    await activate(second, " ");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("does not move focus or answer through a blocked row", () => {
    render({ blocked: true });
    const [first] = buttons();
    expect(first.disabled).toBe(true);
    expect(press(first, "2")).toBe(false);
    act(() => first.click());
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("keeps the first answer in flight exclusive", async () => {
    let finish!: () => void;
    vi.mocked(acceptBrief).mockReturnValueOnce(new Promise((resolve) => { finish = () => resolve("accepted"); }));
    render();
    const [first, second] = buttons();
    act(() => first.focus());
    await activate(first, "Enter");
    expect(buttons().every((button) => button.disabled)).toBe(true);
    expect(press(first, "ArrowDown")).toBe(false);
    act(() => second.click());
    expect(acceptBrief).toHaveBeenCalledExactlyOnceWith(todo.id, ask.asked_at, { option: "Monday" });
    await act(async () => finish());
    expect(host.querySelector("[data-decision-done]")).not.toBeNull();
  });
});
