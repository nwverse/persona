// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  connectModuleHub,
  MODULES_FEATURE,
  moduleOn,
  resetModulesForTest,
} from "../core/module-host";
import { setToken } from "../lib/api";
import { getState, reset, subscribe } from "../lib/store";
import { MODULES, registerModules } from "../modules";
import { optInModuleFeatures } from "../test/opt-in-modules";
import { resetLazyReviewsUnreadForTest, useLazyReviewsUnread } from "./review-unread-lazy";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function jsonResp(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const coreOnly = process.env.PERSONA_WEB_MODULES === "none";

function Probe({ enabled }: { enabled: boolean }) {
  const count = useLazyReviewsUnread(enabled && moduleOn("external-review"));
  return <span data-count={count}>{count}</span>;
}

describe("useLazyReviewsUnread", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    connectModuleHub(getState, subscribe);
    resetModulesForTest();
    const reviews = MODULES.filter(m => m.id === "external-review");
    if (coreOnly) expect(MODULES).toEqual([]);
    else expect(reviews).toMatchObject([{ defaultOff: true, feature: "module.external-review" }]);
    registerModules(reviews);
    setToken("test-token");
    Object.assign(getState(), { conn: "online", loaded: true, features: [MODULES_FEATURE] });
    expect(moduleOn("external-review")).toBe(false);
    resetLazyReviewsUnreadForTest();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    resetLazyReviewsUnreadForTest();
    const mod = await import("./review-unread");
    mod.resetReviewsUnreadForTest();
    resetModulesForTest();
    setToken("");
    reset();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("stays silent with zero network calls when external-review is disabled", async () => {
    const fetchMock = vi.fn<typeof fetch>(() => Promise.resolve(jsonResp({ reviews: [] })));
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<Probe enabled={false} />));
    await flush();

    expect(host.querySelector("[data-count]")?.getAttribute("data-count")).toBe("0");
    window.dispatchEvent(new Event("focus"));
    await flush();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("loads review-unread on demand when enabled, reflects unread updates, and tears down cleanly on disable", async () => {
    vi.useFakeTimers();
    Object.assign(getState(), {
      conn: "online",
      loaded: true,
      features: optInModuleFeatures("external-review"),
    });
    expect(moduleOn("external-review")).toBe(!coreOnly);
    const fetchMock = vi.fn<typeof fetch>(() =>
      Promise.resolve(
        jsonResp({
          reviews: [
            { id: "r1", status: "active", unread_comment_count: 2 },
            { id: "r2", status: "active", unread_comment_count: 3 },
            { id: "r3", status: "revoked", unread_comment_count: 9 },
          ],
        }),
      ),
    );
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<Probe enabled={false} />));
    await flush();
    expect(fetchMock).not.toHaveBeenCalled();
    expect(host.querySelector("[data-count]")?.getAttribute("data-count")).toBe("0");

    // Flip enabled on: dynamically loads review-unread and fetches unread total (2 + 3 = 5, ignoring revoked).
    act(() => root.render(<Probe enabled={true} />));
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(coreOnly ? 0 : 1);
    expect(host.querySelector("[data-count]")?.getAttribute("data-count")).toBe(coreOnly ? "0" : "5");

    // Reactive store updates propagate through the lazy subscription.
    const mod = await import("./review-unread");
    act(() => mod.setReviewsUnreadCount(7));
    expect(host.querySelector("[data-count]")?.getAttribute("data-count")).toBe(coreOnly ? "0" : "7");
    if (coreOnly) {
      // Focus and polling must leave the stale count alone when no consumer subscribed.
      window.dispatchEvent(new Event("focus"));
      expect(mod.getReviewsUnread()).toBe(7);
      expect(fetchMock).not.toHaveBeenCalled();
    }

    // Polling runs while enabled.
    await act(async () => {
      vi.advanceTimersByTime(45_000);
      await Promise.resolve();
    });
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(coreOnly ? 0 : 2);
    expect(host.querySelector("[data-count]")?.getAttribute("data-count")).toBe(coreOnly ? "0" : "5");
    if (coreOnly) {
      expect(mod.getReviewsUnread()).toBe(7);
      // A direct refresh must clear the stale count without contacting the hub.
      await act(async () => mod.refreshReviewsUnread());
      expect(mod.getReviewsUnread()).toBe(0);
      expect(fetchMock).not.toHaveBeenCalled();
    }

    // Flip enabled off: immediately shows 0 and stops polling + focus refreshes.
    act(() => root.render(<Probe enabled={false} />));
    expect(host.querySelector("[data-count]")?.getAttribute("data-count")).toBe("0");

    window.dispatchEvent(new Event("focus"));
    await act(async () => {
      vi.advanceTimersByTime(90_000);
      await Promise.resolve();
    });
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(coreOnly ? 0 : 2);
  });

  it("shares one upstream lifecycle across multiple enabled consumers and stops when the last unmounts", async () => {
    vi.useFakeTimers();
    Object.assign(getState(), {
      conn: "online",
      loaded: true,
      features: optInModuleFeatures("external-review"),
    });
    expect(moduleOn("external-review")).toBe(!coreOnly);
    const fetchMock = vi.fn<typeof fetch>(() =>
      Promise.resolve(jsonResp({ reviews: [{ id: "r1", status: "active", unread_comment_count: 1 }] })),
    );
    vi.stubGlobal("fetch", fetchMock);

    act(() =>
      root.render(
        <>
          <Probe enabled={true} />
          <Probe enabled={true} />
        </>,
      ),
    );
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(coreOnly ? 0 : 1);
    const counts = [...host.querySelectorAll("[data-count]")].map((el) => el.getAttribute("data-count"));
    expect(counts).toEqual(coreOnly ? ["0", "0"] : ["1", "1"]);

    // Drop one consumer: polling stays active for the remaining consumer.
    act(() => root.render(<Probe enabled={true} />));
    await act(async () => {
      vi.advanceTimersByTime(45_000);
      await Promise.resolve();
    });
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(coreOnly ? 0 : 2);

    // Drop the last consumer: polling stops.
    act(() => root.render(null));
    await act(async () => {
      vi.advanceTimersByTime(90_000);
      await Promise.resolve();
    });
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(coreOnly ? 0 : 2);
  });
});
