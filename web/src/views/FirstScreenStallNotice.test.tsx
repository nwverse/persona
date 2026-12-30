// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FirstScreenStallNotice } from "./FirstScreenStallNotice";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("FirstScreenStallNotice", () => {
  it("uses the shared button and invokes the manual retry callback", () => {
    const retry = vi.fn();
    act(() => root.render(<FirstScreenStallNotice phase="ws_not_open" onRetry={retry} />));

    const notice = host.querySelector("[data-first-screen-stall]");
    const button = notice?.querySelector("button");
    expect(notice?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(button?.getAttribute("data-ui-placement")).toBe("core/shell.navigation-and-connection");
    expect(retry).not.toHaveBeenCalled();

    act(() => button!.click());
    expect(retry).toHaveBeenCalledTimes(1);
  });
});
