// @vitest-environment jsdom
// A Personal to-do handed to a new chat hides the model and computer picker by default until its opt-in placement
// (`module/personal-todos/handoff-model`) is enabled, and then starts the chat on what was picked (#40534).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { MenuItem } from "../../ui/atoms";
import type { NewAgentModelProps } from "../../views/NewAgentModel";

const mocks = vi.hoisted(() => ({
  start: vi.fn(),
  menu: [] as MenuItem[],
  model: undefined as NewAgentModelProps | undefined,
  placements: undefined as PublicPlacements | undefined,
}));
vi.mock("./api", async (original) => ({
  ...(await original<typeof import("./api")>()),
  getPersonalTodoHandoffOffers: vi.fn(async () => null),
  recordPersonalTodoHandoff: vi.fn(async () => ({ item: undefined })),
}));
vi.mock("../../lib/assistant-start", () => ({ startConversation: (...args: unknown[]) => mocks.start(...args) }));
vi.mock("../../lib/outbox-ask", async (original) => ({
  ...(await original<typeof import("../../lib/outbox-ask")>()), adoptConversation: vi.fn(), noteSent: vi.fn(),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()), refreshAssistant: vi.fn(async () => {}),
}));
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => mocks.placements,
}));
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  Menu: ({ items }: { items: MenuItem[] }) => { mocks.menu = items; return null; },
}));
vi.mock("../../views/NewAgentModel", async (original) => ({
  ...(await original<typeof import("../../views/NewAgentModel")>()),
  NewAgentModel: (props: NewAgentModelProps) => { mocks.model = props; return <div data-testid="model" />; },
}));

import { addCatalogs, initI18n } from "../../i18n";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetModelListsForTests } from "../../lib/session-models";
import { getState } from "../../lib/store";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import { PERSONAL_TODO_HANDOFF_MODEL, PERSONAL_TODO_HANDOFF_MODEL_REGION } from "../../views/todos/personal-todo-handoff-model-placements";
import { personalTodoHandOffs, resetPersonalTodoHandoffsForTests } from "./handoff";
import { personalTodos } from "./module";
import { PersonalTodoHandOffBar } from "./PersonalTodoHandOff";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const todo = { id: "pt-1", title: "Book dentist", notes: "", created_at: "2026-12-01T08:00:00Z", updated_at: "2026-12-01T08:00:00Z" };
let host: HTMLDivElement;
let root: Root;
let requests: { url: string; manager: string | null }[];

function placement(visibility: "hidden" | "pinned"): PublicPlacements {
  const entries = (vis: "hidden" | "pinned") => [{ id: uIPlacementID(PERSONAL_TODO_HANDOFF_MODEL), visibility: vis, binding: { hosts: ["web"] as "web"[] } }];
  const region_id = uIPlacementRegionID(PERSONAL_TODO_HANDOFF_MODEL_REGION);
  const baseline = [{ scope: uIPlacementScope("global"), region_id, entries: entries("hidden") }];
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "hub-1", manager_id: uIPlacementManagerID("default") },
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides: (["web:regular", "web:compact"] as const).map((scope) => ({
        scope: uIPlacementScope(scope),
        region_id,
        entries: entries(visibility),
      })),
    },
    recommendation: { digest: "d1", baseline },
  };
}

beforeEach(async () => {
  if (personalTodos.locales) addCatalogs(personalTodos.locales);
  await initI18n("en");
  resetManagerChoice();
  setRosterDefault("assistant");
  resetModelListsForTests();
  resetPersonalTodoHandoffsForTests();
  mocks.model = undefined;
  mocks.placements = undefined;
  requests = [];
  mocks.start.mockReset().mockResolvedValue({ session: { machine_id: "desk", session_id: "fresh", title: "Dentist" } });
  Object.assign(getState(), {
    assistant: { machine_id: "desk", conversations: [] },
    machines: [
      { id: "desk", name: "Desk", online: true },
      { id: "studio", name: "Studio", online: true },
      { id: "other", name: "Other", online: true, manager: "team-two" },
    ],
    sessions: {},
  });
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
    const headers = new Headers(init?.headers);
    requests.push({ url: String(input), manager: headers.get(MANAGER_HEADER) });
    if (String(input).includes("/launchers?")) return json({ launchers: [{ name: "cx", agent: "codex" }], default: { provider: "cx" }, tiers: [{ name: "review", launcher: "cx", model: "test-codex", effort: "high" }] });
    if (String(input).includes("/models")) return json({ agent: "codex", models: [{ id: "test-codex", name: "Test Codex", default: true }] });
    return json({}, 404);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetModelListsForTests();
  resetPersonalTodoHandoffsForTests();
  Object.assign(getState(), { assistant: null, machines: [], sessions: {} });
  vi.unstubAllGlobals();
  resetManagerChoice();
});

const renderBar = async (manager = "assistant") => {
  await act(async () => root.render(<PersonalTodoHandOffBar item={todo} manager={manager} onItemUpdated={() => {}} />));
};
const settle = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((done) => setTimeout(done, 0)); });
};
const target = async (key: string) => {
  act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-target"]')!.click());
  act(() => mocks.menu.find((row) => row.key === key)!.onSelect());
  await settle();
};
const handOff = async () => {
  await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-chip-handle"]')!.click());
  await act(async () => personalTodoHandOffs.dismiss(personalTodoHandOffs.snapshot().at(-1)!.id));
  await settle();
};

it("hides the model and computer picker by default when placements are absent or hidden", async () => {
  await renderBar();
  await target("new");
  expect(host.querySelector('[data-testid="personal-todo-handoff-model"]')).toBeNull();
  expect(host.querySelector("[data-testid=model]")).toBeNull();
  expect(requests.some((r) => r.url.includes("/launchers?"))).toBe(false);

  await handOff();
  expect(mocks.start.mock.calls[0][0]).toEqual({ prompt: expect.stringContaining("Book dentist") });

  mocks.placements = placement("hidden");
  await renderBar();
  await settle();
  expect(host.querySelector('[data-testid="personal-todo-handoff-model"]')).toBeNull();
});

it("offers the model and computer for New chat once opt-in placement is enabled and starts on what was picked", async () => {
  mocks.placements = placement("pinned");
  await renderBar();
  expect(host.querySelector("[data-testid=model]")).toBeNull();
  await target("new");
  const wrapper = host.querySelector('[data-testid="personal-todo-handoff-model"]')!;
  expect(wrapper).not.toBeNull();
  expect(wrapper.getAttribute("data-ui-placement")).toBe(PERSONAL_TODO_HANDOFF_MODEL);
  expect(host.querySelector("[data-testid=model]")).not.toBeNull();

  await handOff();
  expect(mocks.start.mock.calls[0][0]).toEqual({ prompt: expect.stringContaining("Book dentist") });

  const computer = host.querySelector<HTMLSelectElement>('[data-testid="personal-todo-handoff-computer"]')!;
  act(() => {
    computer.value = "studio";
    computer.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await settle();
  act(() => mocks.model!.onPreset("review"));
  await handOff();
  // a conversation start has no preset field: the preset's own launcher, model and effort go
  expect(mocks.start.mock.calls[1][0]).toEqual({ prompt: expect.any(String), launcher: "cx", model: "test-codex", effort: "high", machine_id: "studio" });

  await target("main");
  expect(host.querySelector("[data-testid=model]")).toBeNull();
});

it("scopes launcher and model reads to a non-default Personal to-do manager", async () => {
  mocks.placements = placement("pinned");
  await renderBar("team-two");
  await target("new");
  expect(mocks.model?.manager).toBe("team-two");
  expect(requests.some((r) => r.url.includes("/machines/other/launchers?") && r.manager === "team-two")).toBe(true);
  expect(requests.some((r) => r.url.includes("/machines/other/launchers/cx/models") && r.manager === "team-two")).toBe(true);
});
