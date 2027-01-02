// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const getToken = vi.fn();
const isTemporaryViewSession = vi.fn();
const onCredentialChange = vi.fn();
const put = vi.fn();
const devices = vi.fn();
const usage = vi.fn();

class ApiError extends Error {
  constructor(public status: number) { super(String(status)); }
}

vi.mock("./api", () => ({
  api: (path: string, init?: unknown) => {
    if (path === "/auth/tokens") return devices(init);
    if (path === "/assistant") return put(path, init);
    return usage(path);
  },
  ApiError,
  getToken: () => getToken(),
  credentialOwner: () => getToken(),
  isTemporaryViewSession: () => isTemporaryViewSession(),
  onCredentialChange: (listener: () => void) => onCredentialChange(listener),
}));

// A synthetic device list as GET /auth/tokens answers it: `current` is the caller's own record.
type Device = { id: string; role?: string; expires_at?: string; revoked_at?: string };
const listed = (own: Device) => ({ current: own.id, tokens: [{ id: "dev-other", role: "full" }, own] });
const owner: Device = { id: "dev-owner", role: "full" };

/** Another tab of the same browser: its own module state, the same storage. */
async function tab() {
  vi.resetModules();
  return { ...(await import("./user-timezone")), ...(await import("./usage-history")) };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

function automated(value: boolean) {
  Object.defineProperty(navigator, "webdriver", { configurable: true, value });
}

beforeEach(() => {
  for (const mock of [getToken, isTemporaryViewSession, onCredentialChange, put, devices, usage]) mock.mockReset();
  localStorage.clear();
  getToken.mockReturnValue("saved-token");
  isTemporaryViewSession.mockReturnValue(false);
  put.mockResolvedValue({});
  devices.mockImplementation(() => Promise.resolve(listed(owner)));
  usage.mockResolvedValue({ usage: { zone: "Asia/Shanghai", hours: [], machines: [], agents: [], total: {} } });
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Reflect.deleteProperty(navigator, "webdriver");
  Reflect.deleteProperty(navigator, "locks");
});

describe("syncBrowserTimezone", () => {
  it("PUTs the browser IANA zone once with the owner's full device", async () => {
    const m = await tab();
    expect(m.browserTimeZone()).toMatch(/^[A-Za-z][A-Za-z0-9_+-]*(\/[A-Za-z0-9_+-]+)*$/);
    await m.syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/assistant", expect.objectContaining({ method: "PUT", json: { timezone: m.browserTimeZone() } }));
    await m.syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(1);
    expect(devices).toHaveBeenCalledTimes(1);
  });

  it("sends no request without a token, then exactly one after a credential change (review finding 5)", async () => {
    getToken.mockReturnValue("");
    const m = await tab();
    m.startBrowserTimezoneSync();
    await Promise.resolve();
    await Promise.resolve();
    expect(devices).not.toHaveBeenCalled();
    expect(put).not.toHaveBeenCalled();

    // The credential listener is registered; a login sets a token and fires it.
    expect(onCredentialChange).toHaveBeenCalledTimes(1);
    const listener = onCredentialChange.mock.calls[0]![0] as () => void;
    getToken.mockReturnValue("new-token");
    listener();
    await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(1));
  });

  it("timezoneSyncReady resolves after the first credentialed sync settles", async () => {
    const write = deferred<object>();
    put.mockReturnValueOnce(write.promise);
    const m = await tab();
    void m.syncBrowserTimezone();
    let settled = false;
    void m.timezoneSyncReady().then(() => { settled = true; });
    await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(settled).toBe(false);
    write.resolve({});
    await vi.waitFor(() => expect(settled).toBe(true));
  });
});

describe("sessions that may not report (#53178)", () => {
  it("an automated browser sends nothing and its usage reads still go out", async () => {
    automated(true);
    const m = await tab();
    m.startBrowserTimezoneSync();
    await m.fetchUsageHours(7);
    expect(devices).not.toHaveBeenCalled();
    expect(put).not.toHaveBeenCalled();
    expect(usage).toHaveBeenCalledTimes(1);
  });

  it("a temporary view session sends nothing", async () => {
    isTemporaryViewSession.mockReturnValue(true);
    const m = await tab();
    await m.syncBrowserTimezone();
    expect(devices).not.toHaveBeenCalled();
    expect(put).not.toHaveBeenCalled();
  });

  it.each<[string, () => Promise<unknown>]>([
    ["a readonly device", () => Promise.resolve(listed({ id: "dev-read", role: "readonly" }))],
    ["an answer device", () => Promise.resolve(listed({ id: "dev-answer", role: "answer" }))],
    ["a device whose role is missing", () => Promise.resolve(listed({ id: "dev-blank" }))],
    ["a session that expires", () => Promise.resolve(listed({ ...owner, expires_at: "2030-01-01T00:00:00Z" }))],
    ["a signed-out device", () => Promise.resolve(listed({ ...owner, revoked_at: "2026-01-01T00:00:00Z" }))],
    ["a credential the hub does not list", () => Promise.resolve({ current: "dev-gone", tokens: [owner] })],
    ["the hub's own token, which names no device", () => Promise.resolve({ current: "", tokens: [owner] })],
    ["a session the device list refuses", () => Promise.reject(new ApiError(403))],
    ["a session that is no longer signed in", () => Promise.reject(new ApiError(401))],
  ])("%s writes nothing, once asked is not asked again, and usage reads still go out", async (_, answer) => {
    devices.mockImplementation(answer);
    const m = await tab();
    await m.fetchUsageHours(7);
    await m.fetchUsageHours(30);
    expect(devices).toHaveBeenCalledTimes(1);
    expect(put).not.toHaveBeenCalled();
    expect(usage).toHaveBeenCalledTimes(2);
  });
});

describe("repeated reports (#53178)", () => {
  it("concurrent usage reads share one verification and one write", async () => {
    const write = deferred<object>();
    put.mockReturnValueOnce(write.promise);
    const m = await tab();
    m.startBrowserTimezoneSync();
    const reads = [m.fetchUsageHours(7), m.fetchUsageHours(7), m.fetchUsageHours(30)];
    await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(usage).not.toHaveBeenCalled();
    write.resolve({});
    await Promise.all(reads);
    expect(devices).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledTimes(1);
  });

  it.each([["the write", put], ["the verification", devices]])("after %s fails, reads go on and it is tried again only once RETRY_MS passed", async (_, failing) => {
    vi.useFakeTimers({ toFake: ["Date"] });
    failing.mockRejectedValueOnce(new Error("offline"));
    const m = await tab();
    await Promise.all([m.fetchUsageHours(7), m.fetchUsageHours(30)]);
    await m.fetchUsageHours(7);
    expect(failing).toHaveBeenCalledTimes(1);

    vi.setSystemTime(Date.now() + m.RETRY_MS - 1);
    await m.syncBrowserTimezone();
    expect(failing).toHaveBeenCalledTimes(1);

    vi.setSystemTime(Date.now() + 1);
    await Promise.all([m.syncBrowserTimezone(), m.fetchUsageHours(7)]);
    expect(failing).toHaveBeenCalledTimes(2);

    vi.setSystemTime(Date.now() + 10 * m.RETRY_MS);
    await m.syncBrowserTimezone();
    expect(failing).toHaveBeenCalledTimes(2); // saved: nothing left to retry
  });

  it("a write the server refuses is not sent again for the same credential", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    put.mockRejectedValue(new ApiError(403));
    const m = await tab();
    await m.syncBrowserTimezone();
    vi.setSystemTime(Date.now() + 10 * m.RETRY_MS);
    await m.syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(1);
  });

  it("a second tab takes the first tab's result, and reports itself once that is old", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    const first = await tab();
    await first.syncBrowserTimezone();
    await (await tab()).syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(1);
    vi.setSystemTime(Date.now() + first.RETRY_MS);
    await (await tab()).syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(2);
  });

  it("tabs that open together write once under the browser's lock", async () => {
    let held: Promise<unknown> = Promise.resolve();
    Object.defineProperty(navigator, "locks", {
      configurable: true,
      value: { request: (_: string, __: unknown, run: () => Promise<unknown>) => (held = held.then(run)) },
    });
    const [a, b] = [await tab(), await tab()];
    await Promise.all([a.syncBrowserTimezone(), b.syncBrowserTimezone()]);
    expect(devices).toHaveBeenCalledTimes(2);
    expect(put).toHaveBeenCalledTimes(1);
  });

  it.each([["an unknown outcome", "lost"], ["no outcome", undefined], ["an outcome of another type", ["done"]]])("a kept result with %s is not taken", async (_, outcome) => {
    const m = await tab();
    localStorage.setItem("persona.timezoneReport", JSON.stringify({ device: owner.id, zone: m.browserTimeZone(), outcome, at: Date.now() }));
    await m.syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(1);
    expect(JSON.parse(localStorage.getItem("persona.timezoneReport")!)).toMatchObject({ device: owner.id, outcome: "done" });
  });

  it("another device's kept result is not taken, and blocked storage only costs the sharing", async () => {
    await (await tab()).syncBrowserTimezone();
    devices.mockResolvedValue(listed({ id: "dev-owner-2", role: "full" }));
    await (await tab()).syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(2);

    vi.stubGlobal("localStorage", { getItem: () => { throw new Error("blocked"); }, setItem: () => { throw new Error("blocked"); } });
    await (await tab()).syncBrowserTimezone();
    expect(put).toHaveBeenCalledTimes(3);
  });
});

describe("a credential replaced while it is verified (#53178)", () => {
  it("names the credential on both requests, so one another tab stores meanwhile is not sent or recorded", async () => {
    const m = await tab();
    put.mockImplementation(() => { getToken.mockReturnValue("other-tab-token"); return Promise.resolve({}); });
    devices.mockResolvedValueOnce(listed(owner)).mockResolvedValue(listed({ id: "dev-read", role: "readonly" }));
    await m.syncBrowserTimezone();
    const credential = { token: "saved-token", tokenOwner: "saved-token" };
    expect(devices).toHaveBeenNthCalledWith(1, expect.objectContaining(credential));
    expect(put).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledWith("/assistant", expect.objectContaining(credential));
    expect(JSON.parse(localStorage.getItem("persona.timezoneReport")!)).toMatchObject({ device: "dev-owner", outcome: "done" });
    expect(devices).toHaveBeenNthCalledWith(2, expect.objectContaining({ token: "other-tab-token" }));
  });

  it("never writes on the strength of the old one; waiting reads follow the new one's report", async () => {
    const oldList = deferred<unknown>();
    devices.mockReturnValueOnce(oldList.promise);
    const m = await tab();
    const read = m.fetchUsageHours(7);
    await vi.waitFor(() => expect(devices).toHaveBeenCalledTimes(1));

    // The replacement may only read, and nothing announces it (another tab wrote the storage).
    getToken.mockReturnValue("readonly-token");
    devices.mockResolvedValue(listed({ id: "dev-read", role: "readonly" }));
    oldList.resolve(listed(owner));
    await read;
    expect(devices).toHaveBeenCalledTimes(2);
    expect(put).not.toHaveBeenCalled();
    expect(usage).toHaveBeenCalledTimes(1);
  });

  it("a new owner credential is verified for itself and writes once", async () => {
    const oldList = deferred<unknown>();
    devices.mockReturnValueOnce(oldList.promise);
    const m = await tab();
    m.startBrowserTimezoneSync();
    await vi.waitFor(() => expect(devices).toHaveBeenCalledTimes(1));
    getToken.mockReturnValue("new-owner-token");
    devices.mockResolvedValue(listed({ id: "dev-new", role: "full" }));
    (onCredentialChange.mock.calls[0]![0] as () => void)();
    oldList.resolve(listed(owner));
    await m.syncBrowserTimezone();
    await vi.waitFor(() => expect(put).toHaveBeenCalledTimes(1));
    expect(devices).toHaveBeenCalledTimes(2);
  });
});
