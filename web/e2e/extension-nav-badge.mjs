// An extension's Show badge in navigation (#53043) in a real browser against the mock hub: a wide window, a second one with
// the collapsed rail and a phone show the badge of example-gateway's page in the sidebar. Turned off on the wide window's
// settings page, the badge leaves all three without a reload, with what a screen reader says for it; the page stays, a new
// badge does not bring it back and neither does a reload. With the page under More, More has no mark for it either. Turned
// on again from the phone, all three show the badge of that moment. `--fail`: a hub that cannot save puts the switch and
// the badge back and says so, also when the owner left the settings page before it answered. `--old-hub`: a hub from before
// the setting offers no switch and the badge counts as before. Screenshots of the sidebar, the rail, the phone's drawer, More
// and the settings page, on and off, in light, or in dark with `--dark`.
//
// Start the mock with MOCK_EXTENSIONS=1 MOCK_NAV_BADGE=1 (MOCK_NAV_BADGE=fail for --fail, without it for --old-hub), and
// Vite (or `vite preview`) pointing at it (PERSONA_HUB_URL).
// node web/e2e/extension-nav-badge.mjs <loopback web URL> <artifact directory> --hub <loopback mock hub URL> [--fail | --old-hub] [--dark] [Chromium executable]
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const theme = args.includes("--dark") ? "dark" : "light";
const mode = args.includes("--fail") ? "fail" : args.includes("--old-hub") ? "old-hub" : "";
const mockHub = args.includes("--hub") ? args.splice(args.indexOf("--hub"), 2)[1] : undefined;
const [base, shots, executable] = args.filter((a) => !a.startsWith("--"));
const loopback = (url) => /^https?:\/\/(127\.0\.0\.1|localhost)(:\d+)?\/?$/.test(url ?? "");
if (!shots || !loopback(base) || !loopback(mockHub)) {
  console.error("usage: node web/e2e/extension-nav-badge.mjs <loopback web URL> <artifact directory> --hub <loopback mock hub URL> [--fail | --old-hub] [--dark] [Chromium executable]");
  process.exit(2);
}
mkdirSync(shots, { recursive: true });
const watchdog = setTimeout(() => {
  console.error("RESULT: extension-nav-badge timed out (180s)");
  process.exit(124);
}, 180_000);
const root = base.replace(/\/$/, "");
const results = [];
const check = (name, ok, detail) => {
  results.push(Boolean(ok));
  console.log(`${ok ? "ok  " : "FAIL"} ${name}${ok || detail === undefined ? "" : ` ${JSON.stringify(detail)}`}`);
};

const PAGE = "p:example-gateway/usage";
const ENTRY = 'a[href="/extension/example-gateway/usage"][title]'; // the page's entry in navigation, not a card that opens it
const SETTINGS = `${root}/settings/extensions/example-gateway`;
const TITLE = "Show badge in navigation";
const browser = await chromium.launch(executable ? { executablePath: executable } : { channel: "chrome" });

const hub = (p, method, path, body) =>
  p.evaluate(async ([method, path, body]) => {
    const r = await fetch(path, { method, headers: { Authorization: `Bearer ${localStorage.getItem("persona.token")}`, "Content-Type": "application/json" }, ...(body ? { body: JSON.stringify(body) } : {}) });
    return r.status;
  }, [method, path, body]);
/** The extension sends a new badge: a control of the mock hub itself, which the web server does not pass on. */
const badge = async (text) => check(`the mock took the badge ${text}`, (await fetch(`${mockHub.replace(/\/$/, "")}/mock/nav_badge?text=${text}`, { signal: AbortSignal.timeout(5000) })).ok);
const arrange = (p, pages) => hub(p, "PUT", "/api/v1/navigation", { pages: { order: [], shown: [], hidden: [], ...pages } });

async function device({ width, height, rail = false }) {
  const context = await browser.newContext({ viewport: { width, height }, colorScheme: theme, deviceScaleFactor: 2, serviceWorkers: "block", hasTouch: width < 640 });
  await context.addInitScript(([theme, rail, page]) => {
    localStorage.setItem("persona.theme", theme);
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.sidebarCollapsed", rail ? "1" : "");
    // extension pages are out of the sidebar until the user puts them there (#44362)
    localStorage.setItem("persona.sidebar-enabled-pages", JSON.stringify([page, "kb"]));
  }, [theme, rail, PAGE]);
  await context.route("**/*", (route) => (new URL(route.request().url()).origin === new URL(root).origin ? route.continue() : route.abort()));
  const p = await context.newPage();
  await p.goto(`${root}/?token=mock`);
  await p.waitForFunction(() => localStorage.getItem("persona.token"));
  return p;
}

async function overview(p) {
  await p.goto(`${root}/overview`);
  await drawer(p);
  await p.locator(ENTRY).first().waitFor({ timeout: 20_000 });
}
/** On a phone navigation is a drawer over the page. */
async function drawer(p) {
  if (p.viewportSize().width >= 640) return;
  await p.getByRole("button", { name: "Sidebar", exact: true }).first().click();
  await p.waitForTimeout(400); // it slides in
}

/** What navigation shows and says for the page: the drawn text, and its spoken name and title. */
const entry = (p) => p.locator(ENTRY).first().evaluate((a) => ({
  drawn: [...a.querySelectorAll('[aria-hidden="true"]')].map((e) => e.textContent.trim()).join(""),
  said: [a.getAttribute("aria-label") ?? a.textContent, a.getAttribute("title")].join(" | "),
}));
const more = (p) => p.getByRole("button", { name: /^More/ }).first();

/** Waits until the page's entry says `text`, or no badge at all for "". */
async function says(p, name, text) {
  const ok = await p.waitForFunction(([selector, text]) => {
    const a = document.querySelector(selector);
    const all = a && [a.getAttribute("aria-label"), a.getAttribute("title"), a.textContent].join(" ");
    return all && (text ? all.includes(text) : !/\d/.test(all));
  }, [ENTRY, text], { timeout: 10_000 }).then(() => true, () => false);
  check(name, ok, await entry(p));
}

async function openSwitch(p) {
  await p.goto(SETTINGS);
  const control = p.getByRole("switch", { name: TITLE });
  await control.waitFor({ timeout: 20_000 });
  await control.evaluate((e) => e.scrollIntoView({ block: "center" }));
  return control;
}
const isSave = (url) => url.pathname.endsWith("/-/nav-badge");
/** The owner taps the switch and goes to look at the sidebar before the hub, slow this time, has answered. Returns what
 *  became of the save: the hub's status, or the browser's reason when it was cancelled. */
async function tapAndLeave(p) {
  const control = await openSwitch(p);
  await p.route(isSave, async (route) => {
    await new Promise((done) => setTimeout(done, 1500));
    await route.continue().catch(() => {}); // cancelled meanwhile
  });
  const end = Promise.race([
    p.waitForEvent("response", (r) => isSave(new URL(r.url()))).then((r) => r.status()),
    p.waitForEvent("requestfailed", (r) => isSave(new URL(r.url()))).then((r) => r.failure()?.errorText),
  ]).finally(() => p.unroute(isSave));
  end.catch(() => {});
  await control.click();
  await p.locator('a[href="/kb"]').first().click();
  await p.waitForURL("**/kb");
  return { end };
}
const isOn = async (control) => (await control.getAttribute("aria-checked")) === "true";
const shot = (p, name) => p.screenshot({ path: join(shots, `${name}-${theme}.png`), animations: "disabled" });

try {
  const wide = await device({ width: 1440, height: 900 });
  await arrange(wide, { shown: [PAGE, "kb"] });
  if (mode !== "old-hub") await badge("3"); // what the mock starts with anyway

  if (mode === "old-hub") {
    await overview(wide);
    await says(wide, "an older hub: the badge counts as before", "3");
    await wide.goto(SETTINGS);
    await wide.getByRole("switch", { name: "Enabled" }).waitFor({ timeout: 20_000 });
    check("an older hub: no switch", (await wide.getByRole("switch", { name: TITLE }).count()) === 0);
  } else if (mode === "fail") {
    const control = await openSwitch(wide);
    const told = (name) => wide.getByText("Couldn't turn off the navigation badge").first().waitFor({ timeout: 10_000 }).then(() => check(name, true), () => check(name, false));
    await control.click();
    await told("a failed save says so");
    check("a failed save puts the switch back", await isOn(control));
    await shot(wide, "settings-failed");
    await overview(wide);
    await says(wide, "a failed save leaves the badge", "3");

    const left = await tapAndLeave(wide);
    await says(wide, "the badge is gone while the save is on its way", "");
    const status = await left.end;
    check("leaving the page does not cancel the save", status === 500, status);
    await told("a save that fails after the page was left says so too");
    await says(wide, "and the badge is back", "3");
    await shot(wide, "left-failed");
  } else {
    await hub(wide, "PUT", "/api/v1/extensions/example-gateway/-/nav-badge", { enabled: true });
    const rail = await device({ width: 1440, height: 900, rail: true });
    const phone = await device({ width: 390, height: 844 });
    for (const [p, name] of [[wide, "sidebar"], [rail, "rail"], [phone, "phone"]]) {
      await overview(p);
      await says(p, `${name}: the badge counts by default`, "3");
      await shot(p, `${name}-on`);
    }

    const control = await openSwitch(wide);
    check("the switch is on by default", await isOn(control));
    const hint = await control.evaluate((e) => document.getElementById(e.getAttribute("aria-describedby") ?? "")?.textContent ?? "");
    check("the switch says what it covers", hint.includes("no longer shows or counts") && hint.includes("devices that use this assistant"), hint);
    await shot(wide, "settings-on");
    await control.click();
    await wide.waitForFunction((title) => document.querySelector(`[role="switch"][aria-label="${title}"]`)?.getAttribute("aria-checked") === "false", TITLE, { timeout: 10_000 });
    await shot(wide, "settings-off");
    await says(rail, "rail: turned off elsewhere, without a reload", "");
    await says(phone, "phone: turned off elsewhere, without a reload", "");

    await badge("12");
    await overview(wide);
    await says(wide, "sidebar: a new badge does not count", "");
    await phone.waitForTimeout(500); // long enough for the event; nothing may change
    await says(phone, "phone: a new badge does not count", "");
    await phone.reload();
    await drawer(phone);
    await phone.locator(ENTRY).first().waitFor({ timeout: 20_000 });
    await says(phone, "phone: nor after a reload", "");
    for (const [p, name] of [[wide, "sidebar"], [rail, "rail"], [phone, "phone"]]) await shot(p, `${name}-off`);
    await wide.locator(ENTRY).first().click();
    await wide.waitForURL("**/extension/example-gateway/usage");
    check("the page still opens from its entry", true);

    // With the page under More, More's own dot and its spoken name follow the switch.
    await arrange(wide, { shown: ["kb"], hidden: [PAGE] });
    for (const [p, name] of [[rail, "rail"], [phone, "phone"]]) {
      await p.goto(`${root}/overview`);
      await drawer(p);
      await more(p).waitFor({ timeout: 20_000 });
      const mark = () => more(p).evaluate((b) => ({ said: [b.getAttribute("aria-label"), b.getAttribute("title")].join(" | "), dots: [...b.children].filter((e) => e.matches('[aria-hidden="true"]') && !e.textContent && !e.querySelector("svg")).length }));
      const marked = (text) => p.waitForFunction((text) => [...document.querySelectorAll("button")].some((b) => /^More/.test(b.getAttribute("aria-label") ?? "") && b.getAttribute("aria-label").includes("12") === text), text, { timeout: 10_000 }).then(() => true, () => false);
      check(`${name}: More says nothing of a badge turned off`, await marked(false), await mark());
      const off = await mark();
      await shot(p, `${name}-more-off`);
      await hub(wide, "PUT", "/api/v1/extensions/example-gateway/-/nav-badge", { enabled: true });
      check(`${name}: More says it again once it is on`, await marked(true), await mark());
      const on = await mark();
      if (name === "rail") check("rail: More's dot comes and goes with it", off.dots === 0 && on.dots === 1, { off, on });
      await shot(p, `${name}-more-on`);
      await hub(wide, "PUT", "/api/v1/extensions/example-gateway/-/nav-badge", { enabled: false });
      check(`${name}: and not when it is off again`, await marked(false), await mark());
    }
    await arrange(wide, { shown: [PAGE, "kb"] });
    await overview(rail);

    const again = await openSwitch(phone);
    check("the phone's settings show it off", !(await isOn(again)));
    await shot(phone, "phone-settings-off");
    await again.click();
    await overview(wide);
    await says(wide, "sidebar: on again, with the badge of this moment", "12");
    await says(rail, "rail: on again, with the badge of this moment", "12");
    await overview(phone);
    await says(phone, "phone: on again, with the badge of this moment", "12");

    const left = await tapAndLeave(wide);
    await says(wide, "sidebar: turned off, and the page left before the hub answered", "");
    const status = await left.end;
    check("leaving the page does not cancel the save", status === 200, status);
    await says(phone, "phone: follows that too", "");
    await wide.waitForTimeout(500);
    await says(wide, "sidebar: still off after the answer", "");
    await hub(wide, "PUT", "/api/v1/extensions/example-gateway/-/nav-badge", { enabled: true });
  }
} catch (error) {
  check("the run finished", false, String(error).slice(0, 400));
} finally {
  clearTimeout(watchdog);
  await browser.close();
}
const failed = results.filter((ok) => !ok).length;
console.log(`RESULT: extension-nav-badge ${mode || "default"}: ${results.length - failed}/${results.length} passed`);
process.exit(failed ? 1 : 0);
