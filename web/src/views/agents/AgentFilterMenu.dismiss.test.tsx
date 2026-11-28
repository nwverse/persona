// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DEFAULT_DIMENSION_FILTERS, NO_FACETS } from "../../lib/agent-chatlist-filter";
import { overlayDepth } from "../../lib/back-close";
import { NARROW_QUERY } from "../../ui/overlay";
import { AgentFilterButton } from "./AgentChatListControls";

const gate = vi.hoisted(() => ({ release: () => {} }));
vi.mock("./AgentFilterMenu", async (load) => {
  await new Promise<void>((resolve) => { gate.release = resolve; });
  return load();
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
let narrow = false;
type MediaListener = (event: MediaQueryListEvent) => void;
const mediaListeners = new Set<MediaListener>();
const setNarrow = (next: boolean) => {
  narrow = next;
  mediaListeners.forEach((listener) => listener({} as MediaQueryListEvent));
};

beforeEach(() => {
  narrow = false;
  mediaListeners.clear();
  history.replaceState(null, "", "/");
  window.matchMedia = ((query: string) => ({
    get matches() { return query === NARROW_QUERY && narrow; },
    media: query,
    onchange: null,
    addEventListener(type: string, listener: MediaListener) { if (type === "change") mediaListeners.add(listener); },
    removeEventListener(type: string, listener: MediaListener) { if (type === "change") mediaListeners.delete(listener); },
    addListener(listener: MediaListener) { mediaListeners.add(listener); },
    removeListener(listener: MediaListener) { mediaListeners.delete(listener); },
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

it("moves pending Back handling with the viewport width", async () => {
  await act(async () => root.render(
    <AgentFilterButton filters={DEFAULT_DIMENSION_FILTERS} onChange={() => {}} facets={NO_FACETS} chatList={false} onToggleChatList={() => {}} />,
  ));
  const button = () => host.querySelector<HTMLButtonElement>('[data-testid="agent-filter-button"]')!;
  const expanded = () => button().getAttribute("aria-expanded");

  await act(async () => button().click());
  act(() => setNarrow(true));
  await act(async () => Promise.resolve());
  await act(async () => history.back());
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  await act(async () => button().click());
  act(() => setNarrow(false));
  await act(async () => Promise.resolve());
  await act(async () => history.back());
  await act(async () => Promise.resolve());
  expect(expanded()).toBe("true");

  await act(async () => {
    gate.release();
    await vi.dynamicImportSettled();
  });
  await vi.waitFor(() => expect(document.querySelector('[role="menu"]')).not.toBeNull());
});

it("cancels Tab, outside-click, Back and plain Escape while the filter chunk is pending, but not IME Escape", async () => {
  await act(async () => root.render(
    <AgentFilterButton filters={DEFAULT_DIMENSION_FILTERS} onChange={() => {}} facets={NO_FACETS} chatList={false} onToggleChatList={() => {}} />,
  ));
  const button = () => host.querySelector<HTMLButtonElement>('[data-testid="agent-filter-button"]')!;
  const expanded = () => button().getAttribute("aria-expanded");

  await act(async () => button().click());
  expect(expanded()).toBe("true");
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, ctrlKey: true })));
  expect(expanded()).toBe("true");
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, isComposing: true })));
  expect(expanded()).toBe("true");
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  await act(async () => button().click());
  act(() => document.dispatchEvent(new Event("pointerdown", { bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  await act(async () => button().click());
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, isComposing: true })));
  await act(async () => Promise.resolve());
  expect(expanded()).toBe("true");
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  act(() => setNarrow(true));
  await act(async () => root.unmount());
  root = createRoot(host);
  await act(async () => root.render(
    <AgentFilterButton filters={DEFAULT_DIMENSION_FILTERS} onChange={() => {}} facets={NO_FACETS} chatList={false} onToggleChatList={() => {}} />,
  ));
  await act(async () => button().click());
  await act(async () => {
    history.back();
    window.dispatchEvent(new PopStateEvent("popstate"));
  });
  await vi.waitFor(() => expect(expanded()).toBe("false"));
  act(() => setNarrow(false));

  await act(async () => button().click());
  const input = document.createElement("input");
  document.body.append(input);
  input.focus();
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));
  expect(document.activeElement).toBe(input);
  input.remove();

  await act(async () => {
    gate.release();
    await vi.dynamicImportSettled();
  });
  expect(document.querySelector('[role="menu"]')).toBeNull();
});

it("hands narrow Back to the loaded menu without a duplicate history entry", async () => {
  act(() => setNarrow(true));
  await act(async () => root.render(
    <AgentFilterButton filters={DEFAULT_DIMENSION_FILTERS} onChange={() => {}} facets={NO_FACETS} chatList={false} onToggleChatList={() => {}} />,
  ));
  const button = () => host.querySelector<HTMLButtonElement>('[data-testid="agent-filter-button"]')!;
  await act(async () => button().click());
  await act(async () => {
    gate.release();
    await vi.dynamicImportSettled();
  });
  await vi.waitFor(() => expect(document.querySelector('[role="menu"]')).not.toBeNull());
  expect(overlayDepth(history.state)).toBe(1);

  act(() => document.dispatchEvent(new Event("pointerdown", { bubbles: true })));
  await vi.waitFor(() => expect(button().getAttribute("aria-expanded")).toBe("false"));
  await act(async () => history.back());
  await vi.waitFor(() => expect(overlayDepth(history.state)).toBe(0));
});
