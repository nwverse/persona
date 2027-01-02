// @vitest-environment jsdom
// A hidden tab's views are told about pushed frames at most every HIDDEN_NOTIFY_MS, and at once when it is shown
// again; a shown tab's are told by the next frame, as before (#53206).
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { connect, getState, HIDDEN_NOTIFY_MS, reset, subscribe } from "./store";

vi.mock("./first-screen-gate", () => ({
  afterFirstMessages: () => Promise.resolve(),
  isFirstScreenGateOpen: () => true,
  isMainFirstScreenPending: () => false,
  startupSidebarRead: (_current: unknown, read: () => Promise<void>) => read,
}));

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket | undefined;
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number }) => void) | null = null;
  constructor() { FakeSocket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(msg: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}

let visibility: DocumentVisibilityState = "visible";
Object.defineProperty(document, "visibilityState", { configurable: true, get: () => visibility });

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.setItem("persona.token", "tok");
  vi.stubGlobal("fetch", vi.fn().mockImplementation(() => Promise.resolve(new Response("{}", { status: 200 }))));
  connect();
  const s = FakeSocket.last!;
  s.readyState = 1;
  s.onopen?.();
  s.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1 });
  vi.advanceTimersByTime(200);
});

afterEach(() => {
  reset();
  visibility = "visible";
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const machine = (name: string) => ({ type: "machines", machines: [{ id: "m1", name, online: true }] });

it("tells a hidden tab's views once for a burst of frames, and at once when it is shown", () => {
  visibility = "hidden";
  document.dispatchEvent(new Event("visibilitychange"));
  const told = vi.fn();
  const off = subscribe(told);
  for (let i = 0; i < 5; i++) {
    FakeSocket.last!.push(machine(`name ${i}`));
    vi.advanceTimersByTime(400);
  }
  expect(told).not.toHaveBeenCalled();
  expect(getState().machines?.[0]?.name).toBe("name 4"); // the state itself is current
  vi.advanceTimersByTime(HIDDEN_NOTIFY_MS - 2000);
  expect(told).toHaveBeenCalledTimes(1);

  FakeSocket.last!.push(machine("later"));
  vi.advanceTimersByTime(100); // its derived passes run on the usual schedule; only the views wait
  expect(told).toHaveBeenCalledTimes(1);
  visibility = "visible";
  document.dispatchEvent(new Event("visibilitychange"));
  expect(told).toHaveBeenCalledTimes(2);
  off();
});

it("tells a shown tab's views within the fallback, not the hidden wait", () => {
  const told = vi.fn();
  const off = subscribe(told);
  FakeSocket.last!.push(machine("shown"));
  vi.advanceTimersByTime(100);
  expect(told).toHaveBeenCalledTimes(1);
  off();
});

it("tells the views once when the tab is shown with a held call and a newer frame both pending", () => {
  visibility = "hidden";
  document.dispatchEvent(new Event("visibilitychange"));
  const told = vi.fn();
  const off = subscribe(told);
  FakeSocket.last!.push(machine("held"));
  vi.advanceTimersByTime(100); // the held call waits
  FakeSocket.last!.push(machine("newer")); // a newer frame's fallback is pending too
  visibility = "visible";
  document.dispatchEvent(new Event("visibilitychange"));
  vi.advanceTimersByTime(HIDDEN_NOTIFY_MS * 2);
  expect(told).toHaveBeenCalledTimes(1);
  expect(getState().machines?.[0]?.name).toBe("newer");
  off();
});

it("tells the views within the fallback when the tab is shown with only a newer frame pending", () => {
  visibility = "hidden";
  document.dispatchEvent(new Event("visibilitychange"));
  const told = vi.fn();
  const off = subscribe(told);
  FakeSocket.last!.push(machine("newer"));
  visibility = "visible";
  document.dispatchEvent(new Event("visibilitychange"));
  vi.advanceTimersByTime(100);
  expect(told).toHaveBeenCalledTimes(1);
  vi.advanceTimersByTime(HIDDEN_NOTIFY_MS * 2);
  expect(told).toHaveBeenCalledTimes(1);
  off();
});
