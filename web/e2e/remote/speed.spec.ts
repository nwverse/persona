// A list of 1000 rows: from the key going down to the focus being on the next row, 95 presses of 100 within 50 ms.
// It measures time, so it runs by itself: the other files' browsers beside it would be what it measures.
//   REMOTE_SPEED=1 npx playwright test -c e2e/remote/playwright.config.ts speed.spec.ts
import { expect, test } from "./fixtures";

test.use({ hubEnv: { MOCK_CORE_TASKS: "1", MOCK_CORE_TASKS_MANY: "1000", MOCK_PERSONAL_TODOS: "1", MOCK_LEADERS: "1" } });

test("1000 rows: 95% of presses move the focus within 50 ms", async ({ open, page }) => {
  test.skip(!process.env.REMOTE_SPEED, "run by itself with REMOTE_SPEED=1");
  test.setTimeout(180_000);
  await page.addInitScript(() => {
    const w = window as unknown as { __took: number[]; __painted: number[] };
    w.__took = [];
    w.__painted = [];
    let down = 0;
    addEventListener("keydown", (e) => { down = e.timeStamp; }, true);
    addEventListener("focusin", () => {
      if (!down) return;
      const from = down;
      down = 0;
      w.__took.push(performance.now() - from);
      requestAnimationFrame(() => setTimeout(() => w.__painted.push(performance.now() - from)));
    }, true);
  });
  const remote = await open("/tasks");
  await page.locator("main").waitFor();
  await page.waitForTimeout(3000);
  await remote.walk("down", (s) => s.h > 40 && s.role === "button", 12);
  const start = await page.evaluate(() => (window as unknown as { __took: number[] }).__took.length);
  // to the end of what is loaded, over and over: pages of rows join while it walks
  const moved = () => page.evaluate((n) => (window as unknown as { __took: number[] }).__took.length - n, start);
  let rows = 0;
  let was = 0;
  for (let i = 0; i < 60; i++) {
    for (let n = 0; n < 25; n++) await page.keyboard.press("ArrowDown");
    rows = await page.evaluate(() => [...document.querySelectorAll("main button")].filter((b) => b.getBoundingClientRect().height > 40).length);
    const now = await moved();
    if (now >= 1000) break;
    if (now < was + 25) await page.waitForTimeout(400); // at the end of what is loaded: the next page is on its way
    was = now;
  }
  for (let i = 0; i < 100; i++) await page.keyboard.press("ArrowUp");
  await page.waitForTimeout(200);
  const { took, painted } = await page.evaluate((n) => {
    const w = window as unknown as { __took: number[]; __painted: number[] };
    return { took: w.__took.slice(n), painted: w.__painted.slice(n) };
  }, start);
  const at = (all: number[], q: number) => [...all].sort((a, b) => a - b)[Math.floor(all.length * q)]!;
  console.log(`SPEED presses that moved ${took.length}, rows in the page ${rows}, focus p50 ${at(took, 0.5).toFixed(1)} ms, p95 ${at(took, 0.95).toFixed(1)} ms, max ${Math.max(...took).toFixed(1)} ms; next frame p95 ${at(painted, 0.95).toFixed(1)} ms`);
  expect(took.length).toBeGreaterThan(900);
  expect(at(took, 0.95)).toBeLessThan(50);
});
