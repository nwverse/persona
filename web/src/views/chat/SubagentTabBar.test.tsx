// @vitest-environment jsdom
// Opt-in Labs (#33014): top subagent switcher bar renders Main + up to 3 subagents + overflow menu,
// stays hidden when a session has no subagents, and unifies embedded (AGY/Claude) and folded child rows.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { buildTaskIndex } from "../../lib/tasks";
import type { Interaction, Machine, Session } from "../../lib/types";
import type { OverviewSubagentItem } from "./overview-subagents";
import { SubagentTabBar } from "./SubagentTabBar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const machines: Machine[] = [
  { id: "m1", name: "Workstation", online: true },
  { id: "m2", name: "Build box", online: true },
];
const emptyTasks = buildTaskIndex([]);

const parent: Session = {
  machine_id: "m1",
  session_id: "agy-w1-p2",
  title: "Parent Antigravity session",
  cwd: "/code/app",
  agent: "agy",
  status: "working",
  state: "working",
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("SubagentTabBar", () => {
  it("renders nothing when a session has no subagents", () => {
    act(() => {
      root.render(
        <SubagentTabBar
          session={parent}
          children={[]}
          items={[]}
          tasks={emptyTasks}
          allSessions={[parent]}
          interactions={[]}
          machines={machines}
          onSelectMain={() => {}}
          onSelectSubagent={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-subagent-tab-bar]")).toBeNull();
  });

  it("orders active subagents first, caps visible tabs at 3, promotes active overflow items, and dispatches selection", () => {
    const sub1 = "11111111-1111-4111-8111-111111111111";
    const sub2 = "22222222-2222-4222-8222-222222222222";
    const sub3 = "33333333-3333-4333-8333-333333333333";
    const sub4 = "44444444-4444-4444-8444-444444444444";
    const sessionWithSubs: Session = {
      ...parent,
      subagents: [
        { id: sub1, session_id: `agy-w1-p2@${sub1}`, description: "Research", running: true, started_at: "2026-12-15T10:01:00Z" },
        { id: sub2, session_id: `agy-w1-p2@${sub2}`, description: "Tests", running: false, started_at: "2026-12-15T10:00:00Z", updated_at: "2026-12-15T10:02:00Z" },
        { id: sub3, session_id: `agy-w1-p2@${sub3}`, description: "Reviewer", running: true, started_at: "2026-12-15T10:03:00Z" },
        { id: sub4, session_id: `agy-w1-p2@${sub4}`, description: "Older docs", running: false, started_at: "2026-12-15T09:50:00Z", updated_at: "2026-12-15T09:55:00Z" },
      ],
    };
    const remoteChild: Session = {
      machine_id: "m2",
      session_id: "child-codex",
      title: "Linux runner",
      cwd: "/code/app",
      agent: "codex",
      status: "working",
      state: "working",
      folded_under: parent.session_id,
      folded_under_machine_id: parent.machine_id,
      started_at: "2026-12-15T10:02:00Z",
    };
    const interactions: Interaction[] = [
      {
        id: "ix-1",
        machine_id: "m1",
        session_id: `agy-w1-p2@${sub1}`,
        agent_id: sub1,
        kind: "permission",
        created_at: "2026-12-15T10:04:00Z",
      },
    ];
    const onSelectMain = vi.fn();
    const selected: OverviewSubagentItem[] = [];

    act(() => {
      root.render(
        <SubagentTabBar
          session={sessionWithSubs}
          children={[remoteChild]}
          items={[]}
          tasks={emptyTasks}
          allSessions={[sessionWithSubs, remoteChild]}
          interactions={interactions}
          machines={machines}
          onSelectMain={onSelectMain}
          onSelectSubagent={(it) => selected.push(it)}
        />,
      );
    });

    const tabs = [...host.querySelectorAll<HTMLButtonElement>("[data-subagent-tab]")];
    // Main + 3 visible subagents (needs_you sub1 first, then newest running sub3, then remoteChild)
    expect(tabs.map((el) => el.getAttribute("data-subagent-tab"))).toEqual(["main", sub1, sub3, "child-codex"]);
    expect(tabs[0].getAttribute("aria-pressed")).toBe("true");
    expect(tabs[1].getAttribute("data-subagent-status")).toBe("needs_you");

    const overflowBtn = host.querySelector<HTMLButtonElement>("[data-subagent-overflow]")!;
    expect(overflowBtn.textContent).toContain("+2");

    act(() => tabs[1].click());
    expect(selected).toHaveLength(1);
    expect(selected[0].sid).toBe(`agy-w1-p2@${sub1}`);

    // Open overflow menu and click an overflow item
    act(() => overflowBtn.click());
    const menuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
    expect(menuItems.map((el) => el.textContent)).toEqual(
      expect.arrayContaining([expect.stringContaining("Tests"), expect.stringContaining("Older docs")]),
    );
    act(() => menuItems[menuItems.length - 1].click());
    expect(selected[selected.length - 1].sid).toBe(`agy-w1-p2@${sub4}`);

    // Re-render with overflow sub4 active -> promoted into 3rd visible tab slot, Main no longer pressed
    act(() => {
      root.render(
        <SubagentTabBar
          session={sessionWithSubs}
          children={[remoteChild]}
          items={[]}
          tasks={emptyTasks}
          allSessions={[sessionWithSubs, remoteChild]}
          interactions={interactions}
          machines={machines}
          activeSubagent={{ mid: "m1", sid: `agy-w1-p2@${sub4}` }}
          onSelectMain={onSelectMain}
          onSelectSubagent={(it) => selected.push(it)}
        />,
      );
    });

    const promotedTabs = [...host.querySelectorAll<HTMLButtonElement>("[data-subagent-tab]")];
    expect(promotedTabs.map((el) => el.getAttribute("data-subagent-tab"))).toEqual(["main", sub1, sub3, sub4]);
    expect(promotedTabs[0].getAttribute("aria-pressed")).toBe("false");
    expect(promotedTabs[3].getAttribute("aria-pressed")).toBe("true");

    act(() => promotedTabs[0].click());
    expect(onSelectMain).toHaveBeenCalledTimes(1);
  });
});
