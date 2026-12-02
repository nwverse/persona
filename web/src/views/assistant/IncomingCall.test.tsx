// @vitest-environment jsdom
// The incoming urgent call card (#20818's web side): shown while the call rings; another device's answer says so and
// goes; Decline and Answer report to the manager (the first answer has the call, a later one gets 409); Answer opens
// the call's conversation and asks for a voice call there; a call that no longer rings is never shown.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../../lib/api";
import { IncomingCall } from "./IncomingCall";

const hub = vi.hoisted(() => ({ handlers: [] as ((m: Record<string, unknown>) => void)[], calls: [] as [string, unknown][], answer: null as unknown, view: {} as Record<string, unknown> }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn(async (path: string, init?: { method?: string; json?: unknown }) => {
    hub.calls.push([path, init?.json]);
    if (init?.method === "POST") {
      if (hub.answer) throw hub.answer;
      return {};
    }
    return hub.view;
  }),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  onHubEvent: (_type: string, h: (m: Record<string, unknown>) => void) => {
    hub.handlers.push(h);
    return () => void (hub.handlers = hub.handlers.filter((x) => x !== h));
  },
}));
const asked = vi.hoisted(() => ({ voice: [] as string[], went: [] as unknown[] }));
vi.mock("../../lib/voice-request", () => ({ requestVoiceCall: (mid: string, sid: string) => void asked.voice.push(`${mid}/${sid}`) }));
vi.mock("../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../lib/router")>()), navigate: (r: unknown) => void asked.went.push(r) }));
vi.mock("../../lib/notify", () => ({ postNotification: () => {}, closeNotification: () => {} }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let gone: ReturnType<typeof vi.fn<() => void>>;

const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};
const card = () => host.querySelector('[data-testid="incoming-call"]');
const tell = (state: string) => act(() => hub.handlers.forEach((h) => h({ type: "urgent_call", id: "call_1", state })));

beforeEach(() => {
  hub.handlers = [];
  hub.calls = [];
  hub.answer = null;
  hub.view = { id: "call_1", title: "云账单扣费失控", state: "ringing", machine_id: "server", conversation_id: "conv_1" };
  asked.voice = [];
  asked.went = [];
  gone = vi.fn<() => void>();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function draw() {
  act(() => root.render(<IncomingCall id="call_1" onGone={gone} />));
  await flush();
}

describe("the incoming call", () => {
  it("shows a ringing call with what it is about", async () => {
    await draw();
    expect(card()?.getAttribute("data-phase")).toBe("ringing");
    expect(card()?.textContent).toContain("云账单扣费失控");
  });

  it("is never shown for a call that no longer rings", async () => {
    hub.view = { ...hub.view, state: "missed" };
    await draw();
    expect(card()).toBeNull();
    expect(gone).toHaveBeenCalled();
  });

  it("says another device answered, then goes; any other end goes at once", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    await draw();
    tell("answered");
    expect(card()?.getAttribute("data-phase")).toBe("elsewhere");
    act(() => vi.advanceTimersByTime(2_100));
    expect(gone).toHaveBeenCalledTimes(1);
    vi.useRealTimers();
    gone.mockClear();
    await draw();
    tell("cancelled");
    expect(gone).toHaveBeenCalledTimes(1);
  });

  it("declines: reports it and goes", async () => {
    await draw();
    act(() => (host.querySelector('[data-testid="incoming-call-decline"]') as HTMLElement).click());
    await flush();
    expect(hub.calls).toContainEqual(["/assistant/calls/call_1/state", { state: "declined" }]);
    expect(gone).toHaveBeenCalled();
  });

  it("answers: reports it, opens the call's conversation and asks for a voice call there", async () => {
    await draw();
    act(() => (host.querySelector('[data-testid="incoming-call-answer"]') as HTMLElement).click());
    await flush();
    expect(hub.calls).toContainEqual(["/assistant/calls/call_1/state", { state: "answered" }]);
    expect(asked.voice).toEqual(["server/conv_1"]);
    expect(asked.went).toHaveLength(1);
    expect(gone).toHaveBeenCalled();
  });

  it("an answer that came second (409) says another device has the call", async () => {
    hub.answer = new ApiError(409, "state", {});
    await draw();
    act(() => (host.querySelector('[data-testid="incoming-call-answer"]') as HTMLElement).click());
    await flush();
    expect(card()?.getAttribute("data-phase")).toBe("elsewhere");
    expect(asked.voice).toEqual([]);
  });
});
