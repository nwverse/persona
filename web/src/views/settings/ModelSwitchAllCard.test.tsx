// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("./ConfigurationManager", () => ({ ConfigurationManager: ({ children }: { children: (id: string) => unknown }) => children("assistant") }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: () => null }));
vi.mock("./SafetyApprovalsSettings", () => ({ SafetyApprovalsSettings: () => null }));
import { initI18n } from "../../i18n";
import type { ModelConfigurationBody } from "../../lib/model-config";
import { getState, reset as resetStore } from "../../lib/store";
import { ModelConfiguration } from "./ModelConfiguration";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// Each fixture is named in full, so scripts/ci/paths.py knows which two files this test reads (a path built from a
// variable would make every file under spec/fixtures an input of the web check).
const fixture = (file: string) => JSON.parse(readFileSync(file, "utf8"));
const catalogs = fixture(resolve(import.meta.dirname, "../../../../spec/fixtures/model-inheritance/catalogs.json")) as { inheritance: ModelConfigurationBody };
const switchAll = fixture(resolve(import.meta.dirname, "../../../../spec/fixtures/model-switch-all/commands.json")) as Record<string, unknown[]>;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });

describe("Switch all models on the Everyday models card (#30020)", () => {
  let host: HTMLDivElement;
  let root: Root;
  const flush = async () => { for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); }); };
  const q = <T extends Element = HTMLElement>(id: string) => host.querySelector<T & HTMLElement>(`[data-testid="${id}"]`);
  const click = async (id: string) => { await act(async () => q(id)!.click()); await flush(); };
  const pick = async (id: string, value: string) => {
    const el = q<HTMLSelectElement>(id)!;
    await act(async () => { el.value = value; el.dispatchEvent(new Event("change", { bubbles: true })); });
    await flush();
  };

  function catalog(switchAllOn: boolean): ModelConfigurationBody {
    const copy = structuredClone(catalogs.inheritance);
    copy.override_writes = true;
    copy.switch_all = switchAllOn;
    return copy;
  }

  async function render(body: ModelConfigurationBody, calls: { url: string; body?: unknown }[]) {
    const preview = structuredClone(switchAll.ModelSwitchAllResult[0]) as { dry_run: boolean; applied: boolean; undo_receipt?: string };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const sent = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url, body: sent });
      if (url.includes("/model-config/switch-sources")) return json(switchAll.ModelSwitchSources[0]);
      if (url.includes("/model-config/switch-all")) {
        return json(sent.dry_run ? { ...preview, dry_run: true, applied: false, undo_receipt: undefined } : { ...preview, dry_run: false, applied: true, undo_receipt: "receipt-1" });
      }
      if (url.includes("/model-config/overrides/restore")) return json({ restored: [] });
      if (url.includes("/model-config")) return json(body);
      return json({ error: "not found" }, 404);
    }));
    function Harness() {
      const [open, onOpen] = useState<string | null>(null);
      return <ModelConfiguration open={open} onOpen={onOpen} onProviders={() => {}} />;
    }
    await act(async () => root.render(<Harness />));
    await flush();
  }

  beforeEach(async () => {
    await initI18n("en");
    resetStore();
    Object.assign(getState(), { features: [], machines: [], sessions: {}, assistant: undefined });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    resetStore();
    await initI18n("zh-Hans");
  });

  it("is hidden when the Manager or the Hub does not offer it", async () => {
    await render(catalog(false), []);
    expect(q("model-effective-overview")).not.toBeNull();
    expect(q("switch-all-open")).toBeNull();
  });

  it("previews with the catalog revision, applies the same request and undoes with the receipt", async () => {
    const calls: { url: string; body?: unknown }[] = [];
    const body = catalog(true);
    await render(body, calls);
    await click("switch-all-open");
    expect(q("switch-all-apply")).toHaveProperty("disabled", true);
    const sources = switchAll.ModelSwitchSources[0] as { sources: { provider: string }[] };
    await pick("switch-all-source", sources.sources[0].provider);
    expect(q<HTMLInputElement>("switch-all-followDefaults")!.checked).toBe(false);
    await click("switch-all-preview");
    const previewCall = calls.find((c) => c.url.includes("/switch-all"))!;
    expect(previewCall.body).toMatchObject({ provider: sources.sources[0].provider, dry_run: true, expected_revision: body.overrides_revision, follow_defaults: false });
    expect(q("switch-all-preview-list")).not.toBeNull();
    await click("switch-all-apply");
    const applyCall = calls.filter((c) => c.url.includes("/switch-all")).at(-1)!;
    expect(applyCall.body).toMatchObject({ dry_run: false, expected_revision: body.overrides_revision });
    await click("switch-all-undo");
    const restore = calls.find((c) => c.url.includes("/overrides/restore"));
    expect(restore?.body).toEqual({ undo_receipt: "receipt-1" });
  });
});
