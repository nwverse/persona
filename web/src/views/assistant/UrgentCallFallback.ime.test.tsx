// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { IncomingCallView } from "./IncomingCall";

const { api } = vi.hoisted(() => ({ api: vi.fn(async () => ({})) }));
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));

const { UrgentCallFallback } = await import("./UrgentCallFallback");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const call = { id: "call-1", title: "Release is blocked", machine_id: "box", conversation_id: "s1" } as unknown as IncomingCallView;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  api.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<UrgentCallFallback call={call} onDone={() => {}} />));
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

const field = () => host.querySelector<HTMLInputElement>('[data-testid="walkie-talkie-input"]')!;
const type = (value: string) => act(() => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field(), value);
  field().dispatchEvent(new Event("input", { bubbles: true }));
});
const enter = (init: KeyboardEventInit = {}) => act(async () => {
  field().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true, ...init }));
});
const composition = (kind: "compositionstart" | "compositionend") => act(() => {
  field().dispatchEvent(new CompositionEvent(kind, { bubbles: true }));
});

it("keeps the Enter that accepts an input method's candidate from sending the reply", async () => {
  const now = vi.spyOn(performance, "now").mockReturnValue(1_000);
  composition("compositionstart");
  type("我马上");
  await enter({ isComposing: true });
  await enter({ keyCode: 229 });
  composition("compositionend");
  await enter(); // a browser that ends the composition before this same Enter's keydown
  expect(api).not.toHaveBeenCalled();
  expect(field().value).toBe("我马上");

  now.mockReturnValue(2_000);
  await enter();
  expect(api).toHaveBeenCalledExactlyOnceWith("/machines/box/sessions/s1/send", { method: "POST", json: { text: "我马上" } });
  expect(field().value).toBe("");
});
