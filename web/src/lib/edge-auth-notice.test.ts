import { beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { reloadForSignIn } from "./edge-auth";
import { resetEdgeAuthNoticeForTests, watchEdgeAuthPreservation } from "./edge-auth-notice";
import {
  noteSignInRecovered,
  preserveForSignInReload,
  registerSignInPreserver,
  resetSignInPreservationForTests,
} from "./sign-in-preservation";

vi.mock("../ui/atoms", () => ({ toast: vi.fn(), dropToastsSaying: vi.fn() }));
vi.mock("./edge-auth", async (actual) => ({
  ...await actual<typeof import("./edge-auth")>(),
  reloadForSignIn: vi.fn(() => true),
}));

beforeEach(() => {
  resetSignInPreservationForTests();
  resetEdgeAuthNoticeForTests();
  vi.mocked(toast).mockClear();
  vi.mocked(reloadForSignIn).mockClear();
});

describe("deferred sign-in notice", () => {
  it("uses one sticky non-destructive toast whose action continues after preservation", async () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    preserveForSignInReload();

    expect(toast).toHaveBeenCalledWith(t("app.edge_auth_required"), "info", expect.objectContaining({
      label: t("app.edge_auth_sign_in"),
      sticky: true,
    }));
    expect(reloadForSignIn).not.toHaveBeenCalled();

    const action = vi.mocked(toast).mock.calls[0][2]!;
    action.run();
    await expect.poll(() => vi.mocked(reloadForSignIn).mock.calls.length).toBe(1);
    expect(reloadForSignIn).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    stop();
    unregister();
  });

  it("does not stack repeat interceptions, and arms again after the connection recovers", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    preserveForSignInReload();
    preserveForSignInReload();
    expect(toast).toHaveBeenCalledTimes(1);

    noteSignInRecovered();
    preserveForSignInReload();
    expect(toast).toHaveBeenCalledTimes(2);
    stop();
    unregister();
  });
});
