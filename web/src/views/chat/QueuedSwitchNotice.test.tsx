// @vitest-environment jsdom
// The notice of a switch that waits for the chat's current work: its target, Cancel, and why it failed.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { noteArchived } from "../../lib/agent-archive-state";
import { followConversationSwitch, forgetSharedConversationStates, queuedSwitchChanged, type QueuedSwitch } from "../../lib/conversation-switch";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";

vi.hoisted(() => {
  (globalThis as Record<string, unknown>).matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
const { QueuedSwitchNotice } = await import("./QueuedSwitchNotice");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const flush = () => act(async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); });
const chat = (x: Partial<Session> = {}): Session =>
  ({ machine_id: "m1", session_id: "c1", title: "t", cwd: "/a", status: "working", state: "working", assistant: true, agent: "codex", launcher: "codex", ...x }) as Session;
const waiting = (x: Partial<QueuedSwitch> = {}): QueuedSwitch =>
  ({ operation_id: "op-1", phase: "queued", machine_id: "m2", launcher: "gateway", model: "opus", effort: "max", at: "2026-12-27T00:00:00Z", ...x });
let queued: QueuedSwitch | undefined;
let epoch: number;
let calls: { method: string; url: string }[];
let cancelAnswer: () => Response;
let operationPhase: string;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.useFakeTimers();
  forgetSharedConversationStates();
  toast.mockClear();
  [queued, epoch, calls, operationPhase] = [waiting(), 4, [], "active"];
  cancelAnswer = () => { queued = undefined; return json({ operation_id: "op-1", phase: "cancelled" }); };
  Object.assign(getState(), { features: ["assistant_segments"], machines: [{ id: "m1", name: "Desk", online: true }, { id: "m2", name: "Studio", online: true }] });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const [url, method] = [String(input), init?.method ?? "GET"];
    calls.push({ method, url });
    if (method === "DELETE") return cancelAnswer();
    if (url.includes("/switch/op-1")) return json({ operation_id: "op-1", phase: operationPhase });
    return json({ enabled: true, epoch, queue_switch: true, queued_switch: queued });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

/** A hub that takes a request and never answers: only its caller's signal ends it, as in a browser. */
const silentHub = () => {
  const signals: AbortSignal[] = [];
  let most = 0;
  const fetch = (_: string, init?: RequestInit) => new Promise<Response>((_resolve, reject) => {
    const signal = init!.signal!;
    signals.push(signal);
    most = Math.max(most, signals.filter((s) => !s.aborted).length);
    signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
  });
  return { fetch, signals, most: () => most };
};

const show = async (session = chat()) => { act(() => root.render(<QueuedSwitchNotice session={session} />)); await flush(); };
const notice = () => host.querySelector<HTMLElement>("[data-queued-switch]");
const press = async (key: string) => {
  await act(async () => [...host.querySelectorAll("button")].find((b) => b.textContent === t(key))!.click());
  await flush();
};
const later = async (ms: number) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); await flush(); };

describe("QueuedSwitchNotice", () => {
  it("draws nothing for a chat with no queued switch", async () => {
    queued = undefined;
    await show();
    expect(notice()).toBeNull();
  });

  it("asks nothing for a guest's, archived or read-only chat, or on a hub without segments", async () => {
    await show(chat({ guest: true } as Partial<Session>));
    noteArchived(chat(), true);
    await show();
    act(() => root.render(<></>));
    noteArchived(chat(), false);
    Object.assign(getState(), { readOnlySession: true });
    await show();
    Object.assign(getState(), { readOnlySession: false, features: [] });
    await show();
    expect(notice()).toBeNull();
    expect(calls).toEqual([]);
  });

  it("names the computer, connection, model and effort that wait, and cancels that switch", async () => {
    await show();
    expect(notice()?.dataset.queuedSwitch).toBe("queued");
    for (const part of ["Studio", "gateway", t("lib-session-actions.effort_max")]) expect(notice()?.textContent).toContain(part);
    expect(notice()?.textContent?.toLowerCase()).toContain("opus");
    await press("chat-modelpanel.switch_wait_cancel");
    expect(calls.filter((c) => c.method === "DELETE").map((c) => c.url)).toEqual([expect.stringContaining("/assistant/conversations/c1/switch/op-1?machine_id=m1")]);
    expect(notice()).toBeNull();
    expect(toast).toHaveBeenCalledWith(t("chat-modelpanel.switch_wait_cancelled"), "ok");
  });

  it("keeps the notice and says why when it can no longer be cancelled", async () => {
    await show();
    cancelAnswer = () => json({ error: "It has already moved" }, 409);
    await press("chat-modelpanel.switch_wait_cancel");
    expect(toast).toHaveBeenCalledWith("It has already moved", "error");
    expect(notice()).not.toBeNull();
  });

  it("shows why a switch failed until it is put away", async () => {
    queued = waiting({ phase: "failed", error: "The chosen computer is offline." });
    await show(chat({ status: "idle", state: "idle" }));
    expect(notice()?.getAttribute("role")).toBe("alert");
    expect(notice()?.textContent).toContain("The chosen computer is offline.");
    await press("chat-modelpanel.switch_wait_dismiss");
    expect(notice()).toBeNull();
    expect(toast).not.toHaveBeenCalled();
  });

  it("asks again when an idle chat could not be read on opening, and stops once it could", async () => {
    queued = waiting({ phase: "failed", error: "The chosen computer is offline." });
    const answer = globalThis.fetch;
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "slow" }, 500)));
    await show(chat({ status: "idle", state: "idle" }));
    expect(notice()).toBeNull();
    vi.stubGlobal("fetch", answer);
    await later(15_000);
    expect(notice()?.textContent).toContain("The chosen computer is offline.");
    const read = calls.length;
    await later(60_000);
    expect(calls).toHaveLength(read);
  });

  it("asks an idle chat whose hub refuses ever less often, and still finds it later", async () => {
    const answer = globalThis.fetch;
    const refuse = vi.fn(async () => json({ error: "unavailable" }, 409));
    vi.stubGlobal("fetch", refuse);
    queued = waiting({ phase: "failed", error: "The chosen computer is offline." });
    await show(chat({ status: "idle", state: "idle" }));
    for (let quarter = 0; quarter < 240; quarter++) await later(15_000); // an hour; each step lets the next interval take hold
    expect(refuse.mock.calls.length).toBeGreaterThan(10);
    expect(refuse.mock.calls.length).toBeLessThan(25);
    vi.stubGlobal("fetch", answer);
    await later(240_000);
    expect(notice()?.textContent).toContain("The chosen computer is offline.");
  });

  it("asks again soon when the reading at the end of a turn failed, also after earlier ones", async () => {
    const answer = globalThis.fetch;
    const fail = async () => json({ error: "slow" }, 409);
    queued = undefined;
    await show(); // read once, while it works
    vi.stubGlobal("fetch", vi.fn(fail));
    await later(120_000);
    queued = waiting({ phase: "failed", error: "The chosen computer is offline." });
    await show(chat({ status: "idle", state: "idle" }));
    expect(notice()).toBeNull();
    vi.stubGlobal("fetch", answer);
    await later(30_000);
    expect(notice()?.textContent).toContain("The chosen computer is offline.");
  });

  it("asks again soon after a short turn, whatever failed before it", async () => {
    const answer = globalThis.fetch;
    const [refuse, silent] = [vi.fn(async () => json({ error: "slow" }, 409)), silentHub()];
    vi.stubGlobal("fetch", refuse);
    queued = waiting({ phase: "failed", error: "The chosen computer is offline." });
    const idle = chat({ status: "idle", state: "idle" });
    await show(idle);
    for (let quarter = 0; quarter < 60; quarter++) await later(15_000); // by now it asks every four minutes
    vi.stubGlobal("fetch", silent.fetch);
    await show();
    await later(10_000); // the turn ends before its reading does
    vi.stubGlobal("fetch", refuse);
    await show(idle);
    expect(notice()).toBeNull();
    vi.stubGlobal("fetch", answer);
    await later(15_000);
    expect(notice()?.textContent).toContain("The chosen computer is offline.");
  });

  it.each<[string, Partial<Session>]>([
    ["works", {}],
    ["is idle", { status: "idle", state: "idle" }],
  ])("gives up a reading that gets no answer and asks anew, one at a time, while the chat %s", async (_, x) => {
    const answer = globalThis.fetch;
    const silent = silentHub();
    vi.stubGlobal("fetch", silent.fetch);
    await show(chat(x));
    for (let step = 0; step < 28; step++) await later(5_000); // 140 seconds: two time limits of 45 and the waits of 15 and 30 after them
    expect(silent.signals.length).toBeGreaterThanOrEqual(3);
    expect(silent.signals.slice(0, -1).every((s) => s.aborted)).toBe(true); // the last one may have just ended too
    expect(silent.most()).toBe(1);
    vi.stubGlobal("fetch", answer);
    for (let step = 0; step < 22; step++) await later(5_000);
    expect(notice()?.textContent).toContain("gateway");
  });

  it("shows neither a late answer over a newer target nor one after Cancel", async () => {
    await show();
    const answer = globalThis.fetch;
    const late: ((r: Response) => void)[] = [];
    const slow = () => vi.stubGlobal("fetch", (url: string, init?: RequestInit) =>
      init?.method === "DELETE" ? answer(url, init) : new Promise<Response>((resolve) => late.push(resolve)));
    const old = () => json({ enabled: true, epoch, queue_switch: true, queued_switch: waiting({ launcher: "stale" }) });
    slow();
    await later(4_000);
    expect(late).toHaveLength(1);
    vi.stubGlobal("fetch", answer);
    queued = waiting({ launcher: "relay" });
    act(() => queuedSwitchChanged({ machine_id: "m1", session_id: "c1" }));
    await flush();
    late[0](old());
    await flush();
    expect(notice()?.textContent).toContain("relay");
    slow();
    await later(4_000);
    await press("chat-modelpanel.switch_wait_cancel");
    expect(late).toHaveLength(3); // one before Cancel, one after it
    late[1](old());
    await flush();
    expect(notice()).toBeNull();
    late[2](json({ enabled: true, epoch, queue_switch: true }));
    await flush();
    expect(notice()).toBeNull();
    expect(calls.filter((c) => c.method === "DELETE")).toHaveLength(1);
  });

  it.each<[string, Partial<Session>]>([
    ["a question", { status: "blocked", state: "needs_you" }],
    ["background work", { status: "idle", state: "idle", background_count: 1 }],
  ])("shows what another device queued while the chat waits for %s", async (_, busy) => {
    queued = undefined;
    await show(chat(busy));
    expect(notice()).toBeNull();
    queued = waiting();
    await later(15_000);
    expect(notice()?.textContent).toContain("gateway");
  });

  it("follows what another device queued, changed or cancelled", async () => {
    queued = undefined;
    await show();
    queued = waiting();
    await later(15_000);
    expect(notice()?.textContent).toContain("gateway");
    queued = waiting({ operation_id: "op-2", launcher: "relay" });
    await later(4_000);
    expect(notice()?.textContent).toContain("relay");
    queued = undefined;
    await later(4_000);
    expect(notice()).toBeNull();
    expect(toast).not.toHaveBeenCalled(); // cancelled there: nothing switched
  });

  it("reads again when this page queued one, and says when it switched", async () => {
    queued = undefined;
    await show();
    queued = waiting();
    act(() => queuedSwitchChanged({ machine_id: "m1", session_id: "other" }));
    await flush();
    expect(notice()).toBeNull();
    act(() => queuedSwitchChanged({ machine_id: "m1", session_id: "c1" }));
    await flush();
    expect(notice()).not.toBeNull();
    [queued, epoch] = [undefined, 5];
    await show(chat({ status: "idle", state: "idle" }));
    expect(notice()).toBeNull();
    expect(toast.mock.calls).toEqual([[expect.stringContaining("Studio"), "ok"]]);
  });

  it("leaves the end of a switch to the page's own follow of it", async () => {
    queued = waiting({ operation_id: "op-1-followed" });
    await show();
    const told = vi.fn();
    void followConversationSwitch({ machine_id: "m1", session_id: "c1", title: "t" }, "op-1-followed", "Studio", told);
    [queued, epoch] = [undefined, 5];
    await later(6_000);
    expect(notice()).toBeNull();
    expect(told).toHaveBeenCalledOnce();
    expect(toast).not.toHaveBeenCalled();
  });

  it("does not claim a switch that another one replaced", async () => {
    await show();
    [queued, epoch, operationPhase] = [undefined, 5, "rejected"];
    await show(chat({ status: "idle", state: "idle" }));
    expect(notice()).toBeNull();
    expect(toast).not.toHaveBeenCalled();
  });
});
