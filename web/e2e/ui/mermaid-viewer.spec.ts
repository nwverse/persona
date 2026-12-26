import type { Page } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_ID, test, type OpenAppFn } from "./fixtures/mock-hub";
import { turnWheel } from "./helpers/wheel";

// #42282: in the enlarged diagram a scroll moves it and a pinch (Ctrl + wheel in Chromium) zooms it, as in macOS Preview; a
// tall one opens at a readable size from its top instead of as one thin strip.
const STEPS = Array.from({ length: 24 }, (_, i) => `Step ${i + 1} of the plan`);
const code = ["flowchart TD", ...STEPS.map((step, i) => `  N${i}[${step}]`), ...STEPS.slice(1).map((_, i) => `  N${i} --> N${i + 1}`)].join("\n");
const reply = `${"A line above the diagram.\n\n".repeat(30)}\`\`\`mermaid\n${code}\n\`\`\`\n`;

async function openDiagram(openApp: OpenAppFn) {
  const items = [
    { id: "u1", seq: 1, role: "user", kind: "text", text: "What is the plan?", ts: AT },
    { id: "a1", seq: 2, role: "assistant", kind: "text", text: reply, ts: AT },
  ];
  const page = await openApp({
    path: `/persona/${MAIN_ID}`,
    apiOverride: (path) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { items, has_more: false } : undefined,
  });
  const inline = page.locator("[data-mermaid-diagram]");
  await expect(inline.locator("svg .node")).toHaveCount(STEPS.length);
  await inline.hover();
  await page.getByRole("button", { name: "Enlarge", exact: true }).click();
  const stage = page.locator("[data-mermaid-stage]");
  await expect(stage).toBeVisible();
  return { page, stage, drawing: stage.locator("svg").first() };
}

/** Where every scroller and the page itself stand. */
const behind = (page: Page) => page.evaluate(() => ({
  scale: visualViewport?.scale,
  width: innerWidth,
  tops: [document.scrollingElement!, ...document.querySelectorAll("#root *")].map((el) => el.scrollTop).filter(Boolean),
}));

test("a tall diagram opens at a readable size from its top, moves with a scroll and zooms with a pinch", async ({ openApp }) => {
  const { page, stage, drawing } = await openDiagram(openApp);
  const room = (await stage.boundingBox())!;
  const box = async () => (await drawing.boundingBox())!;
  const opened = await box();
  const text = await drawing.locator(".nodeLabel").first().evaluate((el) => el.getBoundingClientRect().height);
  expect(text, "its text is at least 12 px").toBeGreaterThan(14);
  expect(Math.round(opened.y - room.y)).toBe(16);
  expect(opened.height).toBeGreaterThan(room.height);
  const still = await behind(page);

  // two fingers up: the drawing follows them, at the same size
  const at = { x: room.x + room.width / 2 + 40, y: room.y + room.height / 2 };
  await page.mouse.move(at.x, at.y);
  const turned = await turnWheel(page, 0, 160);
  await expect.poll(async () => (await box()).y).toBeCloseTo(opened.y - turned.y, 0);
  expect((await box()).width).toBeCloseTo(opened.width);

  // to its end and no farther
  await turnWheel(page, 0, 20_000);
  await expect.poll(async () => Math.round((await box()).y + opened.height)).toBe(Math.round(room.y + room.height - 16));

  // a pinch: bigger, with what was under the pointer still there
  const before = await box();
  const pinched = await turnWheel(page, 0, -80, { ctrl: true });
  await expect.poll(async () => (await box()).width / before.width).toBeCloseTo(Math.exp(-pinched.y / 100), 2);
  const after = await box();
  expect((at.x - after.x) / after.width).toBeCloseTo((at.x - before.x) / before.width, 2);
  expect((at.y - after.y) / after.height).toBeCloseTo((at.y - before.y) / before.height, 2);

  expect(await behind(page), "the page behind neither scrolled nor zoomed").toEqual(still);
  // Fit to view still shows the whole of it
  await page.getByRole("button", { name: "Fit to view", exact: true }).click();
  await expect.poll(async () => Math.round((await box()).height)).toBe(Math.round(room.height - 32));
});
