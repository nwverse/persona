// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";

const h = vi.hoisted(() => ({ fail: true }));

vi.mock("./restart-readiness", () => {
  if (h.fail) throw new Error("Failed to fetch dynamically imported module: restart-readiness-OLD.js");
  return { readinessGate: vi.fn() };
});

import { readinessGate } from "./new-version";
import type { Calm } from "./new-version";

const calm: Calm = { hidden: false, draft: false, overlay: false, quietMs: 60_000 };

describe("lazy readiness gate loading failure", () => {
  afterEach(() => {
    vi.useRealTimers();
    h.fail = true;
  });

  it("does not reload immediately and records the reason; retries on later ticks", async () => {
    const reload = vi.fn();
    const { readReloadReasons } = await import("./chunk-recovery");

    readinessGate(calm, reload);
    await new Promise((r) => setTimeout(r, 0));
    expect(reload).not.toHaveBeenCalled();

    readinessGate(calm, reload);
    await new Promise((r) => setTimeout(r, 0));
    expect(reload).not.toHaveBeenCalled();

    const reasons = readReloadReasons();
    expect(reasons.some((r) => (r as { entry?: string }).entry === "gate-module-unavailable")).toBe(true);
  });

  it("reloads through the calm-checked action after the module stays unavailable past the cap", async () => {
    vi.useFakeTimers();
    const reload = vi.fn();
    readinessGate(calm, reload);
    await vi.advanceTimersByTimeAsync(0);
    expect(reload).not.toHaveBeenCalled();

    vi.setSystemTime(Date.now() + 61_000);
    readinessGate(calm, reload);
    await vi.advanceTimersByTimeAsync(0);
    expect(reload).toHaveBeenCalledOnce();
  });
});
