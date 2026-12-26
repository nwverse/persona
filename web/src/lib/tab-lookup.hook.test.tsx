// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useTabLookup, type TabLookup } from "./tab-lookup";

const route = { mid: "mac-2", space: "w3", slot: "w3:t3" };
const listed = { sessions: [{ machine_id: "mac-2", session_id: "629d8f15", space_id: "w3", slot_id: "w3:t3", state: "idle" }] };
const answer = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });

let root: Root;
let now: TabLookup & { retry: () => void };
const fetched = vi.fn<() => Promise<Response>>();

function Probe({ connected }: { connected: boolean }) {
  now = useTabLookup(route, true, connected);
  return null;
}
const show = (connected = true) => act(async () => root.render(<Probe connected={connected} />));

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("fetch", fetched);
  fetched.mockReset();
  root = createRoot(document.createElement("div"));
});
afterEach(() => {
  act(() => root.unmount());
  vi.unstubAllGlobals();
});

describe("useTabLookup", () => {
  it("does not call a tab missing when the request failed, and finds it on retry (#42348)", async () => {
    fetched.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValue(answer(listed));
    await show();
    expect(now.state).toBe("failed");
    await act(async () => now.retry());
    expect(now).toMatchObject({ state: "found", sid: "629d8f15" });
  });
  it("asks again when the network or the page is back, once each", async () => {
    fetched.mockRejectedValue(new TypeError("Failed to fetch"));
    await show();
    await act(async () => void window.dispatchEvent(new Event("online")));
    expect(fetched).toHaveBeenCalledTimes(2);
    await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
    expect(fetched).toHaveBeenCalledTimes(3);
    expect(now.state).toBe("failed");
  });
  it("asks again when the hub's connection is back, and not while it holds", async () => {
    fetched.mockRejectedValue(new TypeError("Failed to fetch"));
    await show();
    await show();
    expect(fetched).toHaveBeenCalledTimes(1);
    await show(false);
    expect(fetched).toHaveBeenCalledTimes(1);
    fetched.mockResolvedValue(answer(listed));
    await show(true);
    expect(fetched).toHaveBeenCalledTimes(2);
    expect(now.state).toBe("found");
  });
  it("still says missing when the hub answers without the tab, and asks no more", async () => {
    fetched.mockImplementation(async () => answer({ sessions: [] }));
    await show();
    expect(now.state).toBe("missing");
    await act(async () => void window.dispatchEvent(new Event("online")));
    expect(fetched).toHaveBeenCalledTimes(1);
  });
});
