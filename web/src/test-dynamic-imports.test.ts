// Verifies the edge cases of the global `afterAll(() => vi.dynamicImportSettled())`
// teardown guard (src/test-dynamic-imports.ts): fake timers, vi.resetModules(),
// mocked modules (including a never-resolving manual mock), and settling an
// in-flight dynamic import.
import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("./lib/usage-windows", () => new Promise(() => {}));

afterEach(() => {
  vi.useRealTimers();
});

describe("global dynamic import teardown guard", () => {
  it("settles without hanging when fake timers are active", async () => {
    vi.useFakeTimers();
    await expect(vi.dynamicImportSettled()).resolves.toBeUndefined();
  });

  it("settles cleanly across vi.resetModules() while a dynamic import is in flight", async () => {
    const pending = import("./lib/session-speed");
    vi.resetModules();
    await expect(vi.dynamicImportSettled()).resolves.toBeUndefined();
    const mod = await pending;
    expect(typeof mod.speedId).toBe("function");
  });

  it("does not hang on a never-resolving manual vi.mock() factory", async () => {
    // Trigger the never-resolving manual mock declared above; Vitest's manual
    // mock path does not populate evaluatedModules.promise or keep resolvingModules
    // open, so dynamicImportSettled() returns without stalling.
    void import("./lib/usage-windows");
    await expect(vi.dynamicImportSettled()).resolves.toBeUndefined();
  });
});
