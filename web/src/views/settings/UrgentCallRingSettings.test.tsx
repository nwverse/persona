// @vitest-environment jsdom
// Settings › Notifications › Urgent calls (#20818): the hub's ring_computers as a switch, saved with the settings as
// read; nothing on a hub that does not have it, or for a device that may not change it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { UrgentCallRingSettings } from "./UrgentCallRingSettings";

const hub = vi.hoisted(() => ({ got: {} as Record<string, unknown>, put: [] as unknown[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn(async (_path: string, init?: { method?: string; json?: Record<string, unknown> }) => {
    if (init?.method === "PUT") {
      hub.put.push(init.json);
      return { settings: init.json };
    }
    return hub.got;
  }),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => await new Promise((r) => setTimeout(r, 0)));
};

beforeEach(() => {
  hub.put = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("Urgent calls › Ring computers too", () => {
  it("shows the hub's switch and saves it with the settings as read", async () => {
    hub.got = { settings: { enabled: true, daily_cap: 3, ring_computers: true }, can_write: true };
    act(() => root.render(<UrgentCallRingSettings />));
    await flush();
    const sw = host.querySelector('[role="switch"]') as HTMLElement;
    expect(sw.getAttribute("aria-checked")).toBe("true");
    act(() => sw.click());
    await flush();
    expect(hub.put).toEqual([{ enabled: true, daily_cap: 3, ring_computers: false }]);
    expect((host.querySelector('[role="switch"]') as HTMLElement).getAttribute("aria-checked")).toBe("false");
  });

  it("is not there on an older hub, or for a device that may not change it", async () => {
    for (const got of [{ settings: { enabled: true }, can_write: true }, { settings: { ring_computers: true }, can_write: false }]) {
      hub.got = got;
      act(() => root.render(<UrgentCallRingSettings key={JSON.stringify(got)} />));
      await flush();
      expect(host.innerHTML).toBe("");
    }
  });
});
