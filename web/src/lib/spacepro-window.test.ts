import { afterEach, expect, it, vi } from "vitest";
import { canOpenSpaceProWindow, openSpaceProWindow } from "./spacepro-window";

const gateway = "http://p-0123456789abcdef0123456789abcdef.persona.localhost:42001";
function host(origin: string, topLevel = true) {
  const assign = vi.fn();
  const panel = { location: { assign } };
  Object.defineProperty(panel, "top", { value: topLevel ? panel : {} });
  vi.stubGlobal("location", new URL(origin));
  vi.stubGlobal("navigator", { userAgent: "Chromium PersonaSpacePro/1" });
  vi.stubGlobal("window", panel);
  return assign;
}
afterEach(() => vi.unstubAllGlobals());

it("passes the selected machine and session to Android in the original click", () => {
  const assign = host(gateway);
  expect(openSpaceProWindow("Mac & Studio", "会话 /1")).toBe(true);
  const route = new URL(assign.mock.calls[0][0], gateway);
  expect(route.pathname).toBe("/_spacepro/window");
  expect(Object.fromEntries(route.searchParams)).toEqual({ type: "agent", machine: "Mac & Studio", session: "会话 /1" });
  expect(openSpaceProWindow("Mac & Studio")).toBe(true);
  const screen = new URL(assign.mock.calls[1][0], gateway);
  expect(Object.fromEntries(screen.searchParams)).toEqual({ type: "screen", machine: "Mac & Studio" });
});

it("exposes native window actions only on the top-level paired gateway", () => {
  for (const [origin, topLevel] of [[gateway, false], ["http://localhost:42001", true]] as const) {
    const assign = host(origin, topLevel);
    expect(canOpenSpaceProWindow()).toBe(false);
    expect(openSpaceProWindow("studio")).toBe(false);
    expect(assign).not.toHaveBeenCalled();
  }
});
