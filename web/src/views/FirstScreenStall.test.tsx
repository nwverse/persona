// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  return {
    open: false,
    hello: false,
    listeners,
    reload: vi.fn(),
    enqueue: vi.fn(),
  };
});

vi.mock("../lib/store", () => ({
  isOpen: () => mocks.open,
  appSocketReady: () => mocks.hello,
  onAppSocket: (listener: () => void) => {
    mocks.listeners.add(listener);
    return () => { mocks.listeners.delete(listener); };
  },
  onAppSocketOpen: (listener: () => void) => {
    mocks.listeners.add(listener);
    return () => { mocks.listeners.delete(listener); };
  },
}));

vi.mock("../lib/chunk-recovery", () => ({ reloadPage: mocks.reload }));
vi.mock("../lib/diagnostic-report-queue", () => ({
  sharedDiagnosticReportQueue: () => ({ enqueue: mocks.enqueue }),
}));

import { FirstScreenMain } from "./FirstScreenStall";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(1_000_000);
  mocks.open = false;
  mocks.hello = false;
  mocks.listeners.clear();
  mocks.reload.mockReset();
  mocks.enqueue.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("FirstScreenMain", () => {
  it("shows a manual retry action after 15 seconds without reloading automatically", () => {
    act(() => {
      root.render(
        <FirstScreenMain navigationKey="/persona" criticalDataReady={false}>
          <div>Main content</div>
        </FirstScreenMain>,
      );
    });

    expect(host.querySelector("[data-first-screen-stall]")).toBeNull();
    act(() => { vi.advanceTimersByTime(14_999); });
    expect(host.querySelector("[data-first-screen-stall]")).toBeNull();
    act(() => { vi.advanceTimersByTime(1); });

    const notice = host.querySelector("[data-first-screen-stall]");
    expect(notice?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(mocks.enqueue).toHaveBeenCalledTimes(1);
    expect(mocks.enqueue.mock.calls[0]?.[0]).toMatchObject({
      reason: "first_screen_stall",
      phase: "ws_not_open",
    });
    expect(mocks.reload).not.toHaveBeenCalled();

    const button = host.querySelector("button");
    expect(button).not.toBeNull();
    act(() => { button!.click(); });
    expect(mocks.reload).toHaveBeenCalledTimes(1);

    act(() => { vi.advanceTimersByTime(60_000); });
    expect(mocks.enqueue).toHaveBeenCalledTimes(1);
  });
});
