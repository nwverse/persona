// @vitest-environment jsdom
// A call from the new-conversation page end to end in the page (docs/assistant/voice.md 6.14): the real Starter, its
// `starter.trailingAction` slot filled by the voice module, the start's own chunk (views/assistant/start-conversation.ts)
// and the call's hand-off (dialing.ts). Only the wire (lib/assistant-start.ts), the router, the hub's voice and the
// browser's audio are stand-ins. On the main page a typed message never makes a second main start while the call's is
// on its way; a call hung up during the quiet retry tries no more, and one hung up says nothing on the page.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { loadModule, registerModule, resetModulesForTest } from "../../../core/module-host";
import { ApiError } from "../../../lib/api";
import { getState, reset } from "../../../lib/store";
import { takeVoiceCall } from "../../../lib/voice-request";
import { PersonaAssistant } from "../../../views/PersonaAssistant";
import { hangUp } from "../dialing";
import { voice } from "../module";
import type { VoiceProbe } from "../support";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const probe: VoiceProbe = {
  extensions: [{ id: "voice", name: "Voice", kind: "voice", status: "running" }],
  info: { kind: "info", info: { protocol: 2, features: ["target", "runs"], setup: [] } },
};
vi.mock("../support", async (orig) => ({ ...(await orig<typeof import("../support")>()), useVoiceProbe: () => probe }));
vi.mock("../elsewhere", () => ({ callsElsewhere: () => [], useCallsElsewhere: () => [], deviceLabel: () => "", endCallElsewhere: async () => {} }));

type Started = { session: { machine_id: string; session_id: string; assistant?: boolean; status?: string } };
const starts = vi.hoisted(() => [] as { body: Record<string, unknown>; resolve: (r: Started) => void; reject: (e: unknown) => void }[]);
vi.mock("../../../lib/assistant-start", () => ({
  startConversation: (body: Record<string, unknown>) => new Promise<Started>((resolve, reject) => starts.push({ body, resolve, reject })),
}));
const navigate = vi.hoisted(() => vi.fn());
vi.mock("../../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../../lib/router")>()), navigate }));
vi.mock("../../../lib/readiness", async (orig) => ({
  ...(await orig<typeof import("../../../lib/readiness")>()),
  useReadiness: () => ({ readiness: null, probing: false }),
  useReadinessGate: () => ({ step: null, blocked: false, readiness: null, help: () => {}, confirm: () => {} }),
  refreshReadiness: () => Promise.resolve(),
}));

let host: HTMLDivElement;
let root: Root;
const q = (sel: string) => host.querySelector<HTMLElement>(sel);
const box = () => host.querySelector("textarea")!;
const callButton = () => q('[data-testid="composer-voice"][data-voice-mode="start"]');

async function render(fresh: boolean) {
  await act(async () => root.render(<PersonaAssistant fresh={fresh} onToggleSidebar={() => {}} />));
  await vi.waitFor(() => expect(callButton()).not.toBeNull());
}

/** Types into the box and presses Send, as a person would (whatever the box lets through). */
async function typeAndSend(words: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), words);
    box().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="发送"]')?.click());
  await act(async () => box().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
}

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });

beforeEach(async () => {
  reset();
  resetModulesForTest();
  registerModule(voice);
  await loadModule("voice");
  starts.length = 0;
  navigate.mockClear();
  vi.stubGlobal("isSecureContext", true);
  vi.stubGlobal("AudioWorkletNode", function AudioWorkletNode() {});
  vi.stubGlobal("AudioContext", class { resume = async () => {}; close = async () => {}; });
  Object.defineProperty(navigator, "mediaDevices", { configurable: true, value: { getUserMedia: async () => ({}) } });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  // a start a failed test left on its way settles, so its call does not linger into the next test
  for (const s of starts) s.reject(new Error("test over"));
  await settle();
  hangUp();
  act(() => root.unmount());
  host.remove();
  reset();
  resetModulesForTest();
  vi.unstubAllGlobals();
});

describe("a call from the new-conversation page, in the page", () => {
  it("on the main page with no main conversation, sends one main start: a typed message waits for the call's", async () => {
    Object.assign(getState(), { loaded: true, assistant: { machine_id: "hub", main: "", conversations: [] }, assistantError: null });
    await render(false);
    await act(async () => callButton()!.click());
    await vi.waitFor(() => expect(starts).toHaveLength(1));
    expect(starts[0]!.body).toMatchObject({ prompt: "", main: true });
    expect(q('[data-testid="voice-dialing"]')?.getAttribute("data-voice-dialing")).toBe("opening");
    // the box waits while the call's start is on its way: a message typed and sent now goes nowhere yet
    expect(box().disabled).toBe(true);
    await typeAndSend("明天有什么会");
    await settle();
    expect(starts).toHaveLength(1);
    // the call's conversation opens: the page moves to it and asks for the call there
    await act(async () => starts[0]!.resolve({ session: { machine_id: "hub", session_id: "m1", assistant: true, status: "idle" } }));
    await vi.waitFor(() => expect(navigate).toHaveBeenCalledWith(expect.objectContaining({ name: "persona", sid: "m1" })));
    expect(takeVoiceCall("hub", "m1")).toBe(true);
    expect(starts).toHaveLength(1);
  });

  it("on /persona/new, opens a new conversation with no first message and hands the call to it", async () => {
    Object.assign(getState(), { loaded: true, assistant: { machine_id: "hub", main: "c1", conversations: [] }, assistantError: null });
    await render(true);
    await act(async () => callButton()!.click());
    await vi.waitFor(() => expect(starts).toHaveLength(1));
    expect(starts[0]!.body.prompt).toBe("");
    expect(starts[0]!.body.main).toBeUndefined();
    await act(async () => starts[0]!.resolve({ session: { machine_id: "hub", session_id: "n1", assistant: true, status: "idle" } }));
    await vi.waitFor(() => expect(navigate).toHaveBeenCalledWith(expect.objectContaining({ name: "persona", sid: "n1" })));
    expect(takeVoiceCall("hub", "n1")).toBe(true);
  });

  it("tries no more once the call is hung up during the quiet retry, and says nothing on the page", async () => {
    Object.assign(getState(), { loaded: true, assistant: { machine_id: "hub", main: "c1", conversations: [] }, assistantError: null });
    await render(true);
    await act(async () => callButton()!.click());
    await vi.waitFor(() => expect(starts).toHaveLength(1));
    // the assistant restarting: the start tries again quietly after 2 s
    await act(async () => starts[0]!.reject(new ApiError(503, "assistant restarting", { code: "assistant_offline" })));
    await act(async () => q('[data-testid="voice-dialing-cancel"]')!.click());
    expect(q('[data-testid="voice-dialing"]')?.getAttribute("data-voice-dialing")).toBe("ending");
    await act(async () => { await new Promise((r) => setTimeout(r, 2300)); });
    expect(starts).toHaveLength(1);
    await vi.waitFor(() => expect(q('[data-testid="voice-dialing"]')).toBeNull());
    expect(q('[data-testid="readiness-failure"]')).toBeNull();
    expect(box().disabled).toBe(false);
    expect(navigate).not.toHaveBeenCalled();
  });

  it("leaves the page alone when a hung-up call's start fails", async () => {
    Object.assign(getState(), { loaded: true, assistant: { machine_id: "hub", main: "c1", conversations: [] }, assistantError: null });
    await render(true);
    await act(async () => callButton()!.click());
    await vi.waitFor(() => expect(starts).toHaveLength(1));
    await act(async () => q('[data-testid="voice-dialing-cancel"]')!.click());
    await act(async () => starts[0]!.reject(new ApiError(409, "no launcher", { code: "launcher_missing" })));
    await vi.waitFor(() => expect(q('[data-testid="voice-dialing"]')).toBeNull());
    await settle();
    expect(q('[data-testid="readiness-failure"]')).toBeNull();
    expect(box().disabled).toBe(false);
  });
});
