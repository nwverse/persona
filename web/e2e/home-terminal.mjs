// Acceptance for the Terminal page (/shell, #24421; docs/web/web.md "Terminal"): a shell on your computer in its home
// space (My terminals), back where you left it, against the Python mock hub (scripts/mock/home_terminal_mock.py).
//
//   MOCK_TERMINAL_STREAM=1 MOCK_TERMINAL_CONTROL=1 MOCK_TERMINAL_PANES=1 MOCK_HOME_TERMINAL=1 PORT=<hub port> \
//     python3 scripts/mock/mock_hub.py &
//   (cd web && PERSONA_HUB_URL=http://127.0.0.1:<hub port> npx vite --port <web port> --strictPort &)
//   node web/e2e/home-terminal.mjs http://127.0.0.1:<web port> --hub http://127.0.0.1:<hub port> --shots <dir>
//
// With MOCK_HOME_TERMINAL=1, at 1280 × 800 and 390 × 844 (touch), light and dark, default and large text: the sidebar's
// Terminal row (the phone: the Agents page's Terminal button) opens a shell on the only computer that can keep one, with
// the prompt in the home folder; what is typed reaches it; "+" opens a second tab and the strip lists both; a tab of the
// strip opens it; /shell after a reload opens the last one again without asking the hub for a shell; the computer
// switcher lists the others with why they cannot be picked; a computer that cannot open terminals and an offline one
// say so instead of moving to another; nothing scrolls sideways. On the desktop also ⌥⌘` / Ctrl+Alt+` and ⌘K (the
// Terminal place, and "Open terminal on <computer>" once something is typed), and the sidebar's opt-in shell listing
// with its My terminals group. --mode old (MOCK_HOME_TERMINAL=old: a hub from before it): no Terminal row, and /shell
// says to update the hub. --mode node_old (older nodes): /shell says to update Persona on the computer, with its page.
// Prints one line per run and a verdict; exits 1 on a failure. A 300-second watchdog bounds the run.
import assert from "node:assert/strict";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name) => {
  const i = args.indexOf(name);
  return i >= 0 ? args[i + 1] : undefined;
};
const base = (args[0] ?? "").replace(/\/$/, "");
const hub = (flag("--hub") ?? "").replace(/\/$/, "");
const shots = flag("--shots");
const mode = flag("--mode") ?? "1";
if (!/^http:\/\/(?:127\.0\.0\.1|localhost):\d+$/.test(base) || !/^http:\/\/(?:127\.0\.0\.1|localhost):\d+$/.test(hub) || !shots) {
  console.error("usage: node web/e2e/home-terminal.mjs <loopback web URL> --hub <loopback mock hub URL> --shots <dir> [--mode 1|old|node_old]");
  process.exit(2);
}
mkdirSync(shots, { recursive: true });
const watchdog = setTimeout(() => { console.error("TIMEOUT home terminal acceptance (300s)"); process.exit(124); }, 300_000);

const SERVER = "服务器"; // the mock's computers (scripts/mock/mock_hub.py MACHINES): the one with a terminal host
const STUDIO = "Mac Studio"; // online, no terminal host
const NAS = "NAS"; // offline
const FIRST = "/shell/server/pane%3Aw9%3Ap1";
const SECOND = "/shell/server/pane%3Aw9%3Ap2";

const mock = async (path) => {
  const res = await fetch(`${hub}${path}`, { signal: AbortSignal.timeout(5000) });
  return res.json();
};
const homeRequests = async () => (await mock("/mock/home_terminal")).requests ?? [];
const terminalText = (page) => page.evaluate(() => [...document.querySelectorAll("[data-shell-page] .xterm-rows")].map((e) => e.textContent).join("\n"));
const sideways = (page) => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
// the animations that end (a menu opening, a fade); a spinner or a caret's blink runs on
const settled = (page) => page.evaluate(() => Promise.all(document.getAnimations()
  .filter((a) => Number.isFinite(a.effect?.getComputedTiming().endTime ?? Infinity))
  .map((a) => a.finished.catch(() => {}))));

async function shot(page, name) {
  await settled(page);
  await page.screenshot({ path: join(shots, `${name}.png`) });
}

/** The home prompt is on screen in the Terminal page's shell. */
async function prompt(page) {
  await page.waitForFunction(() => [...document.querySelectorAll("[data-shell-page] .xterm-rows")].some((e) => e.textContent.includes("me@host ~ $")),
    undefined, { timeout: 15000 });
}

async function context(browser, { width, theme, large, extra = {} }) {
  const phone = width === 390;
  const ctx = await browser.newContext({ viewport: { width, height: phone ? 844 : 800 }, isMobile: phone, hasTouch: phone,
    colorScheme: theme, reducedMotion: "reduce", serviceWorkers: "block" });
  await ctx.addInitScript(({ theme, large, extra }) => {
    if (sessionStorage.getItem("home-terminal-seeded")) return; // a reload keeps what the page wrote
    sessionStorage.setItem("home-terminal-seeded", "1");
    localStorage.setItem("persona.token", "mock");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
    localStorage.setItem("persona.terminal.defaultMode", "pane");
    if (large) localStorage.setItem("persona.text-size", "large");
    for (const [k, v] of Object.entries(extra)) localStorage.setItem(k, v);
  }, { theme, large, extra });
  return ctx;
}

const results = [];
const browser = await chromium.launch();
try {
  await mock("/mock/reset");
  await mock("/mock/terminal_node?state=back&machine=server");

  if (mode === "old" || mode === "node_old") {
    for (const width of [1280, 390]) {
      const tag = `${mode}-${width}`;
      const ctx = await context(browser, { width, theme: "light", large: false });
      const page = await ctx.newPage();
      await page.goto(`${base}/shell`);
      if (mode === "old") {
        await page.getByText("Update the hub to use Terminal").waitFor();
        assert.equal(await page.locator("[data-shell-bar], [data-shell-header] button[aria-haspopup=menu]").count(), 0, "no computer to switch to");
        await shot(page, `${tag}-page`);
        await page.goto(`${base}/`);
        await page.getByRole("link", { name: "History", exact: true }).first().waitFor({ state: "attached" });
        assert.equal(await page.locator('a[href="/shell"]').count(), 0, "no Terminal row on a hub from before it");
      } else {
        await page.getByText(`Update Persona on ${SERVER}`).waitFor();
        await page.getByRole("button", { name: `Open ${SERVER}` }).waitFor();
        assert.equal((await homeRequests()).length, 0, "an older node is never asked for a shell");
      }
      await shot(page, `${tag}-state`);
      assert.ok(await sideways(page) <= 0, "nothing scrolls sideways");
      results.push({ tag });
      console.log(`PASS ${tag}`);
      await ctx.close();
    }
  } else {
    const runs = [];
    for (const width of [1280, 390]) for (const theme of ["light", "dark"]) for (const large of [false, true]) runs.push({ width, theme, large });
    for (const run of runs) {
      const { width, theme, large } = run;
      const desktop = width === 1280;
      const tag = `${width}-${theme}-${large ? "large" : "default"}`;
      await mock("/mock/reset");
      const ctx = await context(browser, run);
      const page = await ctx.newPage();
      const errors = [];
      page.on("pageerror", (e) => errors.push(e.message));

      // ── open it: the sidebar's row on a desktop, the Agents page's button on a phone ──
      if (desktop) {
        await page.goto(`${base}/`);
        const row = page.locator('a[href="/shell"]').first();
        await row.waitFor();
        await row.click();
      } else {
        await page.goto(`${base}/agents`);
        await page.getByRole("button", { name: "Terminal", exact: true }).click();
      }
      await page.waitForURL(`**${FIRST}`, { timeout: 15000 });
      await prompt(page);
      assert.deepEqual((await homeRequests()).map((r) => [r.machine, r.home, r.reuse]), [["server", true, true]]);
      await shot(page, `${tag}-opened`);

      // what is typed reaches the shell
      await page.locator("[data-shell-page] textarea.xterm-helper-textarea").first().focus();
      await page.keyboard.type("ls");
      await page.waitForFunction(() => [...document.querySelectorAll("[data-shell-page] .xterm-rows")].some((e) => /~ \$ ls\s*$/m.test(e.textContent)),
        undefined, { timeout: 10000 });
      const typed = (await mock("/mock/terminal_input")).input.filter((m) => m.session_id === "pane:w9:p1" && m.text).map((m) => m.text).join("");
      assert.ok(typed.endsWith("ls"), `typed ${JSON.stringify(typed)}`);

      // ── "+": a second tab, listed in the strip ──
      const strip = page.getByRole("navigation", { name: "My terminals" });
      await page.getByRole("button", { name: "New terminal" }).click();
      await page.waitForURL(`**${SECOND}`);
      await prompt(page);
      await strip.getByRole("link").nth(1).waitFor();
      assert.deepEqual(await strip.getByRole("link").evaluateAll((els) => els.map((e) => e.textContent)), ["1shell", "2shell"]);
      assert.equal(await strip.getByRole("link", { name: /2/ }).getAttribute("aria-current"), "page");
      await shot(page, `${tag}-two-tabs`);

      // a tab of the strip opens it, in place
      await strip.getByRole("link").first().click();
      await page.waitForURL(`**${FIRST}`);
      await prompt(page);

      // ── back where you left it: /shell after a reload opens the last one, without asking the hub ──
      const asked = (await homeRequests()).length;
      await page.goto(`${base}/shell`);
      await page.waitForURL(`**${FIRST}`);
      await prompt(page);
      assert.equal((await homeRequests()).length, asked, "a remembered shell is opened, not asked for");

      // ── the switcher: the others listed, not picked, with why ──
      const switcher = page.locator(desktop ? "[data-shell-header] button[aria-haspopup=menu]" : "[data-shell-bar] button[aria-haspopup=menu]");
      await switcher.click();
      await page.getByRole("menuitemradio", { name: new RegExp(SERVER) }).waitFor();
      const menuText = await page.locator('[role="menu"]:has([role="menuitemradio"])').textContent();
      for (const words of [SERVER, STUDIO, "Can't open terminals", NAS, "Offline"]) assert.ok(menuText.includes(words), `${words} in the switcher`);
      await shot(page, `${tag}-switcher`);
      await page.keyboard.press("Escape");
      // a phone's sheet takes its history entry back off a tick after it closes (lib/back-close.ts): let that land
      // before the next address, or the Back cancels it
      await page.waitForFunction(() => !history.state?.personaOverlay);

      // ── a computer that cannot open terminals, and an offline one: said, never another computer instead ──
      await page.goto(`${base}/shell/studio`);
      await page.getByText(`${STUDIO} can't open terminals`).waitFor();
      await shot(page, `${tag}-no-terminal`);
      await page.goto(`${base}/shell/nas`);
      await page.getByText(`${NAS} is offline`).waitFor();
      await mock("/mock/terminal_node?state=gone&machine=server");
      await page.goto(`${base}/shell`);
      await page.getByText(`${SERVER} is offline`).waitFor();
      assert.ok(!page.url().includes("/shell/"), "an offline last computer is said, not swapped for another");
      await shot(page, `${tag}-offline`);
      await mock("/mock/terminal_node?state=back&machine=server");
      await page.waitForURL(`**${FIRST}`, { timeout: 15000 });
      await prompt(page);
      assert.ok(await sideways(page) <= 0, "nothing scrolls sideways");

      if (desktop) {
        // ── the shortcut: Ctrl+Alt+` here (⌥⌘` on a Mac) ──
        await page.goto(`${base}/`);
        await page.locator('a[href="/shell"]').first().waitFor();
        await page.keyboard.press("Control+Alt+Backquote");
        await page.waitForURL(`**${FIRST}`);
        await prompt(page);

        // ── ⌘K: the Terminal place, and a computer's row once something is typed ──
        await page.goto(`${base}/`);
        await page.locator('a[href="/shell"]').first().waitFor();
        await page.keyboard.press("Control+k");
        const field = page.getByRole("combobox").first();
        await field.waitFor();
        await page.keyboard.type("terminal");
        await page.getByRole("option", { name: /^Terminal\b/ }).first().waitFor();
        await page.getByRole("option", { name: new RegExp(`Open terminal on ${SERVER}`) }).first().waitFor();
        await shot(page, `${tag}-palette`);
        await page.getByRole("option", { name: new RegExp(`Open terminal on ${SERVER}`) }).first().click();
        await page.waitForURL(`**${FIRST}`);
        await prompt(page);
        await page.keyboard.press("Control+k");
        await field.waitFor();
        assert.equal(await page.getByRole("option", { name: /Open terminal on/ }).count(), 0, "a computer's row waits for something typed");
        await page.keyboard.press("Escape");
      }

      assert.deepEqual(errors, []);
      results.push({ tag, requests: await homeRequests() });
      console.log(`PASS ${tag}`);
      await ctx.close();
    }

    // ── the sidebar's opt-in shell listing: My terminals is a group of its own, at the top ──
    await mock("/mock/reset");
    const ctx = await context(browser, { width: 1280, theme: "light", large: false,
      extra: { "sidebar.terminals": "1", "persona.agentGrouping": "machine" } });
    const page = await ctx.newPage();
    await page.goto(`${base}/shell`);
    await page.waitForURL(`**${FIRST}`, { timeout: 15000 });
    await prompt(page);
    const group = page.locator("aside").getByText("My terminals", { exact: true }).first();
    await group.waitFor({ timeout: 15000 });
    assert.equal(await page.locator("aside").getByText("~", { exact: true }).count(), 0, "the space's own name is never drawn");
    const row = page.locator(`aside a[href="${FIRST}"]`).first();
    await row.waitFor();
    // the sidebar keeps its active row (Terminal, at the bottom) in view; bring the group out from under the Agents header
    await row.evaluate((e) => e.scrollIntoView({ block: "center" }));
    await shot(page, "1280-light-sidebar-my-terminals");
    // the old address of a shell of My terminals goes to the Terminal page, in place
    await page.goto(`${base}/terminal/server/pane%3Aw9%3Ap1`);
    await page.waitForURL(`**${FIRST}`, { timeout: 15000 });
    results.push({ tag: "sidebar-my-terminals" });
    console.log("PASS sidebar-my-terminals");
    await ctx.close();
  }
} finally {
  await browser.close();
  clearTimeout(watchdog);
}
writeFileSync(join(shots, `results-${mode}.json`), JSON.stringify(results, null, 2) + "\n");
console.log(`ok ${results.length} runs`);
