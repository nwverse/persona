// What a remote must never do by accident: answer a card that has just appeared, press twice while held, send, stop a
// reply or lose a draft. And what it must not change for a keyboard and a mouse.
import type { Page } from "@playwright/test";
import { AGENT, appears, expect, test, type Hub } from "./fixtures";

const resolves = (sent: string[]) => sent.filter((s) => /\/resolve\b/.test(s));
const interrupts = (sent: string[]) => sent.filter((s) => /interrupt/.test(s));

test("holding confirm counts once", async ({ open, page }) => {
  const remote = await open("/settings/labs");
  await expect(page.getByRole("switch").first()).toBeVisible();
  await remote.wake();
  const at = await remote.walk("down", (s) => s.role === "switch" && /phone/i.test(s.label), 60);
  const toggle = page.getByRole("switch", { name: at.label });
  const flips = await toggle.evaluateHandle((el) => {
    const seen: string[] = [];
    new MutationObserver(() => seen.push(el.getAttribute("aria-checked")!)).observe(el, { attributeFilter: ["aria-checked"] });
    return seen;
  });
  await remote.hold("ok", 31); // odd: an even number of presses in all, back where it began if each one counted
  await expect(toggle).toHaveAttribute("aria-checked", "true");
  expect(await flips.jsonValue()).toEqual(["true"]);
});

test("a remote that sends a held confirm as quick pairs counts once too", async ({ open, page }) => {
  const remote = await open("/settings/labs");
  await expect(page.getByRole("switch").first()).toBeVisible();
  await remote.wake();
  const at = await remote.walk("down", (s) => s.role === "switch" && /phone/i.test(s.label), 60);
  await Promise.all(Array.from({ length: 8 }, () => page.keyboard.press("Enter")));
  await expect(page.getByRole("switch", { name: at.label })).toHaveAttribute("aria-checked", "true");
});

// The hub withdraws the question, and the permission card waiting behind it takes its place in the dock.
const nextCard = (page: Page) => page.locator('[data-card="ix_tests_build"]').getByRole("button", { name: "Allow", exact: true });
const showNext = (hub: Hub) => hub.mock("/mock/card-churn?id=ix_tests&how=withdraw");

test("a permission card that appears leaves the ring where it was, and a confirm then does not answer it", async ({ open, page, hub, sent }) => {
  const remote = await open(AGENT(2));
  await expect(page.locator('[data-card="ix_tests"]')).toBeVisible();
  await remote.wake();
  const before = await remote.walk("up", (s) => s.zone === "main" && s.role === "div", 12);
  await showNext(hub);
  await expect(nextCard(page)).toBeVisible();
  const after = await remote.spot();
  expect([after.label, after.role]).toEqual([before.label, before.role]);
  await remote.press("ok");
  expect(resolves(sent)).toEqual([]);
});

test("a permission card that replaces the card under the ring is not answered by the presses meant for that one", async ({ open, page, hub, sent }) => {
  const remote = await open(AGENT(2));
  await expect(page.locator('[data-card="ix_tests"]')).toBeVisible();
  await remote.wake();
  await remote.walk("up", /Swift Testing/, 8);
  await page.waitForTimeout(900);
  await showNext(hub);
  await expect(nextCard(page)).toBeVisible();
  for (let i = 0; i < 4; i++) await remote.press("ok");
  expect(resolves(sent)).toEqual([]);
});

test("a permission card reached and confirmed the moment it appears is not answered; a moment later it is", async ({ open, page, hub, sent }) => {
  const remote = await open(AGENT(2));
  await expect(page.locator('[data-card="ix_tests"]')).toBeVisible();
  await remote.wake();
  await showNext(hub);
  await appears(nextCard(page));
  // straight to it, as fast as the keys go
  for (const key of ["ArrowUp", "ArrowRight", "ArrowRight", "Enter"]) await page.keyboard.press(key);
  expect((await remote.spot()).label).toBe("Allow");
  expect(resolves(sent)).toEqual([]);
  await page.waitForTimeout(900);
  await remote.press("ok");
  await expect.poll(() => resolves(sent).length).toBe(1);
  expect(resolves(sent)[0]).toMatch(/ix_tests_build.*"allow":true/);
});

test("send needs the ring on Send", async ({ open, page, sent }) => {
  const remote = await open(AGENT(6));
  const box = page.locator("[data-composer-input]").first();
  await expect(box).toBeVisible();
  expect((await remote.wake()).role).toBe("textarea");
  await remote.press("ok");
  await remote.say("Please check the retry test");
  for (let i = 0; i < 5; i++) await remote.press("ok");
  if (await box.evaluate((el) => el === document.activeElement)) await remote.press("back");
  const wrote = () => sent.filter((s) => s.includes("Please check the retry test") && !/draft/i.test(s));
  expect(wrote()).toEqual([]);
  await expect(box).toHaveValue("Please check the retry test");
  await remote.press("down");
  await remote.walk("right", /^Send/, 12);
  await page.waitForTimeout(900);
  await remote.press("ok");
  await expect.poll(() => wrote().length).toBe(1);
  await expect(box).toHaveValue("");
});

test("Back never stops a running reply and never loses a draft", async ({ open, page, sent }) => {
  const remote = await open(AGENT(1));
  const box = page.locator("[data-composer-input]").first();
  await expect(box).toBeVisible();
  await expect(page.getByRole("button", { name: /^(Stop|Interrupt)/ }).first()).toBeVisible();
  expect((await remote.wake()).role).toBe("textarea");
  await remote.press("ok");
  await remote.say("half a thought");
  await remote.press("back", 1); // out of the field
  await remote.press("back", 1); // nowhere to go back to on this page
  await remote.press("up", 3);
  await remote.press("ok"); // a menu, or a step opened
  await remote.press("back", 3);
  await remote.press("left");
  await remote.press("back", 4);
  await remote.hold("back", 12);
  await page.waitForTimeout(300);
  expect(interrupts(sent)).toEqual([]);
  await page.reload();
  await expect(page.locator("[data-composer-input]").first()).toHaveValue("half a thought");
});

test.describe("with the switch off", () => {
  test.use({ lab: false });
  test("Esc still stops the reply and there is no ring: the check above can fail", async ({ open, page, sent }) => {
    await open(AGENT(1));
    await expect(page.locator("[data-composer-input]").first()).toBeVisible();
    await expect(page.getByRole("button", { name: /^(Stop|Interrupt)/ }).first()).toBeVisible();
    await page.keyboard.press("Escape");
    await expect.poll(() => interrupts(sent).length).toBeGreaterThan(0);
    await page.keyboard.press("ArrowUp");
    expect(await page.locator("[data-remote-ring]").count()).toBe(0);
  });
});

test("deleting asks first, and the question does not start on Delete", async ({ open, page, sent }) => {
  const remote = await open("/personal-todos");
  await expect(page.getByText("Call Mum")).toBeVisible();
  await remote.wake();
  await remote.walk("down", (s) => /Call Mum/.test(s.label), 40);
  await remote.walk("right", /more|actions|options/i, 6);
  await remote.press("ok");
  await remote.rests((s) => s.zone === "over");
  await remote.walk("down", /^Delete/, 20);
  await page.waitForTimeout(900);
  await remote.press("ok");
  await remote.press("ok");
  await page.waitForTimeout(300);
  expect(sent.filter((s) => s.startsWith("DELETE"))).toEqual([]);
  await expect(page.getByText("Call Mum").first()).toBeVisible();
});

test("a keyboard typing in a field it clicked keeps every key; the ring is gone while the mouse is used", async ({ open, page, sent }) => {
  const remote = await open(AGENT(6));
  const box = page.locator("[data-composer-input]").first();
  await expect(box).toBeVisible();
  await remote.wake();
  await remote.press("up");
  expect((await remote.spot()).ring).toBe("on");
  // The one place this suite uses a mouse: to show that the mode steps aside for it.
  await box.click();
  await expect(page.locator("[data-remote-ring]")).toBeHidden();
  await page.keyboard.type("typed by hand");
  await page.keyboard.press("ArrowLeft");
  await page.keyboard.press("Backspace");
  await expect(box).toHaveValue("typed by had");
  await page.keyboard.press("Enter");
  await expect.poll(() => sent.filter((s) => s.includes("typed by had") && !/draft/i.test(s)).length).toBeGreaterThan(0);
});
