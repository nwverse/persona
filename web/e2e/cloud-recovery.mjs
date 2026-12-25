// Bringing an offline cloud computer back from the browser (docs/design/machine-cloud-ops.md "The web"), at a desktop
// width (1280) and a phone's (390), light and dark: the one button walks start, wait and reconnect to online; a refused
// start says why and is tried again; a server that runs without connecting is retried by its connection only; an
// unknown state is written as unknown; the work is reassigned to another computer. Saves a screenshot of each state.
//
//   MOCK_MACHINE_ALERTS=1 MOCK_MACHINE_CLOUD=1 MOCK_MANAGERS=1 PORT=<port> python3 scripts/mock/mock_hub.py &
//   (cd web && PERSONA_HUB_URL=http://127.0.0.1:<port> npx vite --port <web port> --strictPort --host 127.0.0.1 &)
//   node web/e2e/cloud-recovery.mjs http://127.0.0.1:<web port> <artifact directory> --hub http://127.0.0.1:<port> [--lang en|zh-Hans|ja] [--chromium <executable>]
//
// Everything is the fake hub's (scripts/mock/machine_cloud_mock.py): no provider is asked and no server is started.
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name, fallback) => (args.includes(name) ? args[args.indexOf(name) + 1] : fallback);
const [base, out] = args;
const hub = flag("--hub");
const lang = flag("--lang", "en");
const executable = flag("--chromium");
if (!base || !out || !hub || ![base, hub].every((u) => ["127.0.0.1", "localhost"].includes(new URL(u).hostname))) {
  console.error("usage: node web/e2e/cloud-recovery.mjs <loopback web URL> <artifact directory> --hub <loopback mock URL> [--lang …] [--chromium …]");
  process.exit(2);
}
mkdirSync(out, { recursive: true });
const watchdog = setTimeout(() => { console.log("VERDICT TIMEOUT cloud recovery"); process.exit(2); }, 420_000);
const failures = [];
const check = (ok, what, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${what}${detail ? `: ${detail}` : ""}`);
  if (!ok) failures.push(what);
};
const mock = async (query = "") => (await fetch(`${hub}/mock/machine_cloud${query}`)).json();
const browser = await chromium.launch(executable ? { executablePath: executable, headless: true } : { channel: "chrome", headless: true });

async function open(theme, width, path) {
  const phone = width < 600;
  const context = await browser.newContext({ viewport: { width, height: phone ? 844 : 860 }, deviceScaleFactor: phone ? 2 : 1, hasTouch: phone });
  await context.addInitScript(([t, l]) => {
    localStorage.setItem("persona.theme", t);
    localStorage.setItem("persona.language", l);
    localStorage.setItem("persona.machines.view", "cards");
  }, [theme, lang]);
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  await page.goto(`${base}/settings?token=mock`);
  await page.waitForSelector("aside, nav");
  await page.goto(`${base}${path}`);
  return { context, page, errors };
}
const RECONNECT = /^(Reconnect|重新连接|再接続)$/;
const steps = (page) => page.$$eval("[data-testid=cloud-steps] [data-step]", (l) => l.map((e) => e.dataset.state).join(" "));
const reach = (page, want) => page.waitForFunction((w) => [...document.querySelectorAll("[data-testid=cloud-steps] [data-step]")].map((e) => e.dataset.state).join(" ") === w, want, { timeout: 25_000 }).then(() => true, () => false);
const text = (page, id) => page.locator(`[data-testid=${id}]`).first().innerText();
/** Text cut off sideways, a button on two lines, or a page wider than the screen. */
const overflow = (page) => page.evaluate(() => {
  const root = document.querySelector("[data-testid=cloud-offline], [data-testid=cloud-section]");
  const wide = [...root.querySelectorAll("*")].filter((e) => e.getBoundingClientRect().right > innerWidth + 1).length;
  const tall = [...root.querySelectorAll("button")].filter((b) => b.getBoundingClientRect().height > 48).length;
  return wide + tall + (document.documentElement.scrollWidth > innerWidth + 1 ? 1 : 0);
});

try {
  for (const theme of ["light", "dark"]) {
    for (const width of [1280, 390]) {
      const tag = `${width}-${theme}`;
      const shot = (page, name) => page.screenshot({ path: join(out, `${name}-${tag}.png`) });
      {
        // from the list: the card's Reconnect opens the sheet, one press brings the computer back
        await mock("?scenario=ok&speed=5");
        const { context, page, errors } = await open(theme, width, "/machines");
        const card = page.locator("[data-machine-card]").filter({ has: page.locator("h2", { hasText: "Cloud Studio" }) });
        await card.locator("button", { hasText: RECONNECT }).click({ timeout: 20_000 });
        await page.waitForSelector("[data-testid=cloud-recover]");
        const primaries = await page.$$eval("[data-testid=alert-sheet] button", (l) => l.filter((b) => /(^| )bg-ink( |$)/.test(b.className)).length);
        check(primaries === 1, `${tag}: the sheet has one primary button`, String(primaries));
        check(await steps(page) === "todo todo todo", `${tag}: three steps, none begun`);
        check(await page.locator("[data-testid=cloud-targets] [data-target]").count() === 3, `${tag}: computers that can take the work are listed`);
        check(await overflow(page) === 0, `${tag}: nothing overflows the sheet`);
        await shot(page, "1-ready");
        await page.locator("[data-testid=cloud-recover]").click();
        check(await reach(page, "done current todo"), `${tag}: waits for the server`);
        await shot(page, "2-starting");
        check(await reach(page, "done done current"), `${tag}: then for the connection`, await steps(page));
        check((await text(page, "cloud-power")) !== (await text(page, "cloud-connection")), `${tag}: power and connection are said apart`);
        await shot(page, "3-connecting");
        check(await reach(page, "done done done"), `${tag}: the computer is back`, await steps(page));
        check(await page.locator("[data-testid=cloud-recover]").count() === 0, `${tag}: nothing left to press`);
        check(await page.locator("[data-testid=offline-checklist]").count() === 0, `${tag}: and nothing says it is offline`);
        await shot(page, "4-back");
        const { requests } = await mock();
        check(JSON.stringify(requests) === JSON.stringify([{ action: "start", confirm: true, reconnect: true }]), `${tag}: exactly one start was asked`, JSON.stringify(requests));
        check(errors.length === 0, `${tag}: no page errors`, errors.join("; "));
        await context.close();
      }
      {
        // from the computer's page: Reconnect leads to the panel; refused, then tried again
        await mock("?scenario=no_capacity&speed=2");
        const { context, page, errors } = await open(theme, width, "/machines/nas");
        await page.locator("main button, button", { hasText: RECONNECT }).first().click({ timeout: 20_000 });
        await page.locator("[data-testid=cloud-recover]").click({ timeout: 20_000 });
        check(await reach(page, "failed todo todo"), `${tag}: a refused start fails its own step`);
        check(/capacity|资源|リソース/i.test(await text(page, "cloud-why")), `${tag}: with the reason`);
        check(await page.locator("[data-step=request] [data-testid=cloud-why]").count() === 1, `${tag}: on that step`);
        await page.locator("[data-testid=cloud-section]").scrollIntoViewIfNeeded();
        await shot(page, "5-refused");
        await page.locator("[data-testid=cloud-recover]").click();
        check(await reach(page, "done done done"), `${tag}: the same button tries again and gets there`, await steps(page));
        check(errors.length === 0, `${tag}: no page errors`, errors.join("; "));
        await context.close();
      }
      {
        // it runs but never connects: only the connection is retried
        await mock("?scenario=never_connects&speed=1");
        const { context, page } = await open(theme, width, "/machines/nas/management");
        await page.locator("[data-testid=cloud-recover]").click({ timeout: 20_000 });
        check(await reach(page, "done done failed"), `${tag}: a missing connection fails the last step`, await steps(page));
        await page.locator("[data-testid=cloud-section]").scrollIntoViewIfNeeded();
        await shot(page, "6-not-connected");
        await page.locator("[data-testid=cloud-recover]").click();
        check(await reach(page, "done done done"), `${tag}: retrying the connection brings it back`, await steps(page));
        const seen = await mock();
        check(seen.requests.length === 1 && seen.reconnects === 1, `${tag}: without starting the server again`);
        await context.close();
      }
      {
        // unknown, and the hand-off
        await mock("?scenario=unknown");
        const { context, page } = await open(theme, width, "/machines/nas/management");
        await page.waitForSelector("[data-testid=cloud-next][data-next=check]", { timeout: 20_000 });
        check(await page.locator("[data-testid=cloud-power] [data-cloud-state=unknown]").count() === 1, `${tag}: an unknown state is written as unknown`);
        await shot(page, "7-unknown");
        await page.locator("[data-testid=handoff]").click();
        await page.waitForSelector("[data-testid=handoff-targets] [data-eligible=true]");
        await shot(page, "8-reassign");
        const posted = page.waitForRequest((r) => r.url().includes("/assistant/machine-handoffs") && r.method() === "POST");
        await page.locator("[data-testid=handoff-next]").click();
        await page.locator("[data-testid=handoff-confirm]").click();
        const body = (await posted).postDataJSON();
        check(body.source_machine_id === "nas" && body.target_machine_id !== "nas" && body.session_ids.length === 2, `${tag}: the work is reassigned to another computer`, body.target_machine_id);
        await context.close();
      }
    }
  }
} catch (e) {
  check(false, "the run finished", String(e?.stack ?? e));
} finally {
  await browser.close();
  clearTimeout(watchdog);
}
console.log(failures.length ? `VERDICT FAIL cloud recovery (${failures.length}): ${failures.join("; ")}` : "VERDICT PASS cloud recovery");
process.exit(failures.length ? 1 : 0);
