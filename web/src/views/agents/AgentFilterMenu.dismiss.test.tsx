// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DEFAULT_DIMENSION_FILTERS, NO_FACETS } from "../../lib/agent-chatlist-filter";
import { AgentFilterButton } from "./AgentChatListControls";

const gate = vi.hoisted(() => ({ release: () => {} }));
vi.mock("./AgentFilterMenu", async (load) => {
  await new Promise<void>((resolve) => { gate.release = resolve; });
  return load();
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

it("cancels outside-click and Escape while the filter menu chunk is pending", async () => {
  await act(async () => root.render(
    <AgentFilterButton filters={DEFAULT_DIMENSION_FILTERS} onChange={() => {}} facets={NO_FACETS} chatList={false} onToggleChatList={() => {}} />,
  ));
  const button = () => host.querySelector<HTMLButtonElement>('[data-testid="agent-filter-button"]')!;
  const expanded = () => button().getAttribute("aria-expanded");
  await act(async () => button().click());
  expect(expanded()).toBe("true");
  act(() => document.dispatchEvent(new Event("pointerdown", { bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  await act(async () => button().click());
  expect(expanded()).toBe("true");
  act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await vi.waitFor(() => expect(expanded()).toBe("false"));

  await act(async () => {
    gate.release();
    await vi.dynamicImportSettled();
  });
  expect(document.querySelector('[role="menu"]')).toBeNull();
});
