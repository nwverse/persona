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

vi.mock("../lib/chunk-recovery", () => ({
  reloadPage: mocks.reload,
  reloadClearingShell: mocks.reload,
}));
vi.mock("../lib/diagnostic-report-queue", () => ({
  sharedDiagnosticReportQueue: () => ({ enqueue: mocks.enqueue }),
}));
vi.mock("../lib/ui-placements-client", () => ({ usePublicUIPlacements: () => [] }));
vi.mock("../ui/media-query", () => ({ NARROW: "(max-width: 1px)", useMedia: () => false }));
vi.mock("./machines/devices-actions-placements", () => ({
  DEVICES_CONNECTION_DETAILS: "core/devices.connection-details",
  projectDevicesActions: () => ({ visibility: { "core/devices.connection-details": "visible" } }),
}));

import { ConnectionPill } from "./ConnectionPill";
import { NO_LINK } from "../lib/connection";
import { clearFirstScreenStall } from "../lib/first-screen-watchdog";
import { useFirstScreenWatchdog } from "./FirstScreenStall";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

function Harness({ navigationKey }: { navigationKey: string }) {
  const firstScreen = useFirstScreenWatchdog({ navigationKey, criticalDataReady: false });
  return (
    <div>
      <div key={firstScreen.navigationID} ref={firstScreen.contentRef}>Main content</div>
      <ConnectionPill deps={{ conn: "connecting", link: NO_LINK }} />
    </div>
  );
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(1_000_000);
  mocks.open = false;
  mocks.hello = false;
  mocks.listeners.clear();
  mocks.reload.mockReset();
  mocks.enqueue.mockReset();
  clearFirstScreenStall();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearFirstScreenStall();
  vi.useRealTimers();
});

describe("first-screen stall retry", () => {
  it("turns the connection pill into a manual reload action only after 15 seconds", async () => {
    act(() => {
      root.render(<Harness navigationKey="/persona" />);
    });

    expect(host.querySelector("[data-first-screen-stall]")).toBeNull();
    act(() => { vi.advanceTimersByTime(14_999); });
    expect(host.querySelector("[data-first-screen-stall]")).toBeNull();
    act(() => { vi.advanceTimersByTime(1); });
    await act(async () => { await Promise.resolve(); });

    const retry = host.querySelector("[data-first-screen-stall]");
    expect(retry?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(mocks.enqueue).toHaveBeenCalledTimes(1);
    expect(mocks.enqueue.mock.calls[0]?.[0]).toMatchObject({
      reason: "first_screen_stall",
      phase: "ws_not_open",
    });
    expect(mocks.reload).not.toHaveBeenCalled();

    act(() => { (retry as HTMLButtonElement).click(); });
    expect(mocks.reload).toHaveBeenCalledTimes(1);

    act(() => { vi.advanceTimersByTime(60_000); });
    expect(mocks.enqueue).toHaveBeenCalledTimes(1);
  });
});
