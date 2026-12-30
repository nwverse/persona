// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { mountFirstScreenStallBanner } from "./FirstScreenStall";

afterEach(() => {
  document.body.innerHTML = "";
});

describe("first-screen stall retry banner", () => {
  it("mounts a manual reload control and never reloads on its own", () => {
    document.body.innerHTML = "<main></main>";
    const retry = vi.fn();
    const remove = mountFirstScreenStallBanner("ws_not_open", retry);

    const banner = document.querySelector("[data-first-screen-stall]");
    expect(banner?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(retry).not.toHaveBeenCalled();

    (banner?.querySelector("button") as HTMLButtonElement).click();
    expect(retry).toHaveBeenCalledTimes(1);

    remove();
    expect(document.querySelector("[data-first-screen-stall]")).toBeNull();
  });
});
