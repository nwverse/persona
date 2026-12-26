// @vitest-environment jsdom
// The sidebar's Update button: an update that would pause features starts from Settings, where they are listed (#42544).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({ pauses: [] as { id: string; name: string }[], asked: [] as unknown[], started: 0, opened: [] as string[] }));
vi.mock("../../lib/update-pauses", () => ({ pausedByNotice: async (carried: string) => (hub.asked.push(carried), hub.pauses) }));
vi.mock("../../lib/router", async (original) => ({ ...(await original<typeof import("../../lib/router")>()), navigate: (to: string) => void hub.opened.push(to) }));
vi.mock("../../lib/hub-update", async (original) => ({
  ...(await original<typeof import("../../lib/hub-update")>()),
  startHubUpdate: async () => (hub.started++, { state: "downloading" }),
}));
import HubNoticeView from "./HubNoticeView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  Object.assign(hub, { pauses: [], asked: [], started: 0, opened: [] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});
const press = async (carried?: string) => {
  await act(async () => root.render(<HubNoticeView notice={{ kind: "available", version: "v2", build: 2, carried }} onStatus={() => {}} onDismiss={() => {}} />));
  await act(async () => host.querySelector<HTMLElement>('[data-testid="hub-notice-update"]')?.click());
  await vi.waitFor(() => expect(hub.started + hub.opened.length).toBe(1));
};

it("starts the update when nothing pauses", async () => {
  await press("briefing,github");
  expect(hub).toMatchObject({ asked: ["briefing,github"], started: 1, opened: [] });
});
it("asks nothing about a release that does not say what it carries", async () => {
  await press();
  expect(hub).toMatchObject({ asked: [], started: 1, opened: [] });
});
it("opens Settings when something does", async () => {
  hub.pauses = [{ id: "briefing", name: "Briefing" }];
  await press("");
  expect(hub).toMatchObject({ started: 0, opened: ["/settings?tab=hub"] });
});
