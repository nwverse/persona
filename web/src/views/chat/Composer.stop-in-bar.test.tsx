// @vitest-environment jsdom
// The box's stop gives way to the running status bar's Interrupt (Esc) where that shows (2026-12-02): from `sm` (640 px)
// up in an Agent chat the bar has it, so the box draws none, empty or typed; a narrow screen and a chat without the bar
// (a Persona conversation) keep theirs. Its own file: viewport.ts keeps one media list per query, set by the first stub.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { loadPages } from "../../lib/lazy-page";
import { sendDraft } from "../../lib/drafts";

const view = vi.hoisted(() => {
  const state = { wide: true };
  (globalThis as Record<string, unknown>).matchMedia = (q: string) => ({
    get matches() { return q === "(min-width: 640px)" ? state.wide : false; },
    addEventListener() {},
    removeEventListener() {},
  });
  return state;
});
const { Composer } = await import("./Composer");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeAll(async () => {
  await loadPages();
});
beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  act(() => sendDraft("stop-in-bar", { type: "replace", text: "" }));
  vi.unstubAllGlobals();
});

const stop = () => host.querySelectorAll('[data-testid="composer-stop"]').length;
const draw = (props: Partial<React.ComponentProps<typeof Composer>>) =>
  act(() => root.render(<Composer draftKey="stop-in-bar" placeholder="" onSend={async () => true} working onStop={() => {}} {...props} />));
const type = (text: string) => act(() => {
  const box = host.querySelector("textarea")!;
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
  box.dispatchEvent(new Event("input", { bubbles: true }));
});

describe("the box's stop and the status bar's Interrupt", () => {
  it("draws no stop on a wide screen while the bar shows Interrupt, empty or typed", () => {
    view.wide = true;
    draw({ stopInBar: true });
    expect(stop()).toBe(0);
    type("one more thing");
    expect(stop()).toBe(0); // no second stop beside the queue button either
    expect(host.querySelector('[data-testid="composer-send"]')).not.toBeNull();
  });

  it("keeps its stop on a narrow screen, where the bar hides its Interrupt", () => {
    view.wide = false;
    draw({ stopInBar: true });
    expect(stop()).toBe(1);
  });

  it("keeps its stops without the bar (a Persona conversation)", () => {
    view.wide = true;
    draw({ stopInBar: false });
    expect(stop()).toBe(1);
    type("one more thing");
    expect(stop()).toBe(1); // the second stop, beside the queue button
  });
});
