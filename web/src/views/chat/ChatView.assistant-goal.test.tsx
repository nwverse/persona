// @vitest-environment jsdom
// Assistant conversations offer `/goal` on Claude Code and render GoalBar when `session.goal` is set.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ComposerCommand } from "../../lib/extension-prompts";
import type { Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  (g.CSS as { escape?: (s: string) => string } | undefined) ?? (g.CSS = {});
  (g.CSS as { escape?: (s: string) => string }).escape ??= (s: string) => s;
});

const captured = vi.hoisted(() => ({
  commands: undefined as ComposerCommand[] | undefined,
  transcript: {
    items: [], loading: false, error: "", hasMore: false, streaming: "",
    loadingEarlier: false, loadEarlier: async () => {}, expandFold: async () => {}, reload: vi.fn(),
  },
}));

vi.mock("./useTranscript", () => ({ useTranscript: () => captured.transcript }));
vi.mock("../shell/chat/Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("../shell/chat/Composer")>(),
  Composer: ({ commands }: { commands?: ComposerCommand[] }) => {
    captured.commands = commands;
    return null;
  },
}));

const { ChatView } = await import("../shell/chat/ChatView");
const { getState, reset, upsertSession } = await import("../../lib/store");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const until = async (ok: () => boolean) => {
  for (let i = 0; i < 200 && !ok(); i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 5)); });
  }
};

beforeEach(() => {
  localStorage.clear();
  captured.commands = undefined;
  Object.assign(getState(), {
    loaded: true,
    features: ["assistant_main_clear"],
    machines: [{ id: "hub", name: "Current computer", online: true }],
    assistant: { machine_id: "hub", main: "c1", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

function renderAssistant(session: Partial<Session>) {
  upsertSession({
    machine_id: "hub",
    session_id: "c1",
    title: "Persona",
    cwd: "/home/me/.persona/assistant",
    status: "idle",
    state: "idle",
    assistant: true,
    ...session,
  } as Session);
  act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
}

describe("assistant /goal command and GoalBar", () => {
  it("lists /goal (inserting '/goal ') and renders GoalBar in a Claude assistant conversation", async () => {
    renderAssistant({
      agent: "claude",
      goal: { objective: "All checks pass", status: "active" },
    });

    const goalCmd = captured.commands?.find((c) => c.word === "/goal");
    expect(goalCmd).toBeDefined();
    expect(goalCmd?.text).toBe("/goal ");

    await until(() => Boolean(host.querySelector('[data-goal-bar="active"]')));
    const bar = host.querySelector('[data-goal-bar="active"]');
    expect(bar?.textContent).toContain("All checks pass");
  });

  it("hides /goal in a Codex assistant conversation while still rendering GoalBar when a goal is reported", async () => {
    renderAssistant({
      agent: "codex",
      goal: { objective: "Keep tests green", status: "active" },
    });

    expect(captured.commands?.some((c) => c.word === "/goal")).toBe(false);

    await until(() => Boolean(host.querySelector('[data-goal-bar="active"]')));
    const bar = host.querySelector('[data-goal-bar="active"]');
    expect(bar?.textContent).toContain("Keep tests green");
  });
});
