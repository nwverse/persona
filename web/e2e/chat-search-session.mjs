// Search in chat over a whole Agent session (#41062): Cmd/Ctrl+F opens the panel, a hit in a turn that is not loaded is
// found through the hub, picking it pages back and lands on it (in folded work too), and a second press of the shortcut
// is left to the browser. Synthetic data only. Start the mock with MOCK_CHAT_SEARCH=1 and Vite (dev or preview, whose
// proxy also carries the WebSocket) pointing at it with PERSONA_HUB_URL, then:
// node web/e2e/chat-search-session.mjs <loopback web URL> <screenshot directory> [Chromium executable]
import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const [base, shots, executable] = process.argv.slice(2);
if (!base || !shots || !/^https?:\/\/(127\.0\.0\.1|localhost)(:\d+)?\/?$/.test(base)) {
  console.error("usage: node web/e2e/chat-search-session.mjs <loopback web URL> <screenshot directory> [Chromium executable]");
  process.exit(2);
}
mkdirSync(shots, { recursive: true });
const watchdog = setTimeout(() => {
  console.error("RESULT: chat-search-session timed out (240s)");
  process.exit(124);
}, 240_000);
const root = base.replace(/\/$/, "");
const SID = "a1f3c2d4-0000-4000-8000-000000000003";
const CHAT = `/s/studio/${SID}`;
const MOD = process.platform === "darwin" ? "Meta" : "Control";

const browser = await chromium.launch(executable ? { executablePath: executable } : { channel: "chrome" });
let failed = false;
try {
  for (const [device, viewport] of [["desktop", { width: 1280, height: 860 }], ["phone", { width: 390, height: 844 }]]) {
    for (const scheme of ["light", "dark"]) {
      const shot = (name) => page.screenshot({ path: join(shots, `${device}-${scheme}-${name}.png`) });
      const context = await browser.newContext({ viewport, colorScheme: scheme, locale: "en-US", deviceScaleFactor: 2, isMobile: device === "phone", hasTouch: device === "phone" });
      const page = await context.newPage();
      const reads = [];
      page.on("request", (r) => { if (r.url().includes(`/${SID}/items?`)) reads.push(new URL(r.url()).searchParams); });
      await page.addInitScript(() => {
        // what a page's own handlers left of each Cmd/Ctrl+F: false is a key the browser's find gets
        window.__finds = [];
        window.addEventListener("keydown", (e) => { if (e.key === "f" && (e.metaKey || e.ctrlKey)) setTimeout(() => window.__finds.push(e.defaultPrevented)); }, true);
      });
      await page.goto(`${root}/overview?token=mock`);
      await page.waitForFunction(() => localStorage.getItem("persona.token"));
      await page.goto(root + CHAT);
      await page.getByText("Stop 23 is open.").first().waitFor({ timeout: 20_000 });
      await page.waitForTimeout(800);
      const panel = page.locator("[data-chat-search]");
      const search = async (word) => {
        if (!await panel.isVisible()) await page.keyboard.press(`${MOD}+f`);
        await panel.locator("input").fill(word);
        await page.waitForTimeout(450); // the query settles first: until then the panel answers the last one
        await panel.locator('[data-search-scope="whole"]').waitFor({ timeout: 10_000 });
        return panel.locator("[data-search-result]").evaluateAll((els) => els.map((e) => [e.getAttribute("data-search-result"), e.textContent ?? ""]));
      };

      const olderReads = () => reads.filter((q) => q.has("before_seq")).length;
      const land = async (word, name) => {
        assert.equal(await page.locator("[data-chat-scroll]").getByText(word).count(), 0, `${word} is not loaded yet`);
        const before = olderReads();
        await panel.locator("[data-search-result]").first().click();
        const hit = page.locator("[data-search-hit]");
        await hit.first().waitFor({ timeout: 30_000 });
        assert.ok(olderReads() > before, "it paged back");
        await assertInView(page, hit.first());
        await shot(name);
        return hit.first().innerText();
      };

      // a message in an early turn
      const message = await search("HarborNote");
      assert.deepEqual(message.map(([c]) => c), ["text"], "an early message, not loaded");
      await shot("whole-session-hit");
      assert.equal(await page.evaluate(() => window.__finds.at(-1)), true, "the first press is the panel's");
      await page.keyboard.press(`${MOD}+f`);
      await page.waitForTimeout(100);
      assert.equal(await page.evaluate(() => window.__finds.at(-1)), false, "the second press is the browser's find");
      assert.ok(await panel.isVisible(), "the panel stays");
      assert.match(await land("HarborNote", "landed"), /HarborNote/, "the message it went to");

      // a tool output its page brings folded, from a fresh page
      await page.reload();
      await page.getByText("Stop 23 is open.").first().waitFor({ timeout: 20_000 });
      await page.waitForTimeout(800);
      assert.deepEqual(await search("NoSuchWordAnywhere"), [], "nothing in the whole chat");
      const output = await search("LanternKey");
      assert.deepEqual(output.map(([c]) => c), ["tool_output"], "an early tool output, not loaded");
      assert.match(await land("LanternKey", "folded-landed"), /LanternKey|ferry\.md|Read/, "the folded step it went to");

      await context.close();
    }
  }
  console.log(`RESULT: chat-search-session passed (screenshots in ${shots})`);
} catch (e) {
  failed = true;
  console.error(`RESULT: chat-search-session failed: ${e instanceof Error ? e.message : e}`);
} finally {
  clearTimeout(watchdog);
  await browser.close();
}
process.exit(failed ? 1 : 0);

async function assertInView(page, row) {
  const box = await row.boundingBox();
  const view = await page.locator("[data-chat-scroll]").boundingBox();
  assert.ok(box && view && box.y < view.y + view.height && box.y + box.height > view.y, "the hit is on screen");
}
