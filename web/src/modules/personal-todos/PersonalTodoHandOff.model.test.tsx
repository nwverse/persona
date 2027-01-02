// @vitest-environment jsdom
// A to-do handed to a new chat starts it on what was picked for it (#40534), and on the default when untouched.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { MenuItem } from "../../ui/atoms";
import type { NewAgentModelProps } from "../../views/NewAgentModel";

const mocks = vi.hoisted(() => ({ start: vi.fn(), menu: [] as MenuItem[], model: undefined as NewAgentModelProps | undefined }));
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
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  Menu: ({ items }: { items: MenuItem[] }) => { mocks.menu = items; return null; },
}));
vi.mock("../../views/NewAgentModel", async (original) => ({
  ...(await original<typeof import("../../views/NewAgentModel")>()),
  NewAgentModel: (props: NewAgentModelProps) => { mocks.model = props; return <div data-testid="model" />; },
}));

import { addCatalogs, initI18n } from "../../i18n";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import { personalTodoHandOffs, resetPersonalTodoHandoffsForTests } from "./handoff";
import { personalTodos } from "./module";
import { PersonalTodoHandOffBar } from "./PersonalTodoHandOff";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const todo = { id: "pt-1", title: "Book dentist", notes: "", created_at: "2026-12-01T08:00:00Z", updated_at: "2026-12-01T08:00:00Z" };
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  if (personalTodos.locales) addCatalogs(personalTodos.locales);
  await initI18n("en");
  resetManagerChoice();
  setRosterDefault("assistant");
  resetPersonalTodoHandoffsForTests();
  mocks.model = undefined;
  mocks.start.mockReset().mockResolvedValue({ session: { machine_id: "desk", session_id: "fresh", title: "Dentist" } });
  Object.assign(getState(), { assistant: { machine_id: "desk", conversations: [] }, machines: [{ id: "desk", name: "Desk", online: true }, { id: "studio", name: "Studio", online: true }], sessions: {} });
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
    if (String(input).includes("/launchers?")) return json({ launchers: [{ name: "cx", agent: "codex" }], default: { provider: "cx" }, tiers: [{ name: "review", launcher: "cx", model: "test-codex", effort: "high" }] });
    return json({}, 404);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root.render(<PersonalTodoHandOffBar item={todo} manager="assistant" onItemUpdated={() => {}} />));
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetPersonalTodoHandoffsForTests();
  Object.assign(getState(), { assistant: null, machines: [], sessions: {} });
  vi.unstubAllGlobals();
  resetManagerChoice();
});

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

it("offers the model and computer for New chat alone and starts the chat on what was picked", async () => {
  expect(host.querySelector("[data-testid=model]")).toBeNull();
  await target("new");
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
