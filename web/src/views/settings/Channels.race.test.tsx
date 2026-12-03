// @vitest-environment jsdom
// Async race tests for ChannelList (manager switches and stale refreshes) and BindSteps (in-flight poll after Cancel).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Channel, ChannelPrompt } from "../../lib/channels";

type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void; reject: (e: unknown) => void };
const defer = <T,>(): Deferred<T> => {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
};

const hub = vi.hoisted(() => ({
  listCalls: [] as { manager: string | undefined; req: Deferred<Channel[]> }[],
}));

vi.mock("../../lib/channels", async (original) => ({
  ...(await original<typeof import("../../lib/channels")>()),
  listChannels: vi.fn((manager?: string) => {
    const req = defer<Channel[]>();
    hub.listCalls.push({ manager, req });
    return req.promise;
  }),
  forgetChannels: vi.fn(),
}));

vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));

import { t } from "../../i18n";
import { BindSteps, ChannelList } from "./Channels";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const settle = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const makeChannel = (id: string, name: string): Channel =>
  ({
    id,
    name,
    kind: "im",
    source: "builtin",
    installed: true,
    enabled: true,
    state: "connected",
    capabilities: { push: true },
    bind: "none",
  }) as Channel;

beforeEach(() => {
  hub.listCalls = [];
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ChannelList and BindSteps async races", () => {
  it("reloads ChannelList when manager changes and ignores stale responses from the prior manager", async () => {
    act(() => root.render(<ChannelList manager="alpha" onOpen={() => {}} onMarketItem={() => {}} />));
    await settle();
    expect(hub.listCalls).toHaveLength(1);
    expect(hub.listCalls[0].manager).toBe("alpha");

    // Switch manager while alpha's listChannels is still in flight.
    act(() => root.render(<ChannelList manager="beta" onOpen={() => {}} onMarketItem={() => {}} />));
    await settle();
    expect(hub.listCalls).toHaveLength(2);
    expect(hub.listCalls[1].manager).toBe("beta");

    // Beta responds first, then stale alpha responds late (or fails).
    await act(async () => hub.listCalls[1].req.resolve([makeChannel("slack", "Beta Slack")]));
    await settle();
    expect(host.textContent).toContain("Beta Slack");

    await act(async () => hub.listCalls[0].req.resolve([makeChannel("wechat", "Alpha WeChat")]));
    await settle();
    expect(host.textContent).toContain("Beta Slack");
    expect(host.textContent).not.toContain("Alpha WeChat");
  });

  it("prevents an in-flight BindSteps poll from resurrecting a cancelled QR flow or restarting polling", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const qrPrompt: ChannelPrompt = {
      step: "scan",
      kind: "qr",
      qr: { size: 2, rows: ["10", "01"] },
      interval: 1,
    };
    const bindRequests: Deferred<ChannelPrompt>[] = [];
    const bind = vi.fn(() => {
      const req = defer<ChannelPrompt>();
      bindRequests.push(req);
      return req.promise;
    });

    act(() =>
      root.render(
        <BindSteps
          c={{ id: "wechat", name: "WeChat", bind: "qr" }}
          bind={bind}
          onDone={async () => {}}
        />,
      ),
    );
    await settle();

    // Start binding -> QR step appears.
    const startBtn = host.querySelector<HTMLButtonElement>("button")!;
    act(() => startBtn.click());
    await settle();
    expect(bindRequests).toHaveLength(1);
    await act(async () => bindRequests[0].resolve(qrPrompt));
    await settle();
    expect(host.querySelector('svg[role="img"]')).not.toBeNull();

    // Advance timer 1s so useStepPolling kicks off an in-flight poll request.
    await act(async () => { vi.advanceTimersByTime(1000); });
    await settle();
    expect(bindRequests).toHaveLength(2);

    // User cancels while the poll request is still in flight.
    const cancelBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("common.cancel"),
    )!;
    expect(cancelBtn).toBeTruthy();
    act(() => cancelBtn.click());
    await settle();
    expect(host.querySelector('svg[role="img"]')).toBeNull();

    // Stale in-flight poll resolves after Cancel: must not resurrect QR UI or schedule further polls.
    await act(async () => bindRequests[1].resolve(qrPrompt));
    await settle();
    expect(host.querySelector('svg[role="img"]')).toBeNull();

    await act(async () => { vi.advanceTimersByTime(5000); });
    await settle();
    expect(bind).toHaveBeenCalledTimes(2);
  });
});
