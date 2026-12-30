// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ reload: vi.fn() }));

vi.mock("../lib/store", () => ({
  isOpen: () => false,
  appSocketReady: () => false,
  onAppSocket: () => () => {},
}));
vi.mock("../lib/chunk-recovery", () => ({
  reloadPage: mocks.reload,
  reloadClearingShell: mocks.reload,
}));
vi.mock("../lib/ui-placements-client", () => ({ usePublicUIPlacements: () => [] }));
vi.mock("../ui/media-query", () => ({ NARROW: "(max-width: 1px)", useMedia: () => false }));
vi.mock("./machines/devices-actions-placements", () => ({
  DEVICES_CONNECTION_DETAILS: "core/devices.connection-details",
  projectDevicesActions: () => ({ visibility: { "core/devices.connection-details": "visible" } }),
}));

import { ConnectionPill } from "./ConnectionPill";
import { NO_LINK } from "../lib/connection";
import { clearFirstScreenStall, publishFirstScreenStall } from "../lib/first-screen-watchdog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  mocks.reload.mockReset();
  clearFirstScreenStall();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearFirstScreenStall();
});

describe("first-screen stall retry", () => {
  it("uses the existing connection pill as a manual reload action", () => {
    act(() => {
      root.render(<ConnectionPill deps={{ conn: "connecting", link: NO_LINK }} />);
    });
    expect(host.querySelector("[data-first-screen-stall]")).toBeNull();

    act(() => {
      publishFirstScreenStall({ navigationID: "nav-1", phase: "ws_not_open" });
    });
    const retry = host.querySelector("[data-first-screen-stall]");
    expect(retry?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(mocks.reload).not.toHaveBeenCalled();

    act(() => { (retry as HTMLButtonElement).click(); });
    expect(mocks.reload).toHaveBeenCalledTimes(1);
  });
});
