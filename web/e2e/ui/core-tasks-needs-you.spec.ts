// Core Tasks strict-contract smoke for the Web UI E2E CI (#38889).
//
// The default Playwright specs answer /api/v1 with browser fixtures, so a switch that only exists on a real hub
// (MOCK_CORE_TASKS=1, tasks_contracts_v1) can silently regress while CI keeps exercising the legacy /todos shapes
// (#38519). This spec starts the real scripts/mock/mock_hub.py with the strict Core Tasks domain plus one shared
// needs_you decision (MOCK_CORE_TASKS_NEEDS_YOU=1, see scripts/mock/core_tasks_mock.py), serves the built web app
// from the same origin (MOCK_WEB), and asserts that one task is visible and expandable in all four surfaces:
//
//   A. the sidebar direction row's Needs-you badge and its expanded same-task row, opened via the direction
//      conversation's Direction details entry (#45605 flattened the disclosure to sub-Agents; the queued task has
//      no inline link anymore),
//   B. the main conversation bottom "Needs you" tray,
//   C. the direction conversation bottom "Needs you" tray,
//   D. the Overview "Needs you" decisions section.
//
// It is read-only: no decision option is submitted. The run stays lightweight (one browser context, one pass).
import { spawn, type ChildProcess } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test, expect } from "@playwright/test";

const specDir = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(specDir, "../../..");
const webDist = resolve(repoRoot, "web/dist");
const SMOKE_ID = "core_smoke_needs_you";
const SMOKE_TITLE = "Confirm the core tasks smoke decision";
const SMOKE_QUESTION = "Ship the core tasks smoke gate on Friday or Monday?";

interface HubHandle {
  origin: string;
  leaderId: string;
  mainId: string;
  treeNeedsYou: number;
  stop: () => void;
}

let hub: HubHandle | undefined;

function startHub(): Promise<HubHandle> {
  return new Promise((resolveHub, rejectHub) => {
    if (!existsSync(webDist)) {
      rejectHub(new Error(`missing ${webDist}; run "cd web && npm run build" before this spec`));
      return;
    }
    // Only the switches this spec names may reach its hub; an inherited MOCK_* (e.g. MOCK_LEGACY_HUB=1 in a shared
    // shell) would divert the same hub routes before the UI is exercised. Matches start() in
    // scripts/mock/test_core_tasks_needs_you_mock.py.
    const inheritedEnv = Object.fromEntries(
      Object.entries(process.env).filter(([key]) => !key.startsWith("MOCK_")),
    );
    const child: ChildProcess = spawn(
      "python3",
      ["-I", resolve(repoRoot, "scripts/mock/mock_hub.py")],
      {
        cwd: repoRoot,
        env: {
          ...inheritedEnv,
          PORT: "0",
          MOCK_CORE_TASKS: "1",
          MOCK_CORE_TASKS_NEEDS_YOU: "1",
          MOCK_LEADERS: "1",
          MOCK_PERSONAL_TODOS: "off",
          MOCK_WEB: webDist,
        },
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
    let output = "";
    let settled = false;
    let starting = false;
    const fail = (err: Error) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      child.kill("SIGKILL");
      rejectHub(err);
    };
    const timer = setTimeout(() => {
      fail(new Error(`mock hub did not become ready; output:\n${output}`));
    }, 30_000);

    const onData = (chunk: Buffer) => {
      output += chunk.toString();
      const match = output.match(/mock hub on (?:127\.0\.0\.1|0\.0\.0\.0):(\d+)/);
      if (!match || settled || starting) return;
      starting = true;
      const origin = `http://127.0.0.1:${match[1]}`;
      void (async () => {
        const deadline = Date.now() + 15_000;
        for (;;) {
          try {
            const res = await fetch(`${origin}/api/v1/health`);
            if (res.ok) break;
          } catch {
            /* still starting */
          }
          if (Date.now() > deadline) throw new Error(`mock hub health timeout; output:\n${output}`);
          await new Promise((r) => setTimeout(r, 100));
        }
        const [tree, assistant] = await Promise.all([
          fetch(`${origin}/api/v1/assistant/directions/tree`).then((r) => r.json()),
          fetch(`${origin}/api/v1/assistant`).then((r) => r.json()),
        ]);
        const direction = (tree.directions ?? []).find((d: { tasks?: Array<{ id: string }> }) =>
          (d.tasks ?? []).some((t) => t.id === SMOKE_ID));
        if (!direction) throw new Error("the smoke task is absent from the direction tree");
        settled = true;
        clearTimeout(timer);
        resolveHub({
          origin,
          leaderId: direction.id,
          mainId: assistant.main,
          treeNeedsYou: direction.counts?.needs_you ?? 0,
          stop: () => child.kill("SIGTERM"),
        });
      })().catch(fail);
    };
    child.stdout?.on("data", onData);
    child.stderr?.on("data", onData);
    child.on("exit", (code) => {
      if (!settled) {
        settled = true;
        clearTimeout(timer);
        rejectHub(new Error(`mock hub exited early (${code}); output:\n${output}`));
      }
    });
  });
}

test.beforeAll(async () => {
  hub = await startHub();
});

test.afterAll(() => {
  hub?.stop();
});

test("the strict Core Tasks needs_you decision is consistent across all four surfaces", async ({ page }) => {
  expect(hub, "mock hub started").toBeTruthy();
  const h = hub!;
  const pageErrors: string[] = [];
  page.on("pageerror", (err) => pageErrors.push(String(err)));

  // Prove the strict contract path really served the backbone (not the legacy /todos fallback). The owner_rows marker
  // only proves the mock honored the include; the client also consumes the strict path when it enriches the waiting
  // row through GET /tasks/{id} (a legacy /todos fallback never issues that request). Track this smoke task's detail
  // read as the end-to-end consumption signal.
  const ownerRowsHeaders: string[] = [];
  const smokeDetailStatuses: number[] = [];
  page.on("response", async (response) => {
    const url = response.url();
    if (url.includes("/api/v1/tasks") && !url.includes("/revision")) {
      const marker = response.headers()["x-persona-tasks-owner-rows"];
      if (marker) ownerRowsHeaders.push(marker);
    }
    if (new RegExp(`/api/v1/tasks/${SMOKE_ID}(?:\\?|$)`).test(url)) {
      smokeDetailStatuses.push(response.status());
    }
  });

  await page.addInitScript(() => {
    localStorage.setItem("persona.token", "mock");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", "light");
  });

  // ---- A: sidebar direction badge + expandable task -------------------------------------------
  await page.goto(`${h.origin}/`);
  const directionRow = page.locator(`aside [data-direction="${h.leaderId}"]`).first();
  await expect(directionRow).toBeVisible({ timeout: 20_000 });
  // The per-direction row's own badge stays visible under the default layout: #44829 hides only the Persona-chats
  // section-header aggregate (core/navigation.conversation-status-counts), not this row pill. Assert the visible
  // badge itself — toContainText alone would also match text left in a hidden placement.
  const directionBadge = directionRow.locator('[data-subtask-badge="needs_you"]').first();
  await expect(directionBadge).toBeVisible();
  // The badge is the server direction tree's needs_you count, exactly what the hub returned.
  await expect(directionBadge).toHaveText(new RegExp(`^${h.treeNeedsYou}\\s+need you$`));
  const expand = directionRow.getByRole("button", { name: /^Expand the open tasks of / }).first();
  await expand.click();
  // #45605 flattened the disclosure to the direction's sub-Agent rows; a task without a spawned Agent renders as a
  // quiet queued row (data-direction-queued-task) instead of an inline /todos link. The same task id and state remain
  // asserted there, so this surface cannot pass with the task hidden or in another state.
  const sidebarTaskRow = directionRow.locator(`[data-direction-queued-task="${SMOKE_ID}"]`).first();
  await expect(sidebarTaskRow).toBeVisible({ timeout: 20_000 });
  await expect(sidebarTaskRow).toContainText(SMOKE_TITLE);
  await expect(sidebarTaskRow.locator('[data-task-state="needs_you"]')).toBeVisible();
  // The task detail moved out of the disclosure into the direction conversation header overflow ("···"). Open that
  // entry and the same task from the direction detail list, proving the queued row is genuinely openable.
  await page.goto(`${h.origin}/persona/${h.leaderId}`);
  const headerMore = page.locator('header button[aria-label="More actions"]').first();
  await expect(headerMore).toBeVisible({ timeout: 20_000 });
  await headerMore.click();
  const directionDetailsItem = page.getByRole("menuitem", { name: /Direction details/ }).first();
  await expect(directionDetailsItem).toBeVisible();
  await directionDetailsItem.click();
  await page.waitForURL(new RegExp(`/tasks\\?direction=${h.leaderId}(?:&|$)`), { timeout: 20_000 });
  const detailList = page.locator('[data-testid="direction-detail-todos-summary"]').first();
  await expect(detailList).toBeVisible({ timeout: 20_000 });
  const detailTaskButton = detailList.getByRole("button", { name: new RegExp(SMOKE_TITLE) }).first();
  await expect(detailTaskButton).toBeVisible();
  await detailTaskButton.click();
  await page.waitForURL(new RegExp(`/tasks/${SMOKE_ID}(?:\\?|$)`), { timeout: 20_000 });
  await expect(page.getByText(SMOKE_QUESTION).first()).toBeVisible({ timeout: 20_000 });

  // Open a conversation's Needs-you tray and expand the smoke row. Wait for the bounded detail enrichment to land
  // first: the backbone replaces the narrow summary row when the /tasks/{id} detail arrives, and clicking before
  // that refresh can lose the transient open state.
  const openNeedsTray = async (conversationId: string) => {
    await page.goto(`${h.origin}/persona/${conversationId}`);
    const bar = page.locator("[data-assistant-actionbar]").first();
    await expect(bar).toBeVisible();
    const entry = bar.locator('[data-tray-entry="needs"]').first();
    await expect(entry).toBeVisible();
    await entry.click();
    const row = page.locator(`[data-needs-row="task:${SMOKE_ID}"]`).first();
    await expect(row).toBeVisible();
    await expect(row).toContainText(SMOKE_QUESTION, { timeout: 20_000 });
    await row.click();
    const open = page.locator(`[data-needs-row="task:${SMOKE_ID}"][data-needs-open]`).first();
    await expect(open).toBeVisible();
    await expect(open.getByText(SMOKE_QUESTION).first()).toBeVisible();
    return open;
  };

  // ---- B: main conversation bottom Needs you tray ---------------------------------------------
  await openNeedsTray(h.mainId);

  // ---- C: direction conversation bottom Needs you tray ----------------------------------------
  await openNeedsTray(h.leaderId);

  // ---- D: Overview Needs you decisions section -------------------------------------------------
  await page.goto(`${h.origin}/overview`);
  const overviewSection = page.locator("[data-overview-needs-you]").first();
  await expect(overviewSection).toBeVisible({ timeout: 20_000 });
  await expect(overviewSection.getByRole("heading", { name: "Needs you" })).toBeVisible();
  const overviewDecision = page.locator(`[data-overview-decision="${SMOKE_ID}"]`).first();
  await expect(overviewDecision).toBeVisible();
  await expect(overviewDecision).toContainText(SMOKE_TITLE);
  // The decision is expanded inline: its options are actionable-looking and present, but nothing is submitted.
  await expect(overviewDecision.getByRole("button", { name: /Friday/ }).first()).toBeVisible();
  await expect(overviewDecision.getByRole("button", { name: /Monday/ }).first()).toBeVisible();

  // The strict marker was observed on the /tasks backbone read, and the client actually consumed the strict detail
  // projection for this task (the legacy /todos fallback would have issued /todos/{id}, not /tasks/{id}); no page errors.
  expect(ownerRowsHeaders.length, "strict owner_rows marker response").toBeGreaterThan(0);
  expect(smokeDetailStatuses, "strict /tasks/{id} enrichment for the smoke task").toContain(200);
  expect(pageErrors, "unexpected page errors").toEqual([]);
});
