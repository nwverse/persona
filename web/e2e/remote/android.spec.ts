// The system Back of an Android browser, which comes as a step back in the history and never as a key. Chromium as a
// phone stands in for it here (`page.goBack()`): this has not been tried on a device.
import { devices, type Page } from "@playwright/test";
import { AGENT, expect, test, type Remote } from "./fixtures";

const { userAgent, viewport, isMobile, hasTouch } = devices["Pixel 7"];
test.use({ userAgent, viewport, isMobile, hasTouch, deviceScaleFactor: 1 });

const interrupts = (sent: string[]) => sent.filter((s) => /interrupt/.test(s));
const box = (page: Page) => page.locator("[data-composer-input]").first();

/** What the phone's Back does. The app may answer it a moment later. */
async function systemBack(remote: Remote) {
  await remote.page.goBack();
  await remote.page.waitForTimeout(500);
  return remote.spot();
}

test("Back ends typing, then leaves the zone, then the page, one thing at a time; the draft stays and the reply runs on", async ({ open, page, sent }) => {
  const remote = await open("/agents");
  await page.waitForTimeout(1500);
  await remote.wake();
  const row = await remote.walk("down", /给天气 App/, 30);
  await remote.press("ok");
  await expect(page.locator("[data-user-bubble]").first()).toBeVisible();
  const chat = page.url();
  // from a message to the folded message box, which opens into a field
  await remote.rests((s) => s.zone === "main");
  await remote.walk("down", (s) => s.role === "div", 12);
  await remote.walk("right", /^Write a message/, 12);
  await remote.press("ok");
  await remote.rests((s) => s.role === "textarea");
  await remote.press("ok");
  await expect(box(page)).toBeFocused();
  await remote.say("half a thought");
  const inBox = await systemBack(remote);
  await expect(box(page)).not.toBeFocused();
  expect([inBox.zone, inBox.role]).toEqual(["dock", "textarea"]);
  const before = await systemBack(remote);
  expect(before.zone).toBe("main");
  expect(page.url()).toBe(chat);
  await expect(box(page)).toHaveValue("half a thought");
  for (let i = 0; i < 4 && page.url() === chat; i++) await systemBack(remote);
  await expect(page).toHaveURL(/\/agents$/);
  await remote.rests((s) => s.label === row.label);
  expect(interrupts(sent)).toEqual([]);
});

test("Back closes a menu and nothing else", async ({ open, page }) => {
  const remote = await open(AGENT(6));
  await expect(page.locator("[data-user-bubble]").first()).toBeVisible();
  await remote.wake();
  const message = await remote.walk("up", /第 \d 个提交把/);
  const at = page.url();
  await remote.press("ok");
  await remote.rests((s) => s.role === "menuitem");
  await systemBack(remote);
  await expect(page.getByRole("menu")).toBeHidden();
  expect(page.url()).toBe(at);
  const after = await remote.spot();
  expect(after.label).toBe(message.label);
});

test("with nothing to undo Back leaves the page at once", async ({ open, page }) => {
  const remote = await open("/agents");
  await page.waitForTimeout(1500);
  await remote.wake();
  await remote.walk("down", /给天气 App/, 30);
  await remote.press("ok");
  await expect(page.locator("[data-user-bubble]").first()).toBeVisible();
  await remote.rests((s) => s.zone !== "none");
  await systemBack(remote);
  await expect(page).toHaveURL(/\/agents$/);
});

test("touching the screen gives Back its usual meaning again", async ({ open, page }) => {
  const remote = await open("/agents");
  await page.waitForTimeout(1500);
  await remote.wake();
  await remote.walk("down", /给天气 App/, 30);
  await remote.press("ok");
  await expect(page.locator("[data-user-bubble]").first()).toBeVisible();
  await remote.rests((s) => s.zone !== "none");
  await remote.walk("right", (s) => s.zone === "dock", 12);
  await page.touchscreen.tap(200, 30);
  await page.waitForTimeout(500);
  await page.goBack();
  await expect(page).toHaveURL(/\/agents$/);
});
