// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useTabLookup, type TabLookup } from "./tab-lookup";

const route = { mid: "mac-2", space: "w3", slot: "w3:t3" };
const listed = { sessions: [{ machine_id: "mac-2", session_id: "629d8f15", space_id: "w3", slot_id: "w3:t3", state: "idle" }] };
const answer = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const offline = () => Promise.reject(new TypeError("Failed to fetch"));

let root: Root;
let now: TabLookup;
const fetched = vi.fn<() => Promise<Response>>();

function Probe() {
  now = useTabLookup(route, true);
  return null;
}
const show = () => act(async () => root.render(<Probe />));
const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("fetch", fetched);
  fetched.mockReset();
  root = createRoot(document.createElement("div"));
});
afterEach(() => {
  act(() => root.unmount());
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("useTabLookup", () => {
  it("does not call a tab missing when the request failed, and finds it by asking again (#42348)", async () => {
    fetched.mockImplementationOnce(offline).mockImplementation(async () => answer(listed));
    await show();
    expect(now.state).toBe("asking");
    await wait(1_000);
    expect(now).toEqual({ state: "found", mid: "mac-2", sid: "629d8f15" });
    await wait(60_000);
    expect(fetched).toHaveBeenCalledTimes(2);
  });
  it("asks at once when the network or the page is back", async () => {
    fetched.mockImplementation(offline);
    await show();
    await act(async () => void window.dispatchEvent(new Event("online")));
    expect(fetched).toHaveBeenCalledTimes(2);
    await act(async () => void document.dispatchEvent(new Event("visibilitychange")));
    expect(fetched).toHaveBeenCalledTimes(3);
    expect(now.state).toBe("asking");
  });
  it("waits longer between tries, up to 15 seconds, and stops when the page is left", async () => {
    fetched.mockImplementation(async () => answer({ error: "restarting" }, 503));
    await show();
    await wait(33_000); // 1 + 2 + 5 + 10 + 15
    expect(fetched).toHaveBeenCalledTimes(6);
    await wait(15_000);
    expect(fetched).toHaveBeenCalledTimes(7);
    expect(now.state).toBe("asking");
    await act(async () => root.render(null));
    await wait(60_000);
    expect(fetched).toHaveBeenCalledTimes(7);
  });
  it.each([["an answer without the tab", 200], ["a hub that refuses", 404]])("says missing on %s, and asks no more", async (_name, status) => {
    fetched.mockImplementation(async () => answer({ sessions: [] }, status));
    await show();
    expect(now.state).toBe("missing");
    await act(async () => void window.dispatchEvent(new Event("online")));
    await wait(60_000);
    expect(fetched).toHaveBeenCalledTimes(1);
  });
});
