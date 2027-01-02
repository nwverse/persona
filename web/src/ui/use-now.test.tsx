// @vitest-environment jsdom
// useNow's clock stops while the page is hidden and moves on at once when it is shown again (#53206).
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { useNow } from "./atoms";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let visibility: DocumentVisibilityState = "visible";
Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });
const setVisibility = (v: DocumentVisibilityState) => {
  visibility = v;
  document.dispatchEvent(new Event("visibilitychange"));
};

afterEach(() => {
  vi.useRealTimers();
  visibility = "visible";
});

it("ticks while shown, holds no timer while hidden, and catches up when shown again", () => {
  vi.useFakeTimers();
  vi.setSystemTime(0);
  let renders = 0;
  let seen = 0;
  function Clock() {
    renders++;
    seen = useNow(1000);
    return null;
  }
  const host = document.createElement("div");
  const root = createRoot(host);
  act(() => root.render(<Clock />));
  const start = renders;
  for (let i = 0; i < 3; i++) act(() => vi.advanceTimersByTime(1000));
  expect(renders - start).toBe(3);
  expect(seen).toBe(3000);

  act(() => setVisibility("hidden"));
  expect(vi.getTimerCount()).toBe(0);
  const hiddenAt = renders;
  act(() => vi.advanceTimersByTime(60_000));
  expect(renders).toBe(hiddenAt);

  act(() => setVisibility("visible"));
  expect(seen).toBe(63_000);
  expect(vi.getTimerCount()).toBe(1);
  act(() => root.unmount());
  expect(vi.getTimerCount()).toBe(0);
});

it("starts no timer for a clock that is off", () => {
  vi.useFakeTimers();
  function Off() {
    useNow(1000, false);
    return null;
  }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<Off />));
  expect(vi.getTimerCount()).toBe(0);
  act(() => root.unmount());
});

it("follows the document it is drawn in: a Picture-in-Picture clock ticks while the opener tab is hidden", () => {
  vi.useFakeTimers();
  vi.setSystemTime(0);
  const pip = Object.assign(new EventTarget(), { visibilityState: "visible" as DocumentVisibilityState });
  let seen = 0;
  function PipClock() {
    seen = useNow(1000, true, pip as unknown as Document);
    return null;
  }
  act(() => setVisibility("hidden")); // the opener tab
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<PipClock />));
  for (let i = 0; i < 3; i++) act(() => vi.advanceTimersByTime(1000));
  expect(seen).toBe(3000);
  pip.visibilityState = "hidden";
  act(() => pip.dispatchEvent(new Event("visibilitychange")));
  expect(vi.getTimerCount()).toBe(0);
  act(() => root.unmount());
});
