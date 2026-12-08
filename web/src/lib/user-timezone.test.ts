// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.fn();
vi.mock("./api", () => ({ api: (...a: unknown[]) => api(...a) }));

describe("syncBrowserTimezone", () => {
  beforeEach(() => {
    vi.resetModules();
    api.mockReset();
    api.mockResolvedValue({});
  });

  it("PUTs the browser IANA zone to the assistant profile once per session", async () => {
    const { syncBrowserTimezone, browserTimeZone } = await import("./user-timezone");
    expect(browserTimeZone()).toMatch(/^[A-Za-z][A-Za-z0-9_+-]*(\/[A-Za-z0-9_+-]+)*$/);
    await syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
    const [path, init] = api.mock.calls[0] as [string, { method: string; json: { timezone: string } }];
    expect(path).toBe("/assistant");
    expect(init.method).toBe("PUT");
    expect(init.json.timezone).toBe(browserTimeZone());
    // a second call in the same session does not repeat the write
    await syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("allows a retry after a failed write", async () => {
    api.mockRejectedValueOnce(new Error("offline"));
    const { syncBrowserTimezone } = await import("./user-timezone");
    await syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
    await syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(2);
  });
});
