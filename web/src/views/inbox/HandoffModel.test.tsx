// @vitest-environment jsdom
// What a hand-off's new chat starts on (#40534): offered only for New chat, on a hub that takes it, once Interface layout
// shows it; sent with the hand-off when picked, and absent from it when untouched.
import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NewAgentModelProps } from "../NewAgentModel";
import type { PublicPlacements } from "../../lib/ui-placements-client";

const ui = vi.hoisted(() => ({ placements: undefined as PublicPlacements | undefined, model: undefined as NewAgentModelProps | undefined }));
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => ui.placements,
}));
vi.mock("../../lib/store", async (original) => ({ ...(await original<typeof import("../../lib/store")>()), refreshAssistant: vi.fn(async () => {}) }));
vi.mock("../../lib/router", () => ({ routeAt: () => null, navigate: vi.fn() }));
vi.mock("../NewAgentModel", async (original) => ({
  ...(await original<typeof import("../NewAgentModel")>()),
  NewAgentModel: (props: NewAgentModelProps) => {
    ui.model = props;
    return <div data-testid="model" />;
  },
}));

import { initI18n } from "../../i18n";
import { resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import { HANDOFF_MODEL_FEATURE, handOffs, rememberInboxHandOff } from "./handoff-send";
import { HandOffDialog } from "./InboxDialogs";
import { InboxHandOffBar } from "./InboxHandOff";
import { INBOX_DETAIL_TOOLBAR_REGION, INBOX_HANDOFF_MODEL } from "./inbox-detail-toolbar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item: InboxItem = {
  id: "mail:1", manager: "assistant", source: "mail", kind: "mail", account: "work", account_name: "Work", title: "Dates", preview: "Which day?",
  count: 1, version: "v1", mutes: [{ tag: "chat", value: "example", name: "Example" }],
  handoff: { presets: [{ id: "background", title: "Look into it", ask: "Look into the dates" }], targets: [], conversations: [], more: 0, more_conversations: 0 },
};
const queueURL = "/api/v1/inbox/mail:1/handoff/queue";
const core = { name: "core", launcher: "claude", model: "opus", effort: "high" };

let host: HTMLDivElement;
let root: Root;
let queued: Record<string, unknown>[];
let started: Record<string, unknown>[];
let launcherReads: string[];
let oldHub: boolean;

function shown(): PublicPlacements {
  const entries = (visibility: "hidden" | "pinned") => [{ id: uIPlacementID(INBOX_HANDOFF_MODEL), visibility, binding: { hosts: ["web"] } }];
  const region_id = uIPlacementRegionID(INBOX_DETAIL_TOOLBAR_REGION);
  const baseline = [{ scope: uIPlacementScope("global"), region_id, entries: entries("hidden") }];
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "hub-1", manager_id: uIPlacementManagerID("default") },
      revision: uIPlacementRevision("rev-1"), baseline,
      overrides: (["web:regular", "web:compact"] as const).map((scope) => ({ scope: uIPlacementScope(scope), region_id, entries: entries("pinned") })),
    },
    recommendation: { digest: "d1", baseline },
  };
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetManagerChoice();
  resetInboxForTests();
  setRosterDefault("assistant");
  queued = [];
  started = [];
  launcherReads = [];
  oldHub = false;
  ui.placements = shown();
  ui.model = undefined;
  Object.assign(getState(), {
    features: [HANDOFF_MODEL_FEATURE], sessions: {}, assistant: { machine_id: "desk", conversations: [] },
    machines: [{ id: "desk", name: "Desk", online: true }, { id: "studio", name: "Studio", online: true }, { id: "other", name: "Other", online: true, manager: "team-two" }],
  });
  const session = { machine_id: "desk", session_id: "fresh", title: "Dates", assistant: true };
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const url = new URL(String(input), "http://hub");
    const body = init?.body ? JSON.parse(String(init.body)) as Record<string, unknown> : {};
    const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
    if (url.pathname === queueURL) {
      if (oldHub) return new Response(null, { status: 404 });
      queued.push(body);
      return json({ operation_id: body.client_id, state: "done", session });
    }
    if (url.pathname === "/api/v1/assistant/conversations") {
      started.push(body);
      return json({ session });
    }
    if (url.pathname.endsWith("/launchers")) {
      launcherReads.push(url.pathname + url.search);
      return json({ launchers: [{ name: "claude", agent: "claude" }, { name: "persona_ext_0123456789abcdef0123456789abcdef", source: "external" }], default: { provider: "claude", model: "sonnet" }, tiers: [core] });
    }
    if (url.pathname.startsWith("/api/v1/model-config/purposes/")) return json({}, 404);
    if (url.pathname.endsWith("/models")) return json({ agent: "claude", models: [{ id: "sonnet" }, { id: "opus" }] });
    return json(item);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  handOffs.reset();
  Object.assign(getState(), { features: [], machines: [], sessions: {}, assistant: null });
  vi.unstubAllGlobals();
  resetManagerChoice();
});

const settle = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await new Promise((done) => setTimeout(done, 0)); });
};
const bar = async () => {
  await act(async () => root.render(<InboxHandOffBar key={Math.random()} item={item} page={item} handOff field={createRef<HTMLTextAreaElement>()} />));
  await settle();
};
const picker = () => document.querySelector("[data-testid=model]");
const computer = () => document.querySelector<HTMLSelectElement>("[data-testid=handoff-computer]");
const choose = (id: string) => act(() => {
  const el = computer()!;
  el.value = id;
  el.dispatchEvent(new Event("change", { bubbles: true }));
});
/** The chip's hand-off, without waiting out its Undo window. */
const handOff = async () => {
  await act(async () => document.querySelector<HTMLButtonElement>('[data-handoff-chip="background"]')!.click());
  await act(async () => handOffs.dismiss(handOffs.snapshot().at(-1)!.id));
  await settle();
};

describe("a hand-off's new chat", () => {
  it("offers the picker only for New chat, on a hub that takes it, where Interface layout shows it", async () => {
    await bar(); // Main chat
    expect(picker()).toBeNull();
    rememberInboxHandOff(item, "new");
    await bar();
    expect(picker()).not.toBeNull();
    expect(computer()?.dataset.uiPlacement).toBe(INBOX_HANDOFF_MODEL);
    expect(launcherReads).toEqual(["/api/v1/machines/desk/launchers?purpose=assistant&presets=1"]);
    // the launchers a new chat can't run on stay out
    expect(ui.model?.launchers.map((l) => l.name)).toEqual(["claude"]);

    ui.placements = undefined;
    await bar();
    expect(picker()).toBeNull();
    ui.placements = shown();
    getState().features = [];
    await bar();
    expect(picker()).toBeNull();
    expect(launcherReads).toHaveLength(1);
  });

  it("sends nothing about the model when untouched, and after following the default again", async () => {
    rememberInboxHandOff(item, "new");
    await bar();
    await handOff();
    act(() => ui.model!.onChoice({ launcher: "claude", model: "opus", effort: "" }));
    act(() => ui.model!.onFollow());
    await handOff();
    expect(queued).toHaveLength(2);
    for (const body of queued) expect(Object.keys(body).sort()).toEqual(["client_id", "text", "version"]);
  });

  it("sends the preset, the model picked by hand, and an effort set over the default", async () => {
    rememberInboxHandOff(item, "new");
    await bar();
    act(() => ui.model!.onPreset("core"));
    await handOff();
    expect(queued[0]).toMatchObject({ tier: "core", launcher: "claude", model: "opus", effort: "high" });
    act(() => ui.model!.onChoice({ launcher: "claude", model: "sonnet", effort: "low" }));
    await handOff();
    expect(queued[1]).toMatchObject({ launcher: "claude", model: "sonnet", effort: "low" });
    expect(queued[1]).not.toHaveProperty("tier");
    act(() => ui.model!.onFollow());
    act(() => ui.model!.onChoice({ launcher: "", model: "", effort: "max" }));
    await handOff();
    expect(queued[2]).toMatchObject({ launcher: "claude", effort: "max" });
    act(() => ui.model!.onChoice({ launcher: "", runtime: "codex", channel: "relay", model: "test", effort: "" }));
    await handOff();
    expect(queued[3]).toMatchObject({ runtime: "codex", channel: "relay", model: "test" });
    expect(queued[3]).not.toHaveProperty("launcher");
  });

  it("starts on the chosen computer and drops a model picked for another one", async () => {
    rememberInboxHandOff(item, "new");
    await bar();
    expect([...computer()!.options].map((o) => o.value)).toEqual(["desk", "studio"]);
    act(() => ui.model!.onPreset("core"));
    choose("studio");
    await settle();
    expect(ui.model?.mid).toBe("studio");
    await handOff();
    expect(queued[0].machine_id).toBe("studio");
    expect(queued[0]).not.toHaveProperty("launcher");
    act(() => ui.model!.onFollow());
    await handOff();
    expect(queued[1].machine_id).toBe("studio");
    choose("desk");
    await handOff();
    expect(queued[2]).not.toHaveProperty("machine_id");
  });

  it("keeps the pick out of a hand-off to another destination and in the older hub's start", async () => {
    oldHub = true;
    rememberInboxHandOff(item, "new");
    await bar();
    act(() => ui.model!.onPreset("core"));
    await handOff();
    expect(started).toHaveLength(1);
    expect(started[0]).toMatchObject({ launcher: "claude", model: "opus", effort: "high" });
    expect(started[0]).not.toHaveProperty("tier");
  });

  it("offers the same in Hand to AI and sends what was picked there", async () => {
    await act(async () => root.render(<HandOffDialog item={item} page={item} onClose={() => {}} />));
    await settle();
    expect(picker()).toBeNull();
    const fresh = [...document.querySelectorAll<HTMLButtonElement>("[role=radio]")].find((b) => /new/i.test(b.textContent ?? ""))!;
    act(() => fresh.click());
    await settle();
    act(() => ui.model!.onPreset("core"));
    await act(async () => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Send")!.click());
    await settle();
    expect(queued[0]).toMatchObject({ tier: "core", launcher: "claude", model: "opus", effort: "high" });
  });
});
