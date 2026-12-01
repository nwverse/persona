import { afterEach, expect, it, vi } from "vitest";
const mocks = vi.hoisted(() => ({ api: vi.fn(), refresh: vi.fn(), owner: "owner-a" }));
vi.mock("./api", () => ({ api: mocks.api, credentialOwner: () => mocks.owner, enc: encodeURIComponent }));
vi.mock("./manager-choice", () => ({ MANAGER_HEADER: "X-Persona-Manager" }));
vi.mock("./usage-refresh", () => ({ refreshUsageWindows: mocks.refresh }));
import { queryAGYQuota } from "./manual-quota";
import { MANAGER_HEADER } from "./manager-choice";
afterEach(() => { mocks.api.mockReset(); mocks.refresh.mockReset(); mocks.owner = "owner-a"; });
it("queries the selected machine and launcher under its manager without duplicating the caller refresh", async () => {
  mocks.api.mockResolvedValue({ records: [] }); mocks.refresh.mockResolvedValue(undefined);
  await queryAGYQuota("machine-a", "agy", "manager-a");
  expect(mocks.api).toHaveBeenCalledWith(expect.stringContaining("machine=machine-a&launcher=agy"), expect.objectContaining({ method: "POST", headers: { [MANAGER_HEADER]: "manager-a" } }));
  expect(mocks.api.mock.calls[0][0]).toMatch(/^\/launchers\/health\/quota\/check\?/);
  expect(mocks.refresh).not.toHaveBeenCalled();
});
it("does not refresh a replacement credential's quota after an older check returns", async () => {
  mocks.api.mockImplementation(async () => { mocks.owner = "owner-b"; return {}; });
  await expect(queryAGYQuota()).rejects.toMatchObject({ name: "AbortError" });
  expect(mocks.refresh).not.toHaveBeenCalled();
});
