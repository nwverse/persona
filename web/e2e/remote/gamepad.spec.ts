// A game controller, played by made-up readings of navigator.getGamepads(): no controller was at hand. The rules for
// each button are in src/lib/remote-nav-gamepad.test.ts; here it goes through the page, with the same protection as keys.
import type { Page } from "@playwright/test";
import { AGENT, appears, expect, test, type Hub, type Remote } from "./fixtures";

const BUTTON = { up: 12, down: 13, left: 14, right: 15, ok: 0, back: 1 } as const;

const resolves = (sent: string[]) => sent.filter((s) => /\/resolve\b/.test(s));

class Pad {
  constructor(readonly page: Page, readonly remote: Remote) {}
  async set(down: readonly number[], axes = [0, 0]) {
    await this.page.evaluate(([d, a]) => (window as unknown as { __pad: (d: readonly number[], a: readonly number[]) => void }).__pad(d, a), [down, axes] as const);
    // two readings, so the page has seen it
    await this.page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => requestAnimationFrame(r)))));
  }
  async press(key: keyof typeof BUTTON) {
    await this.set([BUTTON[key]]);
    await this.set([]);
    return this.remote.spot();
  }
  async walk(key: keyof typeof BUTTON, to: RegExp, most = 20) {
    let s = await this.remote.spot();
    for (let i = 0; i < most && !to.test(s.label); i++) s = await this.press(key);
    expect(s.label).toMatch(to);
    return s;
  }
}

async function connect(page: Page, remote: Remote) {
  await page.evaluate(() => {
    const w = window as unknown as { __pads: unknown[]; __pad: (d: readonly number[], a: readonly number[]) => void };
    w.__pad = (down, axes) => { w.__pads = [{ index: 0, id: "made up", connected: true, mapping: "standard", axes, buttons: Array.from({ length: 17 }, (_, i) => ({ pressed: down.includes(i), touched: false, value: 0 })) }]; };
    w.__pad([], [0, 0]);
    dispatchEvent(new Event("gamepadconnected"));
  });
  const pad = new Pad(page, remote);
  await pad.set([]);
  return pad;
}

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    const w = window as unknown as { __pads: unknown[]; __reads: number };
    w.__pads = [];
    w.__reads = 0;
    Object.defineProperty(navigator, "getGamepads", { value: () => { w.__reads++; return w.__pads; } });
  });
});

test("reads nothing until a controller is there, and nothing once it is gone", async ({ open, page }) => {
  const remote = await open("/personal-todos");
  const reads = () => page.evaluate(() => (window as unknown as { __reads: number }).__reads);
  const idle = async () => {
    const before = await reads();
    await page.waitForTimeout(600);
    return (await reads()) - before;
  };
  expect(await idle()).toBe(0);
  await connect(page, remote);
  expect(await idle()).toBeGreaterThan(5);
  await page.evaluate(() => {
    (window as unknown as { __pads: unknown[] }).__pads = [];
    dispatchEvent(new Event("gamepaddisconnected"));
  });
  expect(await idle()).toBe(0);
});

test("walks a list with the D-pad and the stick, opens and goes back, and a held direction keeps moving", async ({ open, page }) => {
  const remote = await open("/tasks");
  await expect(page.getByText("Export the invoice data").first()).toBeVisible();
  const pad = await connect(page, remote);
  await pad.press("down");
  const row = await pad.walk("down", /^Export the invoice data/);
  await pad.press("ok");
  await expect(page).toHaveURL(/\/tasks\/./);
  await pad.press("back");
  for (let i = 0; i < 3 && (await remote.spot()).label !== row.label; i++) await pad.press("back");
  expect((await remote.spot()).label).toBe(row.label);
  await pad.set([], [0, -1]);
  await page.waitForTimeout(900); // one step, then repeats
  await pad.set([]);
  const up = await remote.spot();
  expect(up.y).toBeLessThan(row.y - 2 * row.h + 20);
});

test("a press that comes as a key and from the controller counts once", async ({ open, page }) => {
  const remote = await open("/settings/labs");
  await expect(page.getByRole("switch").first()).toBeVisible();
  const pad = await connect(page, remote);
  await pad.press("down");
  const at = await remote.walk("down", (s) => s.role === "switch" && /phone/i.test(s.label), 60);
  const toggle = page.getByRole("switch", { name: at.label });
  await page.keyboard.down("Enter");
  await pad.set([0]);
  await page.keyboard.up("Enter");
  await pad.set([]);
  await expect(toggle).toHaveAttribute("aria-checked", "true");
  await page.waitForTimeout(300);
  await expect(toggle).toHaveAttribute("aria-checked", "true");
  // held, it stays one press too
  await pad.set([0]);
  await page.waitForTimeout(1200);
  await pad.set([]);
  await expect(toggle).toHaveAttribute("aria-checked", "false");
});

test("a permission card that has just appeared is not answered by the controller, and a moment later it is", async ({ open, page, hub, sent }) => {
  const showNext = (h: Hub) => h.mock("/mock/card-churn?id=ix_tests&how=withdraw");
  const remote = await open(AGENT(2));
  await expect(page.locator('[data-card="ix_tests"]')).toBeVisible();
  const pad = await connect(page, remote);
  await pad.press("down");
  await showNext(hub);
  await appears(page.locator('[data-card="ix_tests_build"]').getByRole("button", { name: "Allow", exact: true }));
  for (const key of ["up", "right", "right", "ok"] as const) {
    await pad.set([BUTTON[key]]);
    await pad.set([]);
  }
  expect((await remote.spot()).label).toBe("Allow");
  expect(resolves(sent)).toEqual([]);
  await page.waitForTimeout(900);
  await pad.press("ok");
  await expect.poll(() => resolves(sent).length).toBe(1);
});

test("the controller sends and deletes only from the button itself", async ({ open, page, sent }) => {
  const remote = await open(AGENT(6));
  await expect(page.locator("[data-composer-input]").first()).toBeVisible();
  await page.waitForTimeout(500);
  const pad = await connect(page, remote);
  expect((await pad.press("down")).role).toBe("textarea");
  await pad.press("ok");
  await remote.say("from the controller");
  const wrote = () => sent.filter((s) => s.includes("from the controller") && !/draft/i.test(s));
  await page.waitForTimeout(200); // two presses, not one bouncing
  await pad.press("ok"); // ends the typing
  await page.waitForTimeout(200);
  expect(wrote()).toEqual([]);
  await pad.press("down");
  await pad.walk("right", /^Send/, 12);
  await page.waitForTimeout(900);
  await pad.press("ok");
  await expect.poll(() => wrote().length).toBe(1);

  await page.goto(page.url().replace(/\/[st]\/.*/, "/personal-todos"));
  await expect(page.getByText("Call Mum")).toBeVisible();
  await page.locator("[data-remote-ring]").waitFor({ state: "attached" });
  const again = await connect(page, remote);
  await again.press("down");
  await remote.walk("down", (s) => /Call Mum/.test(s.label), 40);
  await remote.walk("right", /more|actions|options/i, 6);
  await again.press("ok");
  await remote.rests((s) => s.zone === "over");
  await again.walk("down", /^Delete/);
  await page.waitForTimeout(900);
  await again.press("ok");
  await page.waitForTimeout(300);
  expect(sent.filter((s) => s.startsWith("DELETE"))).toEqual([]);
});
