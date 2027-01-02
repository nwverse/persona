import { join } from "node:path";
import type { Page } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_ID, openSplitPanelAgent, test } from "./fixtures/mock-hub";

// A wide Markdown table's bottom-pinned horizontal scrollbar stays aligned with the table's scrollport across
// SidePanel open/close, Sidebar collapse/expand, reading-width switches, and sidebar resize drags (#51416).

const HEAD = [
  "Component", "Verification gate", "Delivery channel", "Review window",
  "Latest status", "Documentation path", "Release owner", "Rollback strategy",
  "Telemetry signal", "Compatibility window",
];

function row(i: number) {
  return [
    `**Module ${i}**`,
    "Unit tests, typecheck and production bundle check",
    `pipeline-${i} on standard runner`,
    "Scheduled maintenance window",
    `Completed build ${2000 + i}`,
    "Colocated with package source",
    "Assigned maintainer",
    "Restore previous signed artifact",
    "Latency p95 within budget",
    "Rolling N-1 and N+1",
  ];
}

function wideTable(rows: number) {
  const line = (cells: string[]) => `| ${cells.join(" | ")} |`;
  return [line(HEAD), line(HEAD.map(() => "---")), ...Array.from({ length: rows }, (_, i) => line(row(i + 1)))].join("\n");
}

const filler = (n: number) =>
  Array(n).fill("A paragraph of synthetic placeholder text around the table so the chat scrolls past it.").join("\n\n");

function chatWithTable(rows = 45) {
  return (path: string) =>
    path === `/sessions/${MACHINE.id}/${MAIN_ID}/items`
      ? {
          items: [
            { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Show the verification matrix.", ts: AT },
            { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: `${filler(3)}\n\n${wideTable(rows)}\n\n${filler(15)}`, ts: AT },
          ],
          has_more: false,
        }
      : undefined;
}

async function scrollTableAcrossBottom(page: Page) {
  await page.evaluate(async () => {
    const frame = () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
    const chat = document.querySelector<HTMLElement>("main [data-chat-scroll]")!;
    const tbl = chat.querySelector<HTMLTableElement>(".md-table > table")!;
    const delta = tbl.getBoundingClientRect().top - chat.getBoundingClientRect().top - 80;
    chat.dispatchEvent(new WheelEvent("wheel", { deltaY: delta, bubbles: true }));
    chat.scrollTop += delta;
    await frame();
  });
}

async function readAlignment(page: Page) {
  return page.evaluate(() => {
    const chat = document.querySelector<HTMLElement>("main [data-chat-scroll]");
    const content = chat?.querySelector<HTMLElement>("[data-chat-content]");
    const tbl = chat?.querySelector<HTMLTableElement>(".md-table > table");
    const bar = chat?.querySelector<HTMLElement>("[data-table-scrollbar]");
    const line = bar?.parentElement as HTMLElement | null;
    if (!chat || !content || !tbl || !bar || !line || line.hidden) return { visible: false as const };
    const tr = tbl.getBoundingClientRect();
    const br = bar.getBoundingClientRect();
    const contentRunning = content.getAnimations().some((a) => a.playState === "running");
    const sidebarAnimating = Boolean(document.querySelector("[data-sidebar-animating]"));
    const barOwnAnims = bar.getAnimations().filter((a) => a.playState === "running").length;
    return {
      visible: true as const,
      leftDiff: Math.abs(br.left - (tr.left + tbl.clientLeft)),
      widthDiff: Math.abs(br.width - tbl.clientWidth),
      rightDiff: Math.abs(br.right - (tr.left + tbl.clientLeft + tbl.clientWidth)),
      contentRunning,
      sidebarAnimating,
      barOwnAnims,
      barTransform: bar.style.transform,
      tableLeft: tr.left + tbl.clientLeft,
      barLeft: br.left,
      barTop: br.top,
      barWidth: br.width,
      tableScrollWidth: tbl.scrollWidth,
    };
  });
}

async function expectAligned(page: Page, label: string) {
  await expect.poll(async () => {
    const m = await readAlignment(page);
    return m.visible && !m.contentRunning && !m.sidebarAnimating
      ? { leftOk: m.leftDiff <= 1, widthOk: m.widthDiff <= 1, rightOk: m.rightDiff <= 1, transformClear: m.barTransform === "" }
      : null;
  }, { message: label }).toEqual({ leftOk: true, widthOk: true, rightOk: true, transformClear: true });
}

for (const [theme, reducedMotion] of [
  ["dark", "no-preference"],
  ["light", "no-preference"],
  ["dark", "reduce"],
] as const) {
  test(`keeps pinned table scrollbar aligned across SidePanel, Sidebar, reading width, and resize (${theme}, ${reducedMotion})`, async ({ openApp }) => {
    const shots = process.env.PERSONA_TABLE_SCROLLBAR_SHOTS;
    const shot = async (name: string) => {
      if (shots) await page.screenshot({ path: join(shots, `${theme}-${reducedMotion}-${name}.png`) });
    };
    const page = await openApp({
      path: `/persona/${MAIN_ID}`,
      theme,
      viewport: { width: 1512, height: 869 },
      reducedMotion,
      apiOverride: chatWithTable(),
    });
    await page.locator("main [data-chat-scroll] .md-table > table").waitFor();
    await scrollTableAcrossBottom(page);
    await expectAligned(page, "initial");

    // 1. Open SidePanel, then close SidePanel while bar is pinned.
    await openSplitPanelAgent(page);
    await expect(page.locator("aside[data-side-panel]")).toBeVisible();
    await expectAligned(page, "after SidePanel open");

    await page.locator("aside[data-side-panel]").getByRole("button", { name: "Close panel", exact: true }).click();
    await expect(page.locator("aside[data-side-panel]")).toHaveCount(0);
    await expectAligned(page, "after SidePanel close");
    await shot("after-panel-close");

    // 2. Hover sidebar to preload WAAPI sidebar-motion, then collapse and expand.
    const collapseBtn = page.locator('button[aria-label="Collapse sidebar"]').first();
    await collapseBtn.hover();
    await page.waitForTimeout(100);
    await collapseBtn.click();
    const expandBtn = page.locator('button[aria-label="Expand sidebar"]').first();
    await expect(expandBtn).toBeVisible();
    if (reducedMotion === "no-preference") {
      // Bar must not receive an independent WAAPI follower animation from followersOf().
      const mid = await readAlignment(page);
      if (mid.visible) expect(mid.barOwnAnims).toBe(0);
    }
    await expectAligned(page, "after Sidebar collapse");
    await shot("after-sidebar-collapse");

    await expandBtn.click();
    await expect(collapseBtn).toBeVisible();
    if (reducedMotion === "no-preference") {
      const mid = await readAlignment(page);
      if (mid.visible) expect(mid.barOwnAnims).toBe(0);
    }
    await expectAligned(page, "after Sidebar expand");

    // 3. Switch reading width (focus -> wide -> default).
    for (const width of ["focus", "wide", ""]) {
      await page.evaluate((val) => {
        if (val) document.documentElement.setAttribute("data-chat-width", val);
        else document.documentElement.removeAttribute("data-chat-width");
      }, width);
      await expectAligned(page, `after data-chat-width=${width || "default"}`);
    }

    // 4. Sidebar drag width update (--sidebar-w).
    await page.evaluate(() => {
      const col = document.querySelector<HTMLElement>("[data-sidebar-column]") ?? document.getElementById("sidebar-column");
      col?.style.setProperty("--sidebar-w", "340px");
    });
    await expectAligned(page, "after sidebar width drag");
  });
}

test("stays aligned when pinned scrollbar shows mid-animation during SidePanel close", async ({ openApp }) => {
  const page = await openApp({
    path: `/persona/${MAIN_ID}`,
    theme: "dark",
    viewport: { width: 1512, height: 869 },
    reducedMotion: "no-preference",
    apiOverride: chatWithTable(),
  });
  await page.locator("main [data-chat-scroll] .md-table > table").waitFor();
  await openSplitPanelAgent(page);
  await expect(page.locator("aside[data-side-panel]")).toBeVisible();

  // Keep the table off the bottom edge first so the bar is hidden, then close SidePanel and immediately scroll
  // the table onto the bottom edge so PIN_DELAY (120ms) triggers show() during the 240ms close animation.
  await page.evaluate(async () => {
    const chat = document.querySelector<HTMLElement>("main [data-chat-scroll]")!;
    chat.scrollTop = chat.scrollHeight;
  });
  await expect.poll(async () => (await readAlignment(page)).visible).toBe(false);

  await page.locator("aside[data-side-panel]").getByRole("button", { name: "Close panel", exact: true }).click();
  await scrollTableAcrossBottom(page);
  await expect(page.locator("aside[data-side-panel]")).toHaveCount(0);
  await expectAligned(page, "after mid-animation show() during SidePanel close");
});
