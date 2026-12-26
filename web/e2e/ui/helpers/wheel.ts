import type { Page } from "@playwright/test";

/** Turns the wheel in small steps, as a trackpad does, and answers how far the page heard it turn: Chromium halves the
 *  steps at a device scale factor of 2. With `ctrl` it is a trackpad's pinch. */
export async function turnWheel(page: Page, dx: number, dy: number, { steps = 5, ctrl = false } = {}): Promise<{ x: number; y: number }> {
  await page.evaluate(() => {
    const heard = { x: 0, y: 0, events: 0 };
    Object.assign(window, { __wheel: heard });
    addEventListener("wheel", (e) => void ((heard.x += e.deltaX), (heard.y += e.deltaY), heard.events++), { capture: true, passive: true });
  });
  if (ctrl) await page.keyboard.down("Control");
  for (let i = 0; i < steps; i++) await page.mouse.wheel(dx / steps, dy / steps);
  if (ctrl) await page.keyboard.up("Control");
  await page.waitForFunction((n) => (window as unknown as { __wheel: { events: number } }).__wheel.events >= n, steps);
  return page.evaluate(() => (window as unknown as { __wheel: { x: number; y: number } }).__wheel);
}
