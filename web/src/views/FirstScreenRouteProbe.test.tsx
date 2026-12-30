// @vitest-environment jsdom
import { act, lazy, Suspense, useEffect, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FirstScreenRouteProbe } from "./FirstScreenRouteProbe";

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

describe("FirstScreenRouteProbe", () => {
  it("does not remount the page subtree when only the route identity changes", () => {
    let mounts = 0;
    const onReady = vi.fn();
    function Page() {
      useEffect(() => { mounts += 1; }, []);
      return <div>page</div>;
    }
    const render = (routeKey: string) => (
      <Suspense fallback={<div>loading</div>}>
        <FirstScreenRouteProbe routeKey={routeKey} onReady={onReady}>
          <Page />
        </FirstScreenRouteProbe>
      </Suspense>
    );

    act(() => root.render(render("/persona")));
    act(() => root.render(render("/inbox/one?focus=two")));

    expect(mounts).toBe(1);
    expect(onReady).toHaveBeenLastCalledWith("/inbox/one?focus=two");
  });

  it("reports a suspended route only after that route content commits", async () => {
    const onReady = vi.fn();
    let resolvePage!: (value: { default: () => ReactElement }) => void;
    const LazyPage = lazy(() => new Promise<{ default: () => ReactElement }>((resolve) => {
      resolvePage = resolve;
    }));
    const render = (routeKey: string, suspended: boolean) => (
      <Suspense fallback={<div>loading</div>}>
        <FirstScreenRouteProbe routeKey={routeKey} onReady={onReady}>
          {suspended ? <LazyPage /> : <div>ready</div>}
        </FirstScreenRouteProbe>
      </Suspense>
    );

    act(() => root.render(render("/persona", false)));
    expect(onReady).toHaveBeenLastCalledWith("/persona");

    act(() => root.render(render("/inbox/one", true)));
    expect(onReady).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolvePage({ default: () => <div>loaded inbox</div> });
      await Promise.resolve();
    });
    expect(onReady).toHaveBeenLastCalledWith("/inbox/one");
  });
});
