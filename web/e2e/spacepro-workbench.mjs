// Run against the official Web client backed by scripts/mock/mock_hub.py (MOCK_TASKS=1 MOCK_COMPUTER=ready).
// node web/e2e/spacepro-workbench.mjs <loopback-web-origin> [screenshot-directory]
import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { chromium } from "playwright-core";

const [address, shots] = process.argv.slice(2);
const base = new URL(address);
assert(["127.0.0.1", "localhost", "[::1]"].includes(base.hostname) && base.href === base.origin + "/");
const health = await fetch(new URL("/api/v1/health", base)).then((r) => r.json());
assert.equal(health.version, "mock", "This runner needs the loopback mock hub");
if (shots) await mkdir(shots, { recursive: true });

const engine = "Mozilla/5.0 (Linux; Android 14; PicoOS 6) AppleWebKit/537.36 Chrome/138.0.0.0 Mobile Safari/537.36";
const browser = await chromium.launch({ channel: "chrome", args: ["--host-resolver-rules=MAP *.persona.localhost 127.0.0.1"] });
async function open(width, height, native, theme = "light", origin = base.origin) {
  const context = await browser.newContext({
    viewport: { width, height }, userAgent: native ? engine + " PersonaSpacePro/1" : undefined,
    reducedMotion: "reduce", colorScheme: theme, serviceWorkers: "block",
  });
  await context.addInitScript(({ theme, gateway }) => {
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
    if (!gateway) localStorage.setItem("persona.token", "mock");
  }, { theme, gateway: origin !== base.origin });
  await context.route((url) => url.origin !== origin, (r) => r.abort());
  const page = await context.newPage();
  await page.goto(origin + (native ? "/?spatial=1&demo=1" : "/"));
  await page.locator("main [data-composer-surface] textarea").waitFor();
  const markers = await page.evaluate(() => ({
    native: document.documentElement.hasAttribute("data-spacepro-host"),
    sdk: document.documentElement.classList.contains("is-spatial"),
  }));
  assert.deepEqual(markers, { native, sdk: false });
  return page;
}
async function target(locator, description) {
  const box = await locator.boundingBox();
  assert(box?.width >= 44 && box.height >= 44, `${description}: ${JSON.stringify(box)}`);
}
async function fits(page) {
  assert(await page.evaluate(() => document.documentElement.scrollWidth === innerWidth), "viewport overflow");
}
async function shot(page, name) {
  if (shots) await page.screenshot({ path: join(shots, name + ".png"), animations: "disabled" });
}

try {
  const desktop = await open(1280, 800, false);
  await desktop.locator("main [aria-label='Copy message']").first().waitFor({ state: "attached" });
  assert.equal(await desktop.locator("[data-sidebar-collapse]").evaluate((e) => e.getBoundingClientRect().width), 32);
  await shot(desktop, "ordinary-desktop");
  await desktop.context().close();

  const wide = await open(1280, 800, true);
  const left = wide.locator("[data-sidebar-column]");
  const editor = wide.locator("main [data-composer-surface] textarea");
  await target(left.locator("[data-sidebar-collapse]"), "collapse navigation");
  await target(wide.locator("main header [data-icon-button=compose]"), "new chat");
  const tasks = wide.locator("main header [data-icon-button=todo]");
  await target(tasks, "conversation tasks");
  await editor.fill("Draft in the official composer");
  assert(await wide.locator("main [data-testid=composer-send]").isEnabled());
  await editor.fill("");
  await tasks.click();
  const side = wide.locator("[data-app-shell] > aside[data-side-panel]");
  await side.getByText("Conversation tasks", { exact: true }).first().waitFor();
  await side.getByText("Loading", { exact: true }).first().waitFor({ state: "hidden" });
  const panes = await Promise.all([left, wide.locator("main"), side].map((el) => el.boundingBox()));
  assert(panes.every(Boolean) && panes[0].x < panes[1].x && panes[1].x < panes[2].x, "three workbench columns");
  await fits(wide);
  await shot(wide, "wide-with-tasks");
  await tasks.click();
  await side.waitFor({ state: "hidden" });
  await wide.locator("main [aria-label='Copy message']").first().waitFor({ state: "attached" });
  await shot(wide, "wide-conversation");
  await left.locator("[data-sidebar-collapse]").click();
  const rail = left.locator("[data-sidebar-rail]");
  await rail.waitFor();
  await target(rail.locator("[data-sidebar-collapse]"), "expand navigation");
  await wide.setViewportSize({ width: 1100, height: 420 });
  assert.equal(await rail.evaluate((e) => getComputedStyle(e).overflowY), "auto");
  await rail.locator("[data-sidebar-collapse]").click();
  await left.locator("[data-sidebar-root]").waitFor();
  await left.getByRole("button", { name: /^More$/i }).click();
  await left.locator('a[href="/settings"]').click();
  await wide.waitForURL("**/settings");
  await fits(wide);
  await wide.context().close();

  for (const [width, theme] of [[390, "dark"], [320, "light"]]) {
    const page = await open(width, 844, true, theme);
    const switcher = page.locator("main [data-shell-switch]");
    await target(switcher.locator("a").first(), "assistant home link");
    await target(switcher.locator("a").nth(1), "agents home link");
    await target(page.locator("main header [data-icon-button=compose]"), "narrow new chat");
    const openDrawer = page.locator("main [data-icon-button=sidebar]:visible").first();
    await openDrawer.click();
    const drawer = page.getByRole("dialog").filter({ has: page.locator("[data-sidebar-root]") });
    const close = drawer.getByRole("button", { name: "Close", exact: true });
    await target(close, "close navigation");
    assert(await page.locator("main").evaluate((e) => e.inert));
    await fits(page);
    await shot(page, "drawer-" + width + "-" + theme);
    await close.click();
    await drawer.waitFor({ state: "hidden" });
    await page.waitForFunction(() => document.activeElement?.getAttribute("data-icon-button") === "sidebar");
    await openDrawer.click();
    await drawer.getByRole("button", { name: /^More/i }).click();
    const machines = page.getByRole("menuitem", { name: /^Machines/i });
    await target(machines, "machines in the drawer menu");
    await machines.click();
    await page.waitForURL("**/machines");
    assert.equal(await page.locator("main").evaluate((e) => e.inert), false);
    await fits(page);
    await page.context().close();
  }
  // This same loopback mock accepts the native session marker. HTTP 204 models Android
  // consuming the main-frame navigation, so the original document must stay on screen.
  const gateway = new URL(base);
  gateway.hostname = "p-00000000000000000000000000000001.persona.localhost";
  const panel = await open(1280, 800, true, "light", gateway.origin);
  await panel.route("**/_spacepro/window?*", (route) => route.fulfill({ status: 204 }));
  const machine = "macbook", session = "a1f3c2d4-0000-4000-8000-000000000001";
  for (const [path, selector, expected] of [
    [`/s/${machine}/${session}`, "main [data-icon-button=external].sp-spatial-action", { type: "agent", machine, session }],
    [`/machines/${machine}`, 'main a[href^="/screen/"]', { type: "screen", machine }],
  ]) {
    await panel.goto(gateway.origin + path);
    const action = panel.locator(selector);
    await action.waitFor();
    const documentStart = await panel.evaluate(() => performance.timeOrigin);
    const [request] = await Promise.all([
      panel.waitForRequest((r) => new URL(r.url()).pathname === "/_spacepro/window"),
      action.click(),
    ]);
    assert.deepEqual(Object.fromEntries(new URL(request.url()).searchParams), expected);
    // The official session router may canonicalize /s/... to a workspace /t/... in this document.
    assert.equal(await panel.evaluate(() => performance.timeOrigin), documentStart);
  }
  await panel.context().close();
  console.log("PASS official desktop, split workbench, shallow rail, narrow day/night drawers, focus, draft and both native window actions");
} finally {
  await browser.close();
}
