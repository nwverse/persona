// @vitest-environment jsdom
// Settings › Models as pages (#18378): which pages a hub has, which one opens, and that each keeps its sections'
// #settings-* anchors.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { ModelsPage } from "./models-pages";
import { ModelsSettings } from "./ModelsSettings";

const hub = vi.hoisted(() => ({ features: [] as string[] }));
vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  type State = ReturnType<typeof real.getState>;
  return { ...real, useStore: <T,>(select: (s: State) => T): T => select({ ...real.getState(), features: hub.features, machines: [{ id: "m1", name: "Office Mac", online: true }] } as State) };
});
// The pages' own cards have their tests; here only where each is mounted.
vi.mock("./ModelConfiguration", () => ({
  ModelConfiguration: ({ open }: { open: string | null }) => <div data-card="model-config" data-open={open ?? undefined} />,
}));
vi.mock("./ExecutionChannelsCard", () => ({ ExecutionChannelsCard: () => <div data-card="channels" /> }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let status: { pools: number; catalog: number };
let pools: unknown[];
let requests: string[];
let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, code = 200) => new Response(JSON.stringify(body), { status: code, headers: { "content-type": "application/json" } });
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const onPage = vi.fn<(page: ModelsPage) => void>();
const onPurpose = vi.fn();

async function mount(requested: ModelsPage | null, purpose: string | null = null) {
  await act(async () => {
    root.render(
      <ModelsSettings requested={requested} onPage={onPage} providers={<div data-card="providers" />} purpose={purpose} onPurpose={onPurpose} onProviders={() => {}} />,
    );
  });
  await flush();
}

const shown = () => host.querySelector("[data-models-page]")?.getAttribute("data-models-page");
const segments = () => [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')];
const labels = () => segments().map((b) => b.textContent);
const cards = () => [...host.querySelectorAll<HTMLElement>("[data-card]")].map((el) => el.dataset.card);

beforeEach(async () => {
  await initI18n("en");
  hub.features = ["execution_pools"];
  status = { pools: 200, catalog: 200 };
  pools = [{ id: "coding", name: "Coding", kind: "node", spec: { runtime: "codex", channel: "gw" }, source: "explicit", materialized: true, ready_machines: [], active_tasks: 0, available_slots: -1 }];
  requests = [];
  onPage.mockClear();
  onPurpose.mockClear();
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    requests.push(url);
    if (url.endsWith("/execution/pools")) {
      return status.pools === 200 ? json({ revision: 1, pools, default_slots: {}, rollbacks: [] }) : json({ error: "not found" }, status.pools);
    }
    if (url.includes("/execution/catalog")) {
      return status.catalog === 200 ? json({ runtimes: [{ runtime: "codex" }], channels: [], machines: [] }) : json({ error: "not found" }, status.catalog);
    }
    if (url.endsWith("/execution/topology")) return json({ revision: 1, zones: [], project_routes: [] });
    return json({ error: "not found" }, 404);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the pages a hub has", () => {
  it("opens on Pools and offers all four when the hub announces pools", async () => {
    await mount(null);
    expect(labels()).toEqual([
      t("execution.models_page_pools"),
      t("execution.models_page_connections"),
      t("execution.models_page_computers"),
      t("execution.models_page_uses"),
    ]);
    expect(shown()).toBe("pools");
    expect(segments().map((b) => b.getAttribute("aria-checked"))).toEqual(["true", "false", "false", "false"]);
    expect(document.getElementById("settings-execution-pools")).not.toBeNull();
    expect(host.querySelector('[data-settings-group="execution-pool-defaults"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="execution-pools"]')).not.toBeNull();
    // one page at a time: nothing of the others is drawn, or asked of the hub
    expect(cards()).toEqual([]);
    expect(requests.some((u) => u.endsWith("/execution/topology"))).toBe(false);
  });

  it("is as it was on a hub that announces no pools: the providers first, and no Pools page", async () => {
    hub.features = [];
    await mount(null);
    expect(labels()).toEqual([t("execution.models_page_connections"), t("execution.models_page_computers"), t("execution.models_page_uses")]);
    expect(shown()).toBe("connections");
    expect(cards()).toEqual(["providers", "channels"]);
    expect(requests.some((u) => u.endsWith("/execution/pools"))).toBe(false);
    // a link to a page it does not have opens the first one it has
    await mount("pools");
    expect(shown()).toBe("connections");
  });

  it("drops Pools when the hub announces them but answers 404 (an older manager behind it)", async () => {
    status.pools = 404;
    await mount(null);
    expect(shown()).toBe("connections");
    expect(labels()).not.toContain(t("execution.models_page_pools"));
    expect(cards()).toEqual(["providers", "channels"]);
  });

  it("has no Computers page on a hub from before the execution catalog", async () => {
    hub.features = [];
    status.catalog = 404;
    await mount("computers");
    expect(labels()).toEqual([t("execution.models_page_connections"), t("execution.models_page_uses")]);
    expect(shown()).toBe("connections");
  });
});

describe("each page", () => {
  it("keeps its sections' anchors", async () => {
    await mount("connections");
    expect(document.getElementById("settings-providers")?.querySelector('[data-card="providers"]')).not.toBeNull();
    expect(document.getElementById("settings-execution-channels")?.querySelector('[data-card="channels"]')).not.toBeNull();
    expect(document.getElementById("settings-model-config")).toBeNull();

    await mount("computers");
    expect(shown()).toBe("computers");
    expect(document.getElementById("settings-runtimes")).not.toBeNull();
    expect(document.getElementById("settings-execution-zones")?.querySelector('[data-settings-group="execution-zones"]')).not.toBeNull();
    expect(cards()).toEqual([]);

    await mount("uses", "kb");
    expect(shown()).toBe("uses");
    expect(document.getElementById("settings-model-config")?.querySelector('[data-card="model-config"]')?.getAttribute("data-open")).toBe("kb");
    expect(document.getElementById("settings-providers")).toBeNull();
  });

  it("says in one line what it is for", async () => {
    await mount("connections");
    expect(host.textContent).toContain(t("execution.models_page_connections_hint"));
    await mount("uses");
    expect(host.textContent).toContain(t("execution.models_page_uses_hint"));
    expect(host.textContent).not.toContain(t("execution.models_page_connections_hint"));
  });

  it("asks for the page a segment names, and for the providers from an empty pool list", async () => {
    pools = [];
    await mount(null);
    await act(async () => segments()[2].click());
    expect(onPage).toHaveBeenLastCalledWith("computers");
    const add = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("execution.pool_empty_connections"));
    await act(async () => add!.click());
    expect(onPage).toHaveBeenLastCalledWith("connections");
  });
});
