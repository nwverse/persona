// @vitest-environment jsdom
// Independent review round 2, finding 1: the usage-read ordering gate must cover (a) a read that
// starts before app-after-render calls startBrowserTimezoneSync(), and (b) a credential/owner switch
// whose new PUT must be awaited by reads taken after the switch.
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  getToken: vi.fn(),
  onCredentialChange: vi.fn(),
}));

vi.mock("./api", () => ({
  api: (...a: unknown[]) => mocks.api(...a),
  getToken: () => mocks.getToken(),
  isTemporaryViewSession: () => false,
  onCredentialChange: (...a: unknown[]) => mocks.onCredentialChange(...a),
}));

const flush = (ms = 5) => new Promise((r) => setTimeout(r, ms));

async function loadModules() {
  const timezone = await import("./user-timezone");
  const usageHistory = await import("./usage-history");
  return { timezone, usageHistory };
}

describe("usage reads await the current timezone sync (round 2 race windows)", () => {
  beforeEach(() => {
    vi.resetModules();
    mocks.api.mockReset();
    mocks.getToken.mockReset();
    mocks.getToken.mockReturnValue("owner-1-token");
    mocks.onCredentialChange.mockClear();
  });

  it("(a) a usage read started before startBrowserTimezoneSync waits for the on-demand PUT", async () => {
    let resolvePut: () => void = () => {};
    mocks.api.mockImplementation((path: string) => {
      if (path === "/assistant") {
        return new Promise<void>((resolve) => {
          resolvePut = () => resolve();
        });
      }
      if (String(path).startsWith("/usage/hours")) {
        return Promise.resolve({
          usage: { zone: "Asia/Shanghai", hours: [], machines: [], agents: [], total: {} },
        });
      }
      return Promise.resolve({});
    });

    const { timezone, usageHistory } = await loadModules();

    // The lazy Resources/Token Calendar chunk issues its read before app-after-render boots the sync.
    const usage = usageHistory.fetchUsageHours(7);
    await flush();

    const pathsBeforeStart = mocks.api.mock.calls.map(([p]) => String(p));
    expect(pathsBeforeStart.filter((p) => p === "/assistant")).toHaveLength(1);
    expect(pathsBeforeStart.some((p) => p.startsWith("/usage/hours"))).toBe(false);

    // The shell starter runs later; it must join the in-flight on-demand sync instead of issuing a second PUT.
    timezone.startBrowserTimezoneSync();
    await flush();
    expect(mocks.api.mock.calls.filter(([p]) => String(p) === "/assistant")).toHaveLength(1);

    resolvePut();
    const hours = await usage;
    expect(hours.zone).toBe("Asia/Shanghai");

    const paths = mocks.api.mock.calls.map(([p]) => String(p));
    const putIndex = paths.indexOf("/assistant");
    const usageIndex = paths.findIndex((p) => p.startsWith("/usage/hours"));
    expect(putIndex).toBeGreaterThanOrEqual(0);
    expect(usageIndex).toBeGreaterThan(putIndex);
  });

  it("(b) a read after a credential/owner switch waits for the new owner's delayed PUT", async () => {
    let resolvePut1: () => void = () => {};
    let resolvePut2: () => void = () => {};
    let putCount = 0;
    mocks.api.mockImplementation((path: string) => {
      if (path === "/assistant") {
        putCount += 1;
        if (putCount === 1) {
          return new Promise<void>((resolve) => {
            resolvePut1 = () => resolve();
          });
        }
        return new Promise<void>((resolve) => {
          resolvePut2 = () => resolve();
        });
      }
      if (String(path).startsWith("/usage/hours")) {
        return Promise.resolve({
          usage: { zone: "Asia/Shanghai", hours: [], machines: [], agents: [], total: {} },
        });
      }
      return Promise.resolve({});
    });

    const { timezone, usageHistory } = await loadModules();

    // First owner's shell sync starts and settles.
    timezone.startBrowserTimezoneSync();
    await flush();
    expect(mocks.api.mock.calls.filter(([p]) => String(p) === "/assistant")).toHaveLength(1);
    resolvePut1();
    await flush(10);

    // Credential/owner change: the listener resets the zone marker and starts a second, delayed PUT.
    mocks.getToken.mockReturnValue("owner-2-token");
    expect(mocks.onCredentialChange).toHaveBeenCalledTimes(1);
    const listener = mocks.onCredentialChange.mock.calls[0]![0] as () => void;
    listener();
    await flush();
    expect(mocks.api.mock.calls.filter(([p]) => String(p) === "/assistant")).toHaveLength(2);

    // The usage read after the switch must join the SECOND sync, not the first owner's settled promise.
    const usage = usageHistory.fetchUsageHours(7);
    await flush();
    expect(mocks.api.mock.calls.some(([p]) => String(p).startsWith("/usage/hours"))).toBe(false);

    resolvePut2();
    const hours = await usage;
    expect(hours.zone).toBe("Asia/Shanghai");

    const paths = mocks.api.mock.calls.map(([p]) => String(p));
    const putIndexes = paths.map((p, i) => (p === "/assistant" ? i : -1)).filter((i) => i >= 0);
    const secondPutIndex = putIndexes[putIndexes.length - 1]!;
    const usageIndex = paths.findIndex((p) => p.startsWith("/usage/hours"));
    expect(usageIndex).toBeGreaterThan(secondPutIndex);
  });
});
