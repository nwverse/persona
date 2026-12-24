// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import { reloadForSignIn } from "../lib/edge-auth";
import { preserveForSignInReload, registerSignInPreserver, resetSignInPreservationForTests } from "../lib/sign-in-preservation";
import { EdgeAuthBanner } from "./EdgeAuthBanner";

vi.mock("../lib/edge-auth", async (actual) => ({
  ...await actual<typeof import("../lib/edge-auth")>(),
  reloadForSignIn: vi.fn(() => true),
}));

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  resetSignInPreservationForTests();
  vi.mocked(reloadForSignIn).mockClear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("deferred sign-in banner", () => {
  it("shows a non-destructive notice instead of reloading, and can be dismissed", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    preserveForSignInReload();
    act(() => root.render(<EdgeAuthBanner />));
    const banner = host.querySelector("[data-edge-auth-banner]");
    expect(banner?.textContent).toContain(t("app.edge_auth_required"));
    expect(reloadForSignIn).not.toHaveBeenCalled();

    act(() => banner!.querySelector<HTMLButtonElement>("button:last-child")!.click());
    expect(host.querySelector("[data-edge-auth-banner]")).toBeNull();
    unregister();
  });

  it("uses the explicit sign-in action to finish preservation and continue the reload", async () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    preserveForSignInReload();
    act(() => root.render(<EdgeAuthBanner />));
    const action = host.querySelector<HTMLButtonElement>("[data-edge-auth-banner] button")!;
    await act(async () => { action.click(); await Promise.resolve(); });
    expect(reloadForSignIn).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    unregister();
  });
});
