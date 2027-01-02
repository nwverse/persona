// The eight everyday things, each done from a fresh page with up, down, left, right, confirm and back only.
import { AGENT, appears, expect, test } from "./fixtures";

const answers = (sent: string[]) => sent.filter((s) => /\/interactions\//.test(s));

test("1. from the first page into the sidebar and on to a conversation", async ({ open, page }) => {
  const remote = await open("/");
  await expect(page.locator("[data-composer-input]").first()).toBeVisible();
  await remote.wake();
  await remote.press("left");
  expect((await remote.spot()).zone).toBe("sidebar");
  await remote.walk("up", /^Search/, 40);
  const row = await remote.walk("down", (s) => s.role === "a" && /dinner|Recent|周五/.test(s.label));
  await remote.press("ok");
  await expect(page).toHaveURL(/\/persona\//);
  // the conversation opens with the ring on its message box, and Back returns to the row that opened it
  const box = await remote.rests((s) => s.zone === "dock");
  expect(box.role).toMatch(/textarea|div/);
  const again = await remote.press("back");
  expect(again.zone).toBe("sidebar");
  expect(again.label).toBe(row.label);
});

test("2. up a long conversation message by message, and back to its end", async ({ open, page }) => {
  const remote = await open(AGENT(6));
  await expect(page.locator("[data-user-bubble]").first()).toBeVisible();
  await remote.wake();
  const passed: string[] = [];
  for (let i = 0; i < 40 && passed.length < 14; i++) {
    const s = await remote.press("up");
    if (/第 \d 个提交/.test(s.label) && s.label !== passed.at(-1)) passed.push(s.label);
  }
  // question and answer in turn, none skipped, newest first
  const order = passed.map((p) => Number(p.match(/第 (\d) 个/)![1]));
  expect(order).toEqual([8, 8, 7, 7, 6, 6, 5, 5, 4, 4, 3, 3, 2, 2]);
  const chat = page.locator("[data-chat-scroll]");
  const left = () => chat.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop);
  expect(await left()).toBeGreaterThan(200);
  await remote.press("right"); // to the message box
  await remote.walk("up", /Back to latest|bottom|latest/i, 5);
  await remote.press("ok");
  await expect.poll(left).toBeLessThan(4);
});

test("3. a message's menu: open it, choose an item", async ({ open, page }) => {
  const remote = await open(AGENT(6));
  await expect(page.locator("[data-user-bubble]").first()).toBeVisible();
  await remote.wake();
  const message = await remote.walk("up", /第 7 个提交把/);
  await remote.press("ok");
  await expect(page.getByRole("menu")).toBeVisible();
  await remote.rests((s) => s.role === "menuitem");
  const quote = await remote.walk("down", /^Quote/);
  expect(quote.zone).toBe("over");
  await remote.press("ok");
  await expect(page.getByRole("menu")).toBeHidden();
  await expect(page.locator("[data-chat-dock]")).toContainText("第 7 个提交");
  expect((await remote.spot()).label).toBe(message.label);
});

test("4. a choice answered, a permission approved and another denied", async ({ open, page, hub, sent }) => {
  const remote = await open(AGENT(2));
  await expect(page.locator('[data-card="ix_tests"]')).toBeVisible();
  await remote.wake();
  await remote.walk("up", /Swift Testing/);
  await page.waitForTimeout(900);
  await remote.press("ok");
  await expect.poll(() => answers(sent).filter((s) => s.includes("ix_tests/") || /ix_tests\b/.test(s)).length).toBe(1);
  expect(answers(sent)[0]).toContain("Swift Testing");

  // the second card of the same conversation: approve
  await appears(page.locator('[data-card="ix_tests_build"]').getByRole("button", { name: "Allow", exact: true }));
  await remote.rests((s) => s.zone === "dock");
  await remote.walk("up", /^Deny/, 4);
  const allow = await remote.walk("right", /^Allow$/, 3);
  expect(allow.ring).toBe("on");
  await page.waitForTimeout(900);
  await remote.press("ok");
  await expect.poll(() => answers(sent).filter((s) => s.includes("ix_tests_build")).length).toBe(1);
  expect(answers(sent).find((s) => s.includes("ix_tests_build"))).toMatch(/"allow":true/);
  expect(((await hub.mock("/mock/resolved")) as { resolved: unknown[] }).resolved).toHaveLength(2);
});

test("4b. a permission denied", async ({ open, page, sent }) => {
  const remote = await open(AGENT(2));
  await expect(page.locator('[data-card="ix_tests"]')).toBeVisible();
  await remote.wake();
  await remote.walk("up", /Swift Testing/);
  await page.waitForTimeout(900);
  await remote.press("ok");
  await appears(page.locator('[data-card="ix_tests_build"]').getByRole("button", { name: "Deny" }));
  await remote.walk("up", /^Deny/, 6);
  await page.waitForTimeout(900);
  await remote.press("ok");
  await expect.poll(() => answers(sent).filter((s) => s.includes("ix_tests_build")).length).toBe(1);
  expect(answers(sent).find((s) => s.includes("ix_tests_build"))).toMatch(/"allow":false/);
});

test("5. into the message box, type, leave, and the draft is still there", async ({ open, page, sent }) => {
  const remote = await open(AGENT(6));
  const box = page.locator("[data-composer-input]").first();
  await expect(box).toBeVisible();
  expect((await remote.wake()).role).toBe("textarea");
  await expect(box).not.toBeFocused(); // marked is not typing: no caret, no soft keyboard
  await remote.press("ok");
  await expect(box).toBeFocused();
  await remote.say("Draft from the sofa");
  // confirm ends the typing, it does not send
  await remote.press("ok");
  await expect(box).not.toBeFocused();
  await expect(box).toHaveValue("Draft from the sofa");
  await remote.press("ok");
  await remote.say(", part two");
  await remote.press("back");
  await expect(box).not.toBeFocused();
  await remote.press("left");
  expect((await remote.spot()).zone).toBe("sidebar");
  await expect(box).toHaveValue("Draft from the sofa, part two");
  expect(sent.filter((s) => /\/(messages|send|input)/.test(s) || /"type":"(send|input)"/.test(s))).toEqual([]);
});

test("6. into Settings, one switch, and back", async ({ open, page }) => {
  const remote = await open("/personal-todos");
  await expect(page.getByText("Call Mum")).toBeVisible();
  await remote.wake();
  await remote.press("left");
  await remote.walk("up", /Search/, 30);
  await remote.press("down");
  await remote.press("ok");
  await remote.rests((s) => s.zone === "over");
  await remote.walk("down", /^Settings/, 30);
  await remote.press("ok");
  await expect(page).toHaveURL(/\/settings/);
  await remote.rests((s) => s.zone === "main");
  await remote.press("left"); // from the page to the list of categories
  await remote.walk("down", /^Labs/, 40);
  await remote.press("ok");
  await expect(page).toHaveURL(/\/settings.*labs/);
  await remote.press("right");
  const toggle = await remote.walk("down", (s) => s.role === "switch" && /phone/i.test(s.label), 60);
  const control = page.getByRole("switch", { name: toggle.label });
  await expect(control).toHaveAttribute("aria-checked", "false");
  await remote.press("ok");
  await expect(control).toHaveAttribute("aria-checked", "true");
  for (let i = 0; i < 6 && page.url().includes("/settings"); i++) {
    await remote.press("back");
    await page.waitForTimeout(300);
  }
  await expect(page).toHaveURL(/\/personal-todos/);
});

test("7. a dialog opened and closed: the ring is back on the button that opened it", async ({ open, page }) => {
  const remote = await open("/personal-todos");
  await expect(page.getByText("Call Mum")).toBeVisible();
  await remote.wake();
  await remote.press("left");
  const opener = await remote.walk("up", /^Search/, 30);
  await remote.press("ok");
  await expect(page.getByRole("dialog")).toBeVisible();
  await remote.rests((s) => s.zone === "over");
  await remote.press("down", 2);
  expect((await remote.spot()).zone).toBe("over"); // nothing behind the dialog can be reached
  await remote.press("back");
  await expect(page.getByRole("dialog")).toBeHidden();
  const after = await remote.rests((s) => s.zone === "sidebar");
  expect([after.label, after.x, after.y]).toEqual([opener.label, opener.x, opener.y]);
});

test("8. a to-do opened from the list, and back on the row it was opened from", async ({ open, page }) => {
  const remote = await open("/tasks");
  await expect(page.getByText("Export the invoice data").first()).toBeVisible();
  await remote.wake();
  const row = await remote.walk("down", /^Export the invoice data/);
  await remote.press("ok");
  await expect(page).toHaveURL(/\/tasks\/./);
  await remote.press("right");
  await remote.press("down", 3);
  for (let i = 0; i < 4 && (await remote.spot()).label !== row.label; i++) await remote.press("back");
  const back = await remote.spot();
  expect([back.label.slice(0, 23), back.x, back.y]).toEqual([row.label.slice(0, 23), row.x, row.y]);
  await remote.press("back");
  await expect(page).toHaveURL(/\/tasks$/);
  await remote.rests(/^Export the invoice data/);
});
