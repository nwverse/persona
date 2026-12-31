// Page headings across views (#51348): a top-bar page title is 15 px semibold (text-card-title), a content hero 20 px
// semibold (text-xl), and inside one view a heading is never larger than the heading above it.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const read = (path: string) => readFileSync(path, "utf8");

/** Each `<hN className="…">` in a source, as [level, classes]. */
function headings(source: string): [number, string][] {
  return [...source.matchAll(/<h([1-6])\b[^>]*?className=(?:"([^"]*)"|\{`([^`]*)`\})/g)].map(m => [Number(m[1]), m[2] ?? m[3]]);
}

/** The px size of the text utility a class list uses (the task-card ladder and Tailwind's named sizes). */
const SIZES: Record<string, number> = {
  "text-submeta": 11, "text-label": 12, "text-xs": 12, "text-meta": 13, "text-tree-row": 13, "text-body": 14, "text-sm": 14,
  "text-card-title": 15, "text-base": 16, "text-lg": 18, "text-xl": 20, "text-2xl": 24,
};
function size(classes: string): number | undefined {
  for (const token of classes.split(/\s+/)) {
    if (token in SIZES) return SIZES[token];
    const px = token.match(/^text-\[(\d+(?:\.\d+)?)px\]$/);
    if (px) return Number(px[1]);
  }
  return undefined;
}

const TOP_BAR_TITLES = [
  "src/modules/personal-todos/PersonalTodosPage.tsx", "src/views/AgentsPage.tsx", "src/views/agents/AgentsView.tsx",
  "src/views/agents/AgentArchives.tsx", "src/views/knowledge/KBList.tsx", "src/views/knowledge/KnowledgeMap.tsx",
  "src/views/SpacePage.tsx", "src/views/machines/MachineDetail.tsx", "src/views/extensions/ExtensionSlots.tsx",
  "src/views/Machines.tsx", "src/views/StartingAgent.tsx", "src/views/terminal/TerminalPage.tsx",
  "src/views/subscriptions/SubscriptionsPage.tsx", "src/views/assistant/History.tsx", "src/views/assistant/Routines.tsx",
  "src/pages/related-tasks/RelatedTasksPage.tsx", "src/views/WorkspaceBoard.tsx", "src/views/StarredMessages.tsx",
  "src/views/RequestPage.tsx", "src/views/CompareRuns.tsx", "src/views/DeletedConversation.tsx",
  "src/views/artifacts/PublishedPages.tsx", "src/modules/task-workspace/TaskWorkspaceBoard.tsx", "src/views/TodosLinkPages.tsx",
  "src/views/PersonalTodosStarting.tsx",
];

describe("page headings", () => {
  it("draws every top-bar page title at 15 px semibold", () => {
    for (const file of TOP_BAR_TITLES) {
      const h1s = headings(read(file)).filter(([level]) => level === 1);
      expect(h1s.length, file).toBeGreaterThan(0);
      for (const [, classes] of h1s) {
        expect(classes, file).toMatch(/(?:^|\s)text-card-title(?:\s|$)/);
        expect(classes, file).toMatch(/(?:^|\s)font-semibold(?:\s|$)/);
      }
    }
  });

  it("draws content heroes at 20 px semibold", () => {
    for (const file of ["src/views/knowledge/KBDetail.tsx", "src/admin/parts.tsx"]) {
      const [[, classes]] = headings(read(file)).filter(([level]) => level === 1);
      expect(classes, file).toMatch(/(?:^|\s)text-xl\s.*font-semibold/);
    }
    const sv2 = read("src/views/settings-v2/settings-v2.css");
    expect(sv2).toMatch(/\.sv2-page-title \{\s*font-size: 1\.25rem;\s*font-weight: 600;/);
    const core = read("src/views/tasks/tasks-core.css");
    for (const cls of ["display", "readonly", "input"]) {
      expect(core, cls).toMatch(new RegExp(`\\.tasks-core-title-${cls} \\{[^}]*font-size: var\\(--text-xl\\);\\s*font-weight: 600;`));
    }
  });

  it("keeps the editable task title a heading that holds its button", () => {
    const source = read("src/views/tasks/TaskDetailView.tsx");
    expect(source).not.toMatch(/<button[^>]*>\s*<h[1-6]/);
    expect(source).toMatch(/<h1 className="m-0 min-w-0 flex-1">\s*<button[\s\S]*?data-testid="task-title-display"/);
  });
});

describe("heading levels never grow downward", () => {
  // Within one view: each level's largest size is below the smallest size of the level above it.
  const VIEWS: string[][] = [
    ["src/modules/task-workspace/TaskWorkspaceBoard.tsx", "src/modules/task-workspace/TaskWorkspaceCanvas.tsx", "src/modules/task-workspace/WorkPanorama.tsx"],
    ["src/views/machines/MachineDetail.tsx"],
    ["src/views/settings/CollaborationRoles.tsx"],
    ["src/views/settings/configuration/ConfigurationForm.tsx"],
    ["src/views/settings/inbox-automation/InboxAutomationPage.tsx", "src/views/settings/inbox-automation/AuditPanel.tsx",
      "src/views/settings/inbox-automation/MasterControl.tsx", "src/views/settings/inbox-automation/panels.tsx"],
    ["src/views/machines/AlertParts.tsx", "src/views/machines/AlertLauncher.tsx", "src/views/machines/AlertHandoff.tsx"],
    ["src/views/extensions/ExtensionSlots.tsx"],
    ["src/views/settings/ModelProviders.tsx"],
  ];
  for (const files of VIEWS) {
    it(files[0], () => {
      const byLevel = new Map<number, number[]>();
      for (const file of files) {
        for (const [level, classes] of headings(read(file))) {
          const px = size(classes);
          if (px !== undefined) byLevel.set(level, [...(byLevel.get(level) ?? []), px]);
        }
      }
      const levels = [...byLevel.keys()].sort();
      expect(levels.length, files.join(", ")).toBeGreaterThan(0);
      for (let i = 1; i < levels.length; i++) {
        const above = Math.min(...byLevel.get(levels[i - 1])!), below = Math.max(...byLevel.get(levels[i])!);
        expect(below, `h${levels[i]} under h${levels[i - 1]} in ${files.join(", ")}`).toBeLessThanOrEqual(above);
      }
    });
  }

  it("keeps the canvas and panorama headings under the 15 px workspace title", () => {
    const sizes = [
      ...headings(read("src/modules/task-workspace/TaskWorkspaceCanvas.tsx")),
      ...headings(read("src/modules/task-workspace/WorkPanorama.tsx")),
    ].filter(([level]) => level === 2).map(([, classes]) => size(classes));
    expect(sizes.length).toBeGreaterThan(0);
    for (const px of sizes) expect(px).toBe(14);
  });

  it("keeps the Resources page's section headings under its 15 px title", () => {
    expect(read("src/views/machines/ResourcesSummary.css")).toMatch(/\.rs-section > h2 \{ font-size: var\(--text-body\);/);
  });

  it("puts a task section heading above its 13 px rows", () => {
    const core = read("src/views/tasks/tasks-core.css");
    for (const sel of ["section-heading", "section-title"]) {
      expect(core, sel).toMatch(new RegExp(`\\.tasks-core-${sel} \\{[^}]*font-size: var\\(--text-body\\);\\s*font-weight: 600;`));
    }
  });

  it("labels a workspace naming result no larger than its value", () => {
    const source = read("src/ui/WorkspaceNaming.tsx");
    expect(source).toContain('<p className="text-label text-ink-3">{t("workspace-naming.result_folder")}</p>');
    expect(source).toContain('<span className="text-label text-ink-3">{t("workspace-naming.result_branch")}</span>');
  });
});

describe("task and settings styles", () => {
  it("uses the card radius and lets text-bearing controls grow", () => {
    const core = read("src/views/tasks/tasks-core.css");
    expect(core).toMatch(/\.tasks-core-card \{[^}]*border-radius: var\(--radius-card\);/);
    for (const sel of [".tasks-view-switcher", ".tasks-view-switcher-btn", ".tasks-core-pr-link"]) {
      const block = core.match(new RegExp(`\\n${sel.replace(/[.-]/g, "\\$&")} \\{([^}]*)\\}`))![1];
      expect(block, sel).toMatch(/\n\s*min-height: \d+px;/);
      expect(block, sel).not.toMatch(/\n\s*height: \d+px;/);
    }
    const detail = read("src/views/tasks/task-detail.css");
    expect(detail).toMatch(/\.task-detail-repo-paste-input \{[^}]*\n\s*min-height: 30px;/);
    expect(detail).toContain('[role="tab"] { min-height: 44px;');
    const sv2 = read("src/views/settings-v2/settings-v2.css");
    expect(sv2).not.toContain("0.84375rem");
    expect(sv2).not.toMatch(/#settings-(?:providers|model-config)[^{]*>\s*h2/);
    expect(sv2).toMatch(/\.sv2-back-btn \{[^}]*\n\s*min-height: 26px;/);
  });
});
