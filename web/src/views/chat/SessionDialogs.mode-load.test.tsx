// @vitest-environment jsdom
// The mode writes load as a chunk of their own (session-mode-writes.ts). A change whose chunk does not load says so and
// leaves the session as it was; the banner's switch answers the click at once while the chunk loads.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

const toast = vi.hoisted(() => vi.fn());
const load = vi.hoisted(() => ({ fail: false, gate: null as Promise<void> | null }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast }));
vi.mock("./session-mode-writes", async (original) => {
  if (load.gate) await load.gate;
  if (load.fail) throw new TypeError("Failed to fetch dynamically imported module: /assets/session-mode-writes.js");
  return original();
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const session = { machine_id: "m", session_id: "s", title: "Probe", status: "idle", agent: "claude", permission_mode: "default", model: "old-model" } as Session;

// Each case loads the modules afresh (vi.resetModules), so the mocked chunk's outcome is decided per case; the store
// and the words are those fresh copies too.
let t: typeof import("../../i18n").t;
let getSession: typeof import("../../lib/store").getSession;
let modeTitle: typeof import("../../lib/session-actions").modeTitle;
beforeEach(async () => {
  vi.resetModules();
  toast.mockClear();
  load.fail = false;
  load.gate = null;
  const i18n = await import("../../i18n");
  await i18n.initI18n("en");
  t = i18n.t;
  (await import("../../lib/api")).setToken("synthetic-mode-owner");
  const store = await import("../../lib/store");
  store.reset();
  store.upsertSession(session);
  getSession = store.getSession;
  modeTitle = (await import("../../lib/session-actions")).modeTitle;
});

afterEach(() => {
  vi.unstubAllGlobals();
});

it("says a change did not happen when its code does not load, sends nothing and leaves the session as it was", async () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  load.fail = true;
  const { applyModes } = await import("./SessionDialogs");
  await expect(applyModes(() => session, { permission_mode: "acceptEdits" })).resolves.toBe(false);
  expect(fetch).not.toHaveBeenCalled();
  expect(getSession("m", "s")).toMatchObject({ permission_mode: "default", model: "old-model" });
  expect(getSession("m", "s")?.pending_permission_mode).toBeUndefined();
  expect(toast).toHaveBeenCalledWith(t("chat-sessiondialogs.change_not_loaded"), "error");
});

it("says the same for a model or launcher change that did not load", async () => {
  vi.stubGlobal("fetch", vi.fn());
  load.fail = true;
  const { applyModes, useModeSet } = await import("./SessionDialogs");
  await expect(applyModes(() => session, { model: "new-model" })).resolves.toBe(false);
  expect(getSession("m", "s")?.model).toBe("old-model");
  let set!: ReturnType<typeof useModeSet>;
  function Probe() { set = useModeSet(session); return null; }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe />));
  await expect(set.switchLauncher({ launcher: "other" })).resolves.toBe(false);
  expect(getSession("m", "s")?.pending_switch).toBeUndefined();
  expect(toast).toHaveBeenCalledTimes(2);
  expect(toast).toHaveBeenLastCalledWith(t("chat-sessiondialogs.change_not_loaded"), "error");
  act(() => root.unmount());
});

it("still draws a permission change ahead and puts it back when the Persona server refuses it", async () => {
  let answer!: (r: Response) => void;
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => { answer = resolve; })));
  const { applyModes } = await import("./SessionDialogs");
  const done = applyModes(() => session, { permission_mode: "acceptEdits" });
  await vi.waitFor(() => expect(getSession("m", "s")?.pending_permission_mode).toBe("acceptEdits"));
  expect(getSession("m", "s")?.permission_mode).toBe("default");
  answer(new Response(JSON.stringify({ code: "refused", error: "Refused" }), { status: 409, headers: { "Content-Type": "application/json" } }));
  await expect(done).resolves.toBe(false);
  expect(getSession("m", "s")?.pending_permission_mode).toBeUndefined();
  expect(getSession("m", "s")?.permission_mode).toBe("default");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("Couldn't change"), "error");
});

it("shows the banner's switch as busy at once while the change's code loads", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ applied: "now", permission_mode: "default" })));
  let release!: () => void;
  load.gate = new Promise((resolve) => { release = resolve; });
  const { AutoClassifierBanner } = await import("./AutoClassifierBanner");
  const host = document.body.appendChild(document.createElement("div"));
  const root = createRoot(host);
  act(() => root.render(<AutoClassifierBanner session={{ ...session, permission_mode: "auto" }} canSwitch onDismiss={() => {}} />));
  const button = host.querySelectorAll("button")[0];
  expect(button.textContent).toBe(t("chat-auto-classifier.switch_action", { mode: modeTitle("default") }));
  act(() => button.click());
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.disabled).toBe(true);
  release();
  await vi.waitFor(async () => {
    await act(async () => {});
    expect(button.getAttribute("aria-busy")).toBeNull();
  });
  act(() => root.unmount());
  host.remove();
});
