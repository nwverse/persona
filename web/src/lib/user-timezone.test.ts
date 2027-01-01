// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.fn();
const lookup = vi.fn();
const manager = vi.fn();
const route = vi.fn();
const { ApiError } = vi.hoisted(() => ({
  ApiError: class extends Error {
    status: number;
    constructor(status: number) {
      super("Device check denied");
      this.status = status;
    }
  },
}));
const temporary = vi.fn();
const getToken = vi.fn();
const onCredentialChange = vi.fn();

vi.mock("./manager-choice", () => ({
  MANAGER_HEADER: "X-Persona-Manager",
  shownManager: () => manager(),
  managerHeaderFor: (path: string) => route(path),
}));

vi.mock("./api", () => ({
  ApiError,
  credentialOwner: () => "owner",
  api: (path: string, ...args: unknown[]) => path === "/auth/tokens" ? lookup(...args) : api(path, ...args),
  getToken: (...a: unknown[]) => getToken(...a),
  isTemporaryViewSession: () => temporary(),
  onCredentialChange: (...a: unknown[]) => onCredentialChange(...a),
}));

async function freshModule() {
  vi.resetModules();
  return import("./user-timezone");
}

const owner = { id: "browser", role: "full", kind: "web" };

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

beforeEach(() => {
  localStorage.clear();
  manager.mockReset().mockReturnValue("first");
  route.mockReset().mockImplementation(() => manager());
  lookup.mockReset().mockResolvedValue({ current: owner.id, tokens: [owner] });
  temporary.mockReset().mockReturnValue(false);
  api.mockReset();
  getToken.mockReset();
  onCredentialChange.mockReset();
  api.mockResolvedValue({});
  getToken.mockReturnValue("jd_browser");
});

describe("syncBrowserTimezone", () => {
  it("PUTs the browser IANA zone once with a credential", async () => {
    const m = await freshModule();
    expect(m.browserTimeZone()).toMatch(/^[A-Za-z][A-Za-z0-9_+-]*(\/[A-Za-z0-9_+-]+)*$/);
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
    const [path, init] = api.mock.calls[0] as [string, { method: string; json: { timezone: string } }];
    expect(path).toBe("/assistant");
    expect(init.method).toBe("PUT");
    expect(init.json.timezone).toBe(m.browserTimeZone());
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("sends no request without a token, then exactly one after a credential change (review finding 5)", async () => {
    getToken.mockReturnValue("");
    const m = await freshModule();
    m.startBrowserTimezoneSync();
    await Promise.resolve();
    await Promise.resolve();
    expect(api).not.toHaveBeenCalled();

    // The credential listener is registered; a login sets a token and fires it.
    expect(onCredentialChange).toHaveBeenCalledTimes(1);
    const listener = onCredentialChange.mock.calls[0]![0] as () => void;
    getToken.mockReturnValue("jd_new");
    listener();
    await vi.waitFor(() => expect(api).toHaveBeenCalledTimes(1));
    const [, init] = api.mock.calls[0] as [string, { method: string }];
    expect(init.method).toBe("PUT");
  });

  it("limits retries after a failed write", async () => {
    vi.useFakeTimers();
    api.mockRejectedValueOnce(new Error("offline"));
    const m = await freshModule();
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
    await Promise.all(Array.from({ length: 50 }, () => m.syncBrowserTimezone()));
    expect(api).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(60_001);
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(2);
  });

  it("timezoneSyncReady resolves after the first credentialed sync settles", async () => {
    let resolvePut: () => void = () => {};
    api.mockReturnValueOnce(new Promise<void>((resolve) => { resolvePut = resolve; }));
    const m = await freshModule();
    void m.syncBrowserTimezone(); // starts the PUT and records firstSync
    const ready = m.timezoneSyncReady();
    let readySettled = false;
    void ready.then(() => { readySettled = true; });
    await vi.waitFor(() => expect(api).toHaveBeenCalledTimes(1));
    expect(readySettled).toBe(false);
    resolvePut();
    await vi.waitFor(() => expect(readySettled).toBe(true));
  });

  it.each([
    { webdriver: true }, { userAgent: "HeadlessChrome/123" },
    { userAgentData: { brands: [{ brand: "HeadlessChromium" }] } },
  ])("skips automation before reading credentials (%j)", async nav => {
    vi.stubGlobal("navigator", nav);
    const m = await freshModule();
    m.startBrowserTimezoneSync();
    await m.ensureBrowserTimezoneSynced();
    expect(getToken).not.toHaveBeenCalled();
    expect(lookup).not.toHaveBeenCalled();
    expect(api).not.toHaveBeenCalled();
  });

  it.each(["jv_view", "jp_pair", "jd_probe_sample", "pext_example", "unknown"])("skips %s", async token => {
    getToken.mockReturnValue(token);
    const m = await freshModule();
    await m.syncBrowserTimezone();
    expect(lookup).not.toHaveBeenCalled();
    expect(api).not.toHaveBeenCalled();
  });

  it("honors a read-only socket hello even during device verification", async () => {
    const m = await freshModule();
    let readOnly = false;
    lookup.mockImplementationOnce(() => {
      readOnly = true;
      return Promise.resolve({ current: owner.id, tokens: [owner] });
    });
    m.bindTimezoneSession(() => readOnly);
    m.startBrowserTimezoneSync();
    await m.ensureBrowserTimezoneSynced();
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(api).not.toHaveBeenCalled();
  });

  it("fails closed on a temporary session or an unreadable session flag", async () => {
    const m = await freshModule();
    temporary.mockReturnValueOnce(true).mockImplementation(() => { throw new Error("blocked"); });
    await m.syncBrowserTimezone();
    await m.syncBrowserTimezone();
    expect(lookup).not.toHaveBeenCalled();
    expect(api).not.toHaveBeenCalled();
  });

  it.each([
    { role: "readonly" }, { role: "answer" }, { role: "scoped" }, { role: undefined },
    { kind: "readonly" }, { kind: "other" }, { scopes: ["read"] }, { id: "different" },
    { expires_at: "2030-01-01T00:00:00Z" }, { revoked_at: "2025-01-01T00:00:00Z" },
  ])("requires a durable full browser (%j)", async change => {
    lookup.mockResolvedValue({ current: owner.id, tokens: [{ ...owner, ...change }] });
    const m = await freshModule();
    await m.syncBrowserTimezone();
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(api).not.toHaveBeenCalled();
  });

  it("never writes after a failed identity lookup or credential replacement", async () => {
    lookup.mockRejectedValueOnce(new Error("offline"));
    const m = await freshModule();
    await m.syncBrowserTimezone();
    getToken.mockReturnValue("jd_second");
    lookup.mockImplementationOnce(() => {
      getToken.mockReturnValue("jd_third");
      return Promise.resolve({ current: owner.id, tokens: [owner] });
    });
    await m.syncBrowserTimezone();
    expect(lookup).toHaveBeenCalledTimes(2);
    expect(api).not.toHaveBeenCalled();
  });

  it("joins reentrant calls and coalesces tabs without storing a credential", async () => {
    let tail = Promise.resolve();
    const request = vi.fn((_key: string, _options: LockOptions, run: () => Promise<number>) => {
      const next = tail.then(run);
      tail = next.then(() => undefined);
      return next;
    });
    vi.stubGlobal("navigator", { locks: { request } });
    const first = await freshModule();
    const second = await freshModule();
    lookup.mockImplementationOnce(() => {
      void first.syncBrowserTimezone();
      return Promise.resolve({ current: owner.id, tokens: [owner] });
    });
    await Promise.all(Array.from({ length: 64 }, (_, i) => (i % 2 ? first : second).syncBrowserTimezone()));
    expect(lookup).toHaveBeenCalledTimes(2);
    expect(request).toHaveBeenCalledTimes(2);
    expect(api).toHaveBeenCalledTimes(1);
    expect(api.mock.calls[0][1].token).toBe("jd_browser");
    expect(JSON.stringify(localStorage)).not.toContain("jd_browser");
    expect(JSON.stringify(request.mock.calls)).not.toContain("jd_browser");
  });

  it("blocks lazy reads before the startup listener when the socket is read-only", async () => {
    const m = await freshModule();
    m.bindTimezoneSession(() => true);
    await m.ensureBrowserTimezoneSynced();
    expect(lookup).not.toHaveBeenCalled();
    expect(api).not.toHaveBeenCalled();
  });

  it.each([401, 403])("stops checking a denied credential after HTTP %i", async status => {
    vi.useFakeTimers();
    lookup.mockRejectedValueOnce(new ApiError(status));
    const m = await freshModule();
    await m.syncBrowserTimezone();
    vi.advanceTimersByTime(120_000);
    await m.syncBrowserTimezone();
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(api).not.toHaveBeenCalled();
    getToken.mockReturnValue("jd_replacement");
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
  });

  it.each(["quota", "blocked", "malformed", "completion"])("treats storage failure as optional (%s)", async mode => {
    vi.useFakeTimers();
    const m = await freshModule();
    const fail = () => { throw new DOMException("Unavailable", "QuotaExceededError"); };
    if (mode === "quota") vi.spyOn(Storage.prototype, "setItem").mockImplementation(fail);
    if (mode === "blocked") vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new DOMException("Blocked", "SecurityError");
    });
    if (mode === "malformed") vi.spyOn(Storage.prototype, "getItem").mockReturnValue("{");
    if (mode === "completion") vi.spyOn(Storage.prototype, "setItem").mockImplementationOnce(() => {}).mockImplementation(fail);
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(120_000);
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(1);
    expect(lookup).toHaveBeenCalledTimes(1);
  });

  it("falls back when Web Locks denies access without timeout support", async () => {
    const m = await freshModule();
    const request = vi.fn().mockRejectedValue(new DOMException("Denied", "SecurityError"));
    vi.stubGlobal("navigator", { locks: { request } });
    vi.stubGlobal("AbortSignal", {});
    await m.syncBrowserTimezone();
    expect(request).toHaveBeenCalledTimes(1);
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("does not bypass a lock timeout or retry a failed callback", async () => {
    const m = await freshModule();
    const request = vi.fn().mockRejectedValueOnce(new DOMException("Expired", "TimeoutError"))
      .mockImplementation((_key, _options, run) => run());
    vi.stubGlobal("navigator", { locks: { request } });
    await m.syncBrowserTimezone();
    expect(api).not.toHaveBeenCalled();
    manager.mockReturnValue("second");
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked"); });
    api.mockRejectedValueOnce(new Error("offline"));
    await m.syncBrowserTimezone();
    expect(request).toHaveBeenCalledTimes(2);
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("leaves the default route to the hub and pins an explicit choice", async () => {
    const m = await freshModule();
    manager.mockReturnValue("assistant");
    route.mockReturnValue(undefined);
    await m.syncBrowserTimezone();
    expect(route).toHaveBeenCalledWith("/assistant");
    const implicit = api.mock.calls[0][1];
    expect(implicit.headers).toBeUndefined();
    expect(implicit.skipManagerSelection).toBe(true);

    route.mockReturnValue("second");
    expect(implicit.isAuthContextCurrent()).toBe(false);
    manager.mockReturnValue("second");
    await m.syncBrowserTimezone();
    expect(api).toHaveBeenCalledTimes(2);
    expect(api.mock.calls[1][1]).toMatchObject({
      headers: { "X-Persona-Manager": "second" }, skipManagerSelection: true,
    });
  });

  it("pins the verified auth context and keeps each manager's cooldown", async () => {
    const m = await freshModule();
    api.mockRejectedValueOnce(new Error("offline"));
    await m.syncBrowserTimezone();
    const init = api.mock.calls[0][1];
    expect(init.headers["X-Persona-Manager"]).toBe("first");
    expect(init.tokenOwner).toBe("owner");
    expect(init.isAuthContextCurrent()).toBe(true);
    manager.mockReturnValue("second");
    expect(init.isAuthContextCurrent()).toBe(false);
    await m.syncBrowserTimezone();
    manager.mockReturnValue("first");
    await m.syncBrowserTimezone();
    expect(lookup).toHaveBeenCalledTimes(2);
    expect(api.mock.calls.map(([, options]) => options.headers["X-Persona-Manager"])).toEqual(["first", "second"]);
  });

  it("skips the PUT if the target changes during verification", async () => {
    const m = await freshModule();
    lookup.mockImplementationOnce(async () => {
      manager.mockReturnValue("second");
      return { current: owner.id, tokens: [owner] };
    });
    await m.syncBrowserTimezone();
    expect(api).not.toHaveBeenCalled();
  });
});
