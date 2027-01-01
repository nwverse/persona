// @vitest-environment jsdom
// The pinned Agents' section is a chunk of its own: never asked for without a pin, and left out, with a report, when it
// cannot load, until the next mount asks again (#52237). The slot around it ends a locate the section cannot answer.
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { sessionRowKey } from "../lib/child-sessions";
import { READ_TIMEOUT_MS } from "../lib/early-contract";
import type { LocateAvailability } from "../lib/sidebar-locate";

let chunk: { loads: number; fails: boolean; arrives: Promise<void> };
let openRow: (open: boolean) => void;
let seeRow: (request: number) => void;
const reports = vi.hoisted(() => ({ list: [] as string[] }));
vi.mock("../lib/error-hook", () => ({ reportBoundary: (_error: unknown, boundary: string) => void reports.list.push(boundary) }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let answers: LocateAvailability[];
let request: { id: number; key: string; session: { machineId: string; sessionId: string } } | null;
const answer = (_id: number, status: LocateAvailability) => void answers.push(status);

/** The slot and the store it reads, with these Agents pinned (or, `loaded` false, not read yet) and a locate for one, if
 *  any, out. */
async function draw(sessions: string[], { shown = true, loaded = true, locate, settle = true }: { shown?: boolean; loaded?: boolean; locate?: string; settle?: boolean } = {}) {
  const [{ SidebarPinnedAgentsSlot }, store, { SidebarLocateContext }] = await Promise.all([import("./SidebarPinnedAgentsSlot"), import("../lib/store"), import("../lib/sidebar-locate")]);
  Object.assign(store.getState(), { loaded, pins: { spaces: ["m1/app"], sessions } });
  if (request?.session.sessionId !== locate) request = locate ? { id: 7, key: sessionRowKey("m1", locate), session: { machineId: "m1", sessionId: locate } } : null;
  await act(async () => root.render(
    <SidebarLocateContext.Provider value={{ request, report: answer }}>
      <p>Sidebar</p><SidebarPinnedAgentsSlot shown={shown} reg={() => () => {}} hover={() => {}} activeKey="" go={() => () => {}} />
    </SidebarLocateContext.Provider>,
  ));
  if (settle) await act(async () => { await vi.dynamicImportSettled(); });
}
const section = () => host.querySelector("[data-sidebar-pinned-agents]");

beforeEach(() => {
  vi.resetModules();
  chunk = { loads: 0, fails: false, arrives: Promise.resolve() };
  answers = [];
  request = null;
  vi.doMock("./SidebarPinnedAgents", async () => {
    chunk.loads++;
    await chunk.arrives;
    if (chunk.fails) throw new Error("the chunk is gone");
    return {
      SidebarPinnedAgents: ({ shown, onOpen, onSeen }: { shown: boolean; onOpen: (open: boolean) => void; onSeen: (request: number) => void }) => {
        openRow = onOpen;
        seeRow = onSeen;
        return shown ? <section data-sidebar-pinned-agents /> : <i data-dialog />;
      },
    };
  });
  reports.list = [];
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  host = document.createElement("div");
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("asks for nothing without a pinned Agent, a pinned space or not", async () => {
  await draw([]);
  expect(chunk.loads).toBe(0);
  expect(fetch).not.toHaveBeenCalled();
  expect(host.innerHTML).toBe("<p>Sidebar</p>");
});

it("asks for nothing while the sidebar does not want it", async () => {
  await draw(["m1/build"], { shown: false });
  expect(chunk.loads).toBe(0);
  expect(host.innerHTML).toBe("<p>Sidebar</p>");
});

it("loads with the first pinned Agent", async () => {
  await draw([]);
  await draw(["m1/build"]);
  expect(chunk.loads).toBe(1);
  expect(section()).not.toBeNull();
});

it("keeps what was opened from a row after the last pin goes, until it closes", async () => {
  await draw(["m1/build"]);
  act(() => openRow(true));
  await draw([]);
  expect(section()).toBeNull();
  expect(host.querySelector("[data-dialog]")).not.toBeNull();
  act(() => openRow(false));
  expect(host.innerHTML).toBe("<p>Sidebar</p>");
});

it("leaves the sidebar standing when the chunk does not load, and asks again on the next mount", async () => {
  chunk.fails = true;
  await draw(["m1/build"]);
  expect(host.innerHTML).toBe("<p>Sidebar</p>");
  expect(reports.list).toEqual(["sidebar_pinned_agents"]);
  chunk.fails = false;
  await draw([]);
  await draw(["m1/build"]);
  expect(section()).not.toBeNull();
  expect(reports.list).toHaveLength(1);
});

it.each([["nothing", []], ["another Agent", ["m1/build"]]])("says at once that an Agent is missing when %s is pinned", async (_pinned, sessions) => {
  chunk.arrives = new Promise(() => {});
  await draw(sessions, { locate: "loose", settle: false });
  expect(answers).toEqual(["missing"]);
});

it("leaves a locate to the sidebar while the section is not wanted", async () => {
  await draw([], { shown: false, locate: "loose" });
  expect(answers).toEqual([]);
});

it.each([["arrives", false, []], ["does not load", true, ["missing"]]])("keeps a pinned Agent's locate until the chunk %s", async (_how, fails, expected) => {
  let arrive!: () => void;
  chunk.arrives = new Promise((resolve) => { arrive = resolve; });
  chunk.fails = fails;
  await draw(["m1/build"], { locate: "build", settle: false });
  expect(answers).toEqual([]);
  arrive();
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(answers).toEqual(expected);
  // a locate after the failure ends too, not only the one that was waiting
  answers = [];
  await draw(["m1/build"]);
  await draw(["m1/build"], { locate: "build" });
  expect(answers).toEqual(expected);
});

it("ends a locate when its Agent is unpinned before the section is there", async () => {
  chunk.arrives = new Promise(() => {});
  await draw(["m1/build", "m1/docs"], { locate: "build", settle: false });
  expect(answers).toEqual([]);
  await draw(["m1/docs"], { locate: "build", settle: false });
  expect(answers).toEqual(["missing"]);
});

it("waits for the pins to be read before it says that an Agent is not pinned", async () => {
  await draw([], { loaded: false, locate: "build" });
  expect(answers).toEqual([]);
  await draw([], { locate: "build" });
  expect(answers).toEqual(["missing"]);
  expect(chunk.loads).toBe(0);
});

/** Time passes, for timers only. */
const pass = (ms: number) => act(() => void vi.advanceTimersByTime(ms));

it.each([["the pins are not read", [], false], ["the chunk does not come", ["m1/build"], true]])("ends a locate that waited as long as a read can take while %s", async (_why, sessions, loaded) => {
  chunk.arrives = new Promise(() => {});
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  await draw(sessions, { loaded, locate: "build", settle: false });
  pass(READ_TIMEOUT_MS - 1);
  expect(answers).toEqual([]);
  pass(1);
  expect(answers).toEqual(["missing"]);
});

it("counts the wait for the pins, the chunk and the section as one", async () => {
  let arrive!: () => void;
  chunk.arrives = new Promise((resolve) => { arrive = resolve; });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  await draw([], { loaded: false, locate: "build", settle: false });
  pass(READ_TIMEOUT_MS / 3);
  await draw(["m1/build"], { locate: "build", settle: false });
  pass(READ_TIMEOUT_MS / 3);
  arrive();
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(section()).not.toBeNull();
  pass(READ_TIMEOUT_MS / 3 - 1);
  expect(answers).toEqual([]);
  pass(1);
  expect(answers).toEqual(["missing"]);
});

it("drops the wait once a chunk that came late has brought the row into view", async () => {
  let arrive!: () => void;
  chunk.arrives = new Promise((resolve) => { arrive = resolve; });
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  await draw(["m1/build"], { locate: "build", settle: false });
  pass(READ_TIMEOUT_MS - 1);
  arrive();
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(section()).not.toBeNull();
  await draw(["m1/build"]); // the row is in view: the sidebar takes the request back
  pass(READ_TIMEOUT_MS);
  expect(answers).toEqual([]);
  expect(vi.getTimerCount()).toBe(0);
});

it("counts no wait for a locate whose row the section has, and counts again once it has not", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  await draw(["m1/build"], { locate: "build" });
  pass(READ_TIMEOUT_MS - 1);
  act(() => seeRow(7));
  expect(vi.getTimerCount()).toBe(0);
  act(() => seeRow(0));
  pass(READ_TIMEOUT_MS - 1);
  expect(answers).toEqual([]);
  pass(1);
  expect(answers).toEqual(["missing"]);
});

it("knows a pinned Agent whose id has a slash", async () => {
  let arrive!: () => void;
  chunk.arrives = new Promise((resolve) => { arrive = resolve; });
  await draw([], { loaded: false, locate: "team/s-b", settle: false });
  await draw(["m1/team/s-b"], { locate: "team/s-b", settle: false });
  arrive();
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(section()).not.toBeNull();
  expect(answers).toEqual([]);
  await draw(["m1/s-b"], { locate: "team/s-b" });
  expect(answers).toEqual(["missing"]);
});

it("lets a locate go on to the Agent's Bots row when the chunk does not come", async () => {
  chunk.arrives = new Promise(() => {});
  const [{ SidebarPinnedAgentsSlot }, store, { SidebarLocateContext, useSidebarLocate, useSidebarLocateContext }, api] = await Promise.all([import("./SidebarPinnedAgentsSlot"), import("../lib/store"), import("../lib/sidebar-locate"), import("../lib/sidebar-api")]);
  Object.assign(store.getState(), { loaded: true, pins: { spaces: [], sessions: ["m1/build"] } });
  let looking: string | undefined;
  function Bots() {
    const { registerFallback } = useSidebarLocateContext();
    useEffect(() => registerFallback?.(() => true), [registerFallback]);
    return null;
  }
  function Column() {
    const locate = useSidebarLocate({ active: true, activeKey: "" });
    looking = locate.request?.key;
    return (
      <SidebarLocateContext.Provider value={locate.contextValue}>
        <Bots /><SidebarPinnedAgentsSlot shown reg={() => () => {}} hover={() => {}} activeKey="" go={() => () => {}} />
      </SidebarLocateContext.Provider>
    );
  }
  await act(async () => root.render(<Column />));
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const target = api.sidebarLocateTarget({ mid: "m1", sid: "build" });
  act(() => void api.locateInSidebar(target));
  expect(looking).toBe(target.key);
  pass(READ_TIMEOUT_MS);
  expect(looking).toBe(api.botRowKey(target.key));
});
