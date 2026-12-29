// @vitest-environment jsdom
// SettingsSelect (#49039): an elevated surface trigger that opens the shared Menu popover with radio rows.
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SettingsSelect, type SettingsSelectOption } from "./SettingsSelect";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const OPTIONS: SettingsSelectOption[] = [
  { value: "a", label: "Apple" },
  { value: "b", label: "Banana" },
  { value: "c", label: "Cherry", disabled: true },
];

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  window.matchMedia = ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  // jsdom has no CSS.escape; the menu's outside-press check calls it
  const css = ((globalThis as { CSS?: Partial<typeof CSS> }).CSS ??= {});
  css.escape ??= (s: string) => s.replace(/[^\w-]/g, (c) => `\\${c}`);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

function Harness({ onChange = () => {}, disabled = false, options = OPTIONS, initial = "b" }: { onChange?: (value: string) => void; disabled?: boolean; options?: SettingsSelectOption[]; initial?: string }) {
  const [value, setValue] = useState(initial);
  return (
    <SettingsSelect
      value={value}
      options={options}
      onChange={(next) => {
        onChange(next);
        setValue(next);
      }}
      ariaLabel="Fruit"
      disabled={disabled}
    />
  );
}

const trigger = () => host.querySelector<HTMLButtonElement>('button[aria-label="Fruit"]')!;
const menu = () => document.querySelector<HTMLElement>("[data-menu]");
const items = () => [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
const press = (el: Element, key: string) => {
  const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
  act(() => void el.dispatchEvent(event));
  return event;
};

describe("SettingsSelect", () => {
  it("shows the selected option on an elevated trigger", () => {
    act(() => root.render(<Harness />));
    const button = trigger();
    expect(button.getAttribute("aria-haspopup")).toBe("menu");
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(button.textContent).toBe("Banana");
    for (const cls of ["bg-surface", "shadow-btn", "pointer-coarse:min-h-11"]) expect(button.classList.contains(cls), cls).toBe(true);
    expect(button.innerHTML).not.toContain("rotate-180");
  });

  it("opens a radio menu, applies the choice and closes", () => {
    const onChange = vi.fn();
    act(() => root.render(<Harness onChange={onChange} />));
    act(() => trigger().click());
    expect(trigger().getAttribute("aria-expanded")).toBe("true");
    expect(trigger().querySelector(".rotate-180")).not.toBeNull();
    expect(menu()).not.toBeNull();
    expect(items().map((item) => [item.textContent, item.getAttribute("aria-checked"), item.disabled])).toEqual([
      ["Apple", "false", false],
      ["Banana", "true", false],
      ["Cherry", "false", true],
    ]);

    act(() => items()[0].click());
    expect(onChange).toHaveBeenCalledWith("a");
    expect(trigger().textContent).toBe("Apple");
    expect(menu()).toBeNull();
    expect(trigger().getAttribute("aria-expanded")).toBe("false");

    // Choosing the option already selected closes without writing again.
    act(() => trigger().click());
    act(() => items()[0].click());
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(menu()).toBeNull();
  });

  it("keeps a disabled trigger closed and ignores disabled options", () => {
    const onChange = vi.fn();
    act(() => root.render(<Harness onChange={onChange} />));
    act(() => trigger().click());
    act(() => items()[2].click());
    expect(onChange).not.toHaveBeenCalled();
    expect(trigger().textContent).toBe("Banana");
    act(() => root.unmount());

    host.textContent = "";
    root = createRoot(host);
    act(() => root.render(<Harness onChange={onChange} disabled />));
    act(() => trigger().click());
    expect(trigger().disabled).toBe(true);
    expect(menu()).toBeNull();
    expect(press(trigger(), "ArrowDown").defaultPrevented).toBe(false);
    expect(menu()).toBeNull();
  });

  it("opens from the keyboard, moves with the arrows and picks with Enter", () => {
    const onChange = vi.fn();
    act(() => root.render(<Harness onChange={onChange} />));
    const opened = press(trigger(), "ArrowDown");
    expect(opened.defaultPrevented).toBe(true);
    expect(menu()).not.toBeNull();
    const active = document.activeElement!;
    press(active, "ArrowDown");
    press(active, "Enter");
    expect(onChange).toHaveBeenCalledWith("a");
    expect(trigger().textContent).toBe("Apple");
    expect(menu()).toBeNull();
  });

  it("closes on Escape and gives the focus back to the trigger", () => {
    act(() => root.render(<Harness />));
    press(trigger(), "ArrowUp");
    expect(menu()).not.toBeNull();
    press(document.activeElement!, "Escape");
    expect(menu()).toBeNull();
    expect(document.activeElement).toBe(trigger());
  });

  it("keeps per-option language tags and label classes on the trigger and menu rows", () => {
    const options: SettingsSelectOption[] = [
      { value: "zh-Hans", label: "简体中文", lang: "zh-Hans", labelClassName: "font-system" },
      { value: "en", label: "English", lang: "en" },
    ];
    act(() => root.render(<Harness options={options} initial="en" />));
    const label = trigger().querySelector<HTMLElement>("span[lang]")!;
    expect(label.lang).toBe("en");
    expect(label.classList.contains("font-system")).toBe(false);
    act(() => trigger().click());
    const zh = items().find((item) => item.textContent === "简体中文")!.querySelector<HTMLElement>("[lang]")!;
    expect(zh.lang).toBe("zh-Hans");
    expect(zh.classList.contains("font-system")).toBe(true);
  });
});
