// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "./api";
import { installPlacementCounter, placementAction, recordPlacementUse } from "./ui-placement-activation";
import { changeUsage, connectUsage, usageSnapshot } from "./ui-placement-usage";
import { uIPlacementManagerID, type UIPlacementOwnerRef } from "./ui-placements-wire";

vi.mock("./api", () => ({
  api: vi.fn(),
  credentialOwner: () => "login",
  ApiError: class extends Error {
    constructor(readonly status: number) { super(); }
  },
}));

const shared: UIPlacementOwnerRef = { kind: "hub_public", hub_scope: "home", manager_id: uIPlacementManagerID("shared") };
const personal: UIPlacementOwnerRef = { ...shared, kind: "assistant_private", manager_id: uIPlacementManagerID("personal") };
const policy = { owner: shared, generation: 1, enabled: true };
const request = vi.mocked(api);

beforeEach(() => {
  vi.useFakeTimers();
  request.mockReset().mockResolvedValue(policy);
});
afterEach(() => {
  connectUsage();
  installPlacementCounter(undefined);
  vi.useRealTimers();
});

describe("placement usage", () => {
  it("counts one activation per surface and drops a second lifecycle flush", async () => {
    connectUsage(shared);
    await Promise.resolve();
    const run = vi.fn(() => 42);
    const select = placementAction("compact", "core/message.footer", "core/message.copy", "overflow", run);
    expect(select()).toBe(42);
    expect(run).toHaveBeenCalledTimes(1);
    recordPlacementUse("compact", "core/message.footer", "core/message.copy", "direct");
    window.dispatchEvent(new Event("pagehide"));
    window.dispatchEvent(new Event("pagehide"));
    await vi.advanceTimersByTimeAsync(60_000);
    expect(request).toHaveBeenCalledTimes(2);
    expect(request.mock.calls[1]).toEqual(["/navigation/placements/usage", expect.objectContaining({
      method: "POST", passiveReport: true, skipManagerSelection: true, keepalive: true,
      json: { owner: shared, generation: 1, buckets: [{
        day: new Date().toISOString().slice(0, 10), scope: "web:compact", region_id: "core/message.footer",
        id: "core/message.copy", direct: 1, overflow: 1,
      }] },
    })]);
  });

  it("drops pending increments on disable and allows clearing while disabled", async () => {
    connectUsage(shared);
    await Promise.resolve();
    recordPlacementUse("regular", "core/message.footer", "core/message.copy", "direct");
    const disabled = { ...policy, generation: 2, enabled: false };
    request.mockResolvedValueOnce(disabled);
    expect(await changeUsage(policy, false)).toBe(true);
    recordPlacementUse("regular", "core/message.footer", "core/message.copy", "direct");
    request.mockResolvedValueOnce({ ...disabled, generation: 3 });
    expect(await changeUsage(disabled, "clear")).toBe(true);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(request.mock.calls.map(([, opts]) => opts?.method)).toEqual([undefined, "PATCH", "DELETE"]);
    expect(usageSnapshot()[0].policy?.enabled).toBe(false);
  });

  it("does not send a pending private prompt to a different manager", async () => {
    request.mockResolvedValueOnce({ ...policy, owner: personal });
    connectUsage(undefined, personal);
    await Promise.resolve();
    recordPlacementUse("regular", "core/composer.saved-prompts", "prompt-id", "direct");
    connectUsage(shared);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(request.mock.calls.map(([path]) => path)).toEqual([
      "/managers/personal/navigation/placements/usage", "/navigation/placements/usage",
    ]);
  });

  it("refreshes on conflict without replaying increments", async () => {
    connectUsage(shared);
    await Promise.resolve();
    request.mockRejectedValueOnce(new ApiError(409, "conflict", {}));
    recordPlacementUse("regular", "core/message.footer", "core/message.copy", "direct");
    await vi.advanceTimersByTimeAsync(120_000);
    expect(request.mock.calls.map(([, opts]) => opts?.method)).toEqual([undefined, "POST", undefined]);
  });

  it("keeps the host action working when the collector fails", () => {
    installPlacementCounter(() => { throw new Error("collector offline"); });
    expect(placementAction("compact", "region", "entry", "direct", (n: number) => n + 1)(2)).toBe(3);
  });
});
