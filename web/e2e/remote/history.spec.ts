// With the switch off nothing touches the browser's history: the same walk writes the same entries, on a phone and on a
// desktop, whether the switch was never set or turned off. REMOTE_HISTORY_OUT writes what was recorded, to compare builds.
import { appendFileSync } from "node:fs";
import { devices, type Browser } from "@playwright/test";
import { AGENT, expect, test, type Hub } from "./fixtures";

async function record(browser: Browser, hub: Hub, phone: boolean, saved: string | null) {
  const { userAgent, viewport, isMobile, hasTouch } = devices["Pixel 7"];
  const context = await browser.newContext({ serviceWorkers: "block", reducedMotion: "reduce", ...(phone ? { userAgent, viewport, isMobile, hasTouch } : { viewport: { width: 1440, height: 900 } }) });
  await context.addInitScript((value) => {
    localStorage.setItem("persona.token", "mock");
    localStorage.setItem("persona.language", "en");
    if (value !== null) localStorage.setItem("persona.labs.remote_navigation", value);
    const log: string[] = ((window as unknown as { __history: string[] }).__history = []);
    const tidy = (v: unknown) => JSON.stringify(v ?? null).replace(/http:\/\/127\.0\.0\.1:\d+/g, "");
    for (const name of ["pushState", "replaceState", "go", "back", "forward"] as const) {
      const real = history[name] as (...a: unknown[]) => void;
      (history as unknown as Record<string, unknown>)[name] = function (...a: unknown[]) {
        log.push(`${name} ${a.map(tidy).join(" ")}`);
        return real.apply(history, a);
      };
    }
  }, saved);
  const page = await context.newPage();
  const loaded: string[] = [];
  page.on("request", (r) => loaded.push(new URL(r.url()).pathname));
  const log: string[] = [];
  const note = async (what: string) => {
    await page.waitForTimeout(900);
    const now = await page.evaluate(() => ({ length: history.length, state: JSON.stringify(history.state), at: location.pathname + location.search, log: (window as unknown as { __history: string[] }).__history.splice(0) }));
    log.push(`# ${what}`, ...now.log, `length ${now.length} at ${now.at} state ${now.state}`);
  };
  await page.goto(`${hub.url}${AGENT(6)}`);
  await page.locator("[data-user-bubble]").first().waitFor();
  await note("opened");
  for (const key of ["ArrowUp", "ArrowDown", "ArrowLeft", "Escape"]) await page.keyboard.press(key);
  await note("arrows and Esc");
  const folded = page.getByRole("button", { name: "Write a message" });
  if (await folded.count()) await folded.click();
  await page.locator("[data-composer-input]").first().click();
  await page.keyboard.type("words");
  await note("typed");
  await page.getByRole("button", { name: "More actions" }).first().click();
  await page.getByRole("menu").waitFor();
  await note("menu open");
  await page.keyboard.press("Escape");
  await page.getByRole("menu").waitFor({ state: "hidden" });
  await note("menu closed");
  await context.close();
  return { log, loaded };
}

for (const phone of [true, false]) {
  test(`the switch off leaves the history alone on ${phone ? "a phone" : "a desktop"}`, async ({ browser, hub }) => {
    const never = await record(browser, hub, phone, null);
    const off = await record(browser, hub, phone, "0");
    expect(off.log).toEqual(never.log);
    for (const { loaded } of [never, off]) expect(loaded.filter((p) => /remote-nav/.test(p))).toEqual([]);
    if (process.env.REMOTE_HISTORY_OUT) appendFileSync(process.env.REMOTE_HISTORY_OUT, `=== ${phone ? "phone" : "desktop"}\n${never.log.join("\n")}\n`);
  });
}

test("on a desktop the switch on adds no entry either, and the browser's Back goes a page back", async ({ open, page }) => {
  const loaded: string[] = [];
  page.on("request", (r) => loaded.push(new URL(r.url()).pathname));
  const remote = await open("/agents");
  await page.waitForTimeout(1500);
  expect(loaded.some((p) => /remote-nav-controller/.test(p)), "the code loads with the switch on, so the checks above can fail").toBe(true);
  await remote.wake();
  await remote.walk("down", /给天气 App/, 30);
  await remote.press("ok");
  await remote.rests((s) => s.zone === "dock");
  const length = await page.evaluate(() => history.length);
  await remote.press("up", 3);
  await remote.press("left");
  await remote.walk("right", (s) => s.zone === "dock", 12);
  expect(await page.evaluate(() => history.length)).toBe(length);
  await page.goBack();
  await expect(page).toHaveURL(/\/agents$/);
});
