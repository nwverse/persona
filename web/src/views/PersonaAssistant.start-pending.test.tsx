// @vitest-environment jsdom
// What the new-conversation page shows while a first message's start is on its way (#1697) is part of the start's chunk
// (views/assistant/StartPending.tsx in start-conversation.ts, #31254), which the page asks for as it shows. Once that is
// in, a Send draws the message and "Preparing" in the same render as the press. A Send before it is in docks the box
// at once, and the message shows the moment the chunk comes, as the start goes.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getState, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { PersonaAssistant } from "./PersonaAssistant";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

// the start's chunk comes when the test lets it (the first test), as over a slow network; in after that
const chunk = vi.hoisted(() => {
  let arrive!: () => void;
  return { in: new Promise<void>((r) => (arrive = r)), arrive: () => arrive() };
});
vi.mock("./assistant/start-conversation", async (orig) => {
  await chunk.in;
  return orig();
});
type Started = { session: Session };
const starts = vi.hoisted(() => [] as { body: Record<string, unknown> }[]);
vi.mock("../lib/assistant-start", () => ({
  startConversation: (body: Record<string, unknown>) => new Promise<Started>(() => void starts.push({ body })),
}));
vi.mock("../lib/readiness", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../lib/readiness")>()),
  useReadiness: () => ({ readiness: null, probing: false }),
  useReadinessGate: () => ({ step: null, blocked: false, readiness: null, help: () => {}, confirm: () => {} }),
  refreshReadiness: () => Promise.resolve(),
}));

const WORDS = "帮我规划一下这个周末的行程";
let host: HTMLDivElement;
let root: Root;

const box = () => host.querySelector("textarea")!;
const pending = () => host.querySelector("[data-start-pending]");
const type = () =>
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), WORDS);
    box().dispatchEvent(new Event("input", { bubbles: true }));
  });
const sendButton = () => host.querySelector<HTMLButtonElement>('button[aria-label="发送"]')!;
const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });

beforeEach(() => {
  reset();
  starts.length = 0;
  Object.assign(getState(), { loaded: true, assistant: { machine_id: "hub", main: "c1", conversations: [] }, assistantError: null });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

describe("the message on its way, from the start's chunk", () => {
  it("sent before the chunk is in: the box docks at once, and the message shows as the chunk comes and the start goes", async () => {
    await act(async () => root.render(<PersonaAssistant fresh onToggleSidebar={() => {}} />));
    type();
    await act(async () => sendButton().click());
    await settle();
    expect(box().disabled).toBe(true);
    expect(pending()).toBeNull();
    expect(starts).toHaveLength(0);
    chunk.arrive();
    await vi.waitFor(() => expect(starts).toHaveLength(1));
    await vi.waitFor(() => expect(pending()?.querySelector("[data-user-bubble]")?.textContent).toContain(WORDS));
    expect(pending()!.textContent).toContain("正在准备");
    expect(starts[0]!.body).toMatchObject({ prompt: WORDS });
  });

  it("once the chunk is in, draws the message and Preparing in the same render as the press", async () => {
    await act(async () => root.render(<PersonaAssistant fresh onToggleSidebar={() => {}} />));
    await settle();
    type();
    act(() => sendButton().click());
    expect(pending()?.querySelector("[data-user-bubble]")?.textContent).toContain(WORDS);
    expect(pending()!.textContent).toContain("正在准备");
    await vi.waitFor(() => expect(starts).toHaveLength(1));
  });
});
