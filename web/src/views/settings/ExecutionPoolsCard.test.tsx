// @vitest-environment jsdom
// Settings › Models › Execution Pools: renders lazily inherited legacy pools + 3 default slots,
// saves default slots and custom pools with revision checking, resolves pool targets, and hides cleanly on 404.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { ExecutionPoolCatalogView } from "../../lib/execution-pools";
import { ExecutionPoolsCard } from "./ExecutionPoolsCard";

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("../execution/hooks", () => ({
  useExecutionCatalog: () => ({
    catalog: {
      runtimes: [{ runtime: "claude" }, { runtime: "codex" }],
      channels: [{ name: "gw", display_name: "Team Gateway", kind: "managed", runtimes: ["claude", "codex"] }],
      machines: [{ machine: "m1", online: true, known: true, runtimes: ["claude", "codex"], channels: ["gw", "native:claude"] }],
      aliases: [],
    },
    loading: false,
    error: "",
  }),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Call = { url: string; method: string; body?: Record<string, unknown> };
let calls: Call[];
let poolsStatus: number;
let view: ExecutionPoolCatalogView;
let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  toast.mockClear();
  calls = [];
  poolsStatus = 200;
  view = {
    revision: 3,
    default_slots: { chat: "claude-local", agent: "core" },
    pools: [
      {
        id: "claude-local",
        name: "Claude Local",
        kind: "node",
        member_mode: "auto_matching",
        spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" },
        source: "explicit",
        materialized: true,
        ready_machines: ["m1"],
        active_tasks: 0,
        available_slots: -1,
      },
      {
        id: "core",
        name: "Core Tier",
        kind: "node",
        member_mode: "auto_matching",
        spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
        source: "legacy_tier",
        legacy_ref: "tier:core",
        materialized: false,
        ready_machines: ["m1"],
        active_tasks: 0,
        available_slots: -1,
      },
    ],
    rollbacks: [{ revision: 2, at: "2026-11-28T00:00:00Z", action: "save", pool: "claude-local", ids: ["claude-local"] }],
  };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const call: Call = { url, method: init?.method ?? "GET", body: init?.body ? JSON.parse(String(init.body)) : undefined };
    calls.push(call);
    if (call.method === "GET" && url.endsWith("/execution/pools")) {
      return poolsStatus === 200 ? json(view) : json({ error: "not found" }, poolsStatus);
    }
    if (call.method === "GET" && url.endsWith("/execution/topology")) {
      return json({ revision: 1, zones: [{ id: "corp-lan", name: "Corp LAN", machines: ["m1"] }], project_routes: [] });
    }
    if (call.method === "POST" && url.endsWith("/execution/pools/resolve")) {
      return json({
        pool_id: "claude-local",
        kind: "node",
        machine: "m1",
        candidate: 0,
        of: 1,
        spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" },
        reason: "first",
        verdict: { spec: { runtime: "claude", model: "claude-sonnet-4-6" }, level: "allowed", recommended: true },
        active_tasks: 0,
      });
    }
    return json({ ok: true, revision: 4, default_slots: call.body });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("ExecutionPoolsCard", () => {
  it("hides cleanly on older hubs returning 404", async () => {
    poolsStatus = 404;
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    expect(host.textContent).toBe("");
  });

  it("renders pools, updates default slots, and tests routing", async () => {
    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();
    expect(host.textContent).toContain("Claude Local");
    expect(host.textContent).toContain("Core Tier");
    expect(host.textContent).toContain(t("execution.pool_source_legacy"));

    const chatSelect = host.querySelector(`select[aria-label="${t("execution.pool_slot_chat")}"]`) as HTMLSelectElement;
    expect(chatSelect).toBeTruthy();
    await act(async () => {
      chatSelect.value = "core";
      chatSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    const slotCall = calls.find((c) => c.method === "PUT" && c.url.endsWith("/execution/pools/slots"));
    expect(slotCall?.body?.chat).toBe("core");

    const testBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes(t("execution.pool_test_resolve")));
    expect(testBtn).toBeTruthy();
    await act(async () => { testBtn!.click(); });
    await flush();
    expect(host.textContent).toContain("m1");
  });

  it("preserves candidate speed and permission_mode when editing and saving a pool", async () => {
    view.pools = [
      {
        id: "core",
        name: "Core Tier",
        kind: "node",
        member_mode: "auto_matching",
        spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
        speed: "fast",
        permission_mode: "acceptEdits",
        candidates: [
          {
            spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" },
            speed: "fast",
            permission_mode: "acceptEdits",
          },
          {
            spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
            launcher: "gw-claude",
            speed: "standard",
            permission_mode: "plan",
          },
        ],
        source: "legacy_tier",
        legacy_ref: "tier:core",
        materialized: false,
        ready_machines: ["m1"],
        active_tasks: 0,
        available_slots: -1,
      },
    ];

    await act(async () => { root.render(<ExecutionPoolsCard />); });
    await flush();

    const nameInput = host.querySelector('input[placeholder="Coding Pool"]') as HTMLInputElement;
    expect(nameInput).toBeTruthy();
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(nameInput, "Core Tier Custom");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const saveBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === t("execution.pool_save"));
    expect(saveBtn).toBeTruthy();
    expect((saveBtn as HTMLButtonElement).disabled).toBe(false);
    await act(async () => { saveBtn!.click(); });
    await flush();

    const putCall = calls.find((c) => c.method === "PUT" && c.url.endsWith("/execution/pools/core"));
    expect(putCall).toBeTruthy();
    expect(putCall?.body?.candidates).toEqual([
      {
        spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" },
        speed: "fast",
        permission_mode: "acceptEdits",
      },
      {
        spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-4-6" },
        launcher: "gw-claude",
        speed: "standard",
        permission_mode: "plan",
      },
    ]);
  });
});
