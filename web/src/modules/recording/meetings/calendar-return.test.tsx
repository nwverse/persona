// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { forgetReturn, readReturn } from "../../../lib/lark-sync";
import { parse } from "../../../lib/router";
import { LarkOAuthReturn } from "../../../views/settings/LarkOAuthReturn";
import { calendarGrantRedirect } from "./meeting-parts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  vi.unstubAllGlobals();
  forgetReturn();
  history.replaceState(null, "", "/");
});

it.each([
  ["decline", "?error=access_denied&state=denied", "settings-larksync.return_calendar_declined_title"],
  ["failure", "?code=expired&state=failed", "settings-larksync.return_calendar_failed_title"],
] as const)("returns a Feishu calendar grant to Meetings after a new-tab %s", async (outcome, query, title) => {
  history.replaceState(null, "", "/meetings");
  const redirect = calendarGrantRedirect("feishu");
  expect(redirect).toBe(location.origin + "/lark-oauth");
  sessionStorage.clear(); // The new tab has no opener.
  history.replaceState(null, "", redirect + query);
  expect(parse(location.pathname)).toEqual({ name: "lark-oauth" });
  expect(readReturn()).toMatchObject({ back: "/meetings", purpose: "calendar" });

  const request = vi.fn<typeof fetch>(async () => Response.json({ error: "expired" }, { status: 400 }));
  vi.stubGlobal("fetch", request);
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(<LarkOAuthReturn onToggleSidebar={() => {}} />));
    expect(location.search).toBe("");
    expect(host.textContent).toContain(t(title));
    if (outcome === "decline") {
      expect(request).not.toHaveBeenCalled();
    } else {
      expect(request).toHaveBeenCalledTimes(1);
      const [url, init] = request.mock.calls[0]!;
      expect(url).toBe("/api/v1/bots/feishu/sync/oauth");
      expect(init?.method).toBe("POST");
      expect(JSON.parse(String(init?.body))).toEqual({ state: "failed", code: "expired" });
    }
    const back = [...host.querySelectorAll("button")].find(b => b.textContent === t("settings-larksync.return_back_meetings"));
    expect(back).toBeTruthy();
    await act(async () => { back!.click(); });
    expect(location.pathname).toBe("/meetings");
    expect(readReturn().purpose).toBeUndefined();
  } finally {
    act(() => root.unmount());
    host.remove();
  }
});
