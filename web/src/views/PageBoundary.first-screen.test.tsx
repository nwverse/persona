// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PageBoundary } from "./PageBoundary";

const reload = vi.hoisted(() => vi.fn());
vi.mock("../lib/chunk-recovery", async (importOriginal) => ({
  ...await importOriginal<typeof import("../lib/chunk-recovery")>(),
  reloadClearingShell: reload,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  reload.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PageBoundary first-screen stall recovery", () => {
  it("keeps the page mounted and reloads only when the recovery button is pressed", () => {
    act(() => {
      root.render(
        <PageBoundary page="/persona" stalledPhase="ws_not_open">
          <div>existing page state</div>
        </PageBoundary>,
      );
    });

    expect(host.textContent).toContain("existing page state");
    const banner = host.querySelector("[data-first-screen-stall]");
    const button = banner?.querySelector("button");
    expect(banner?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(reload).not.toHaveBeenCalled();

    act(() => button!.click());
    expect(reload).toHaveBeenCalledTimes(1);
  });
});
