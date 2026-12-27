// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterAll, afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import type { GlanceWho, TaskGlance } from "../../lib/task-glance";
import { TaskGlanceBand, TaskGlanceCard } from "./TaskGlance";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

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

afterAll(async () => {
  await initI18n("zh-Hans");
});

function makeGlance(who: GlanceWho, state: TaskGlance["state"] = "prerequisite"): TaskGlance {
  return {
    state,
    status: { tone: "idle", icon: "clock", text: "Waiting" },
    who,
  };
}

describe("TaskGlanceCard planned execution summary (#42252)", () => {
  it.each([
    ["zh-Hans", "将由 @dev · Codex · GPT-5.4 (Medium) 来做", "原计划由 @dev · Codex · GPT-5.4 (Medium) 来做"],
    ["en", "Will be done by @dev · Codex · GPT-5.4 (Medium)", "Was to be done by @dev · Codex · GPT-5.4 (Medium)"],
    ["ja", "@dev · Codex · GPT-5.4 (Medium) が担当予定", "@dev · Codex · GPT-5.4 (Medium) が担当する予定でした"],
  ])("renders role, runtime, model, and effort in %s", async (lang, expectedWill, expectedWas) => {
    await initI18n(lang);
    const fullWho: GlanceWho = {
      role: "@dev",
      runtime: "Codex",
      model: "GPT-5.4",
      effort: "Medium",
      machine: "Mac Studio",
      folder: "persona",
      more: 0,
      planned: "will",
    };

    act(() => {
      root.render(<TaskGlanceCard glance={makeGlance(fullWho)} />);
    });
    const whoEl = host.querySelector('[data-testid="task-glance-who"] p');
    expect(whoEl?.textContent).toBe(expectedWill);
    expect(whoEl?.getAttribute("title")).toBe(expectedWill);
    expect(whoEl?.className).toContain("[overflow-wrap:anywhere]");

    act(() => {
      root.render(<TaskGlanceCard glance={makeGlance({ ...fullWho, planned: "was" }, "start_failed")} />);
    });
    expect(host.querySelector('[data-testid="task-glance-who"] p')?.textContent).toBe(expectedWas);
  });

  it("falls back cleanly for older hubs with only a runtime and omits missing parts", async () => {
    await initI18n("en");
    const legacyWho: GlanceWho = {
      runtime: "Codex",
      machine: "Mac Studio",
      more: 0,
      planned: "will",
    };
    act(() => {
      root.render(<TaskGlanceCard glance={makeGlance(legacyWho, "not_started")} />);
    });
    expect(host.querySelector('[data-testid="task-glance-who"] p')?.textContent).toBe("Will be done by Codex");

    const noEffortWho: GlanceWho = {
      role: "@fast",
      runtime: "Codex",
      model: "GPT-5.4",
      more: 0,
      planned: "will",
    };
    act(() => {
      root.render(<TaskGlanceCard glance={makeGlance(noEffortWho, "queued")} />);
    });
    expect(host.querySelector('[data-testid="task-glance-who"] p')?.textContent).toBe("Will be done by @fast · Codex · GPT-5.4");
  });

  it("renders the same formatted summary in TaskGlanceBand", async () => {
    await initI18n("en");
    const fullWho: GlanceWho = {
      role: "@dev",
      runtime: "Codex",
      model: "GPT-5.4",
      effort: "Medium",
      machine: "Mac Studio",
      more: 0,
      planned: "will",
    };
    act(() => {
      root.render(<TaskGlanceBand glance={makeGlance(fullWho)} />);
    });
    const bandSummary = host.querySelector('[data-testid="task-glance-band"] p.truncate.text-label');
    expect(bandSummary?.textContent).toBe("@dev · Codex · GPT-5.4 (Medium) · Mac Studio");
  });
});
