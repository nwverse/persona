// Dedicated existing mock: MOCK_LOOSE=1 MOCK_SPACES=1 MOCK_LEADERS=1.
// Adds only the new supervisor responses through browser interception; never writes to a real hub.
// node web/e2e/space-supervisor.mjs <loopback web URL> <loopback mock URL> <outside-repo screenshot directory> [Chrome executable]
import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright-core";

const [web, hub, output, executable] = process.argv.slice(2);
const loopback = (value) => /^http:\/\/(?:127\.0\.0\.1|localhost):\d+$/.test(value ?? "");
assert(loopback(web) && loopback(hub) && output, "Use dedicated loopback web and mock URLs");
const repo = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
assert(relative(repo, resolve(output)).startsWith(".."), "Screenshots must stay outside the repository");
const fixture = await fetch(`${hub}/api/v1/assistant/tracks`, { signal: AbortSignal.timeout(3000) });
assert(fixture.ok && (await fixture.json()).tracks?.some((track) => track.slug === "qa-finance"), "Start the dedicated MOCK_SPACES mock first");
mkdirSync(output, { recursive: true });
const browser = await chromium.launch(executable ? { executablePath: executable } : { channel: "chrome" });
const sid1 = "side-1";
const sid2 = "side-2";
const counts = { working: 1, needs_you: 1, stuck: 0, review: 0, planned: 0 };
try {
  for (const width of [1280, 390]) for (const theme of ["light", "dark"]) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, colorScheme: theme, reducedMotion: "reduce" });
    try {
      await context.addInitScript(({ theme }) => {
        localStorage.setItem("persona.token", "synthetic-supervisor-token");
        localStorage.setItem("persona.language", "en");
        localStorage.setItem("persona.theme", theme);
      }, { theme });
      await context.route("**/*", (route) => {
        const url = new URL(route.request().url());
        return url.origin === web || url.protocol === "data:" ? route.continue() : route.abort();
      });
      const page = await context.newPage();
      page.setDefaultTimeout(10_000);
      let supervisor = "";
      let rejectWrite = false;
      let releaseWrite;
      let writeGate;
      let legacy = false;
      await page.route("**/api/v1/assistant/tracks", async (route) => {
        const response = await route.fetch();
        const json = await response.json();
        json.tracks = json.tracks.map((track) => track.slug === "qa-finance" ? { ...track, supervisor: supervisor ? { conversation_id: supervisor, name: "Travel supervisor", state: "active" } : undefined } : track);
        return route.fulfill({ response, json });
      });
      await page.route("**/api/v1/assistant?*", (route) => {
        if (new URL(route.request().url()).searchParams.get("space") !== "qa-finance") return route.continue();
        return route.fulfill({ json: { machine_id: "server", conversations: [
          { machine_id: "server", session_id: sid1, title: "Travel plan", space: "qa-finance" },
          { machine_id: "server", session_id: sid2, title: "Packing list", space: "qa-finance" },
        ] } });
      });
      await page.route("**/api/v1/assistant/spaces/qa-finance/supervisor", async (route) => {
        if (rejectWrite) return route.fulfill({ status: 503, json: { error: "Assignment unavailable" } });
        if (writeGate) await writeGate;
        supervisor = route.request().method() === "DELETE" ? "" : route.request().postDataJSON().conversation_id;
        return route.fulfill({ json: { conversation_id: supervisor } });
      });
      await page.route("**/api/v1/assistant/directions/tree*", (route) => route.fulfill({ json: {
        directions: [{ id: "lead-dir-1", name: "Reading", counts, running: true, tasks: [{ id: "task-dir-1", title: "Choose books", state: "working", agents: [] }] }],
        ...(!legacy ? { space_supervisors: [
          { id: sid1, name: "Travel", scope: "space", space_slug: "qa-finance", counts, running: true, tasks: [{ id: "task-space-1", title: "Book train", state: "needs_you", agents: [] }], progress: { doing: "Comparing routes", at: "2026-12-14T10:00:00Z" } },
          { id: "lead-private-1", name: "", scope: "space", space_slug: "private-space", private: true, counts, running: true, tasks: [] },
        ] } : {}),
      } }));
      const editor = page.locator("[data-space-supervisor]");
      const shot = async (name) => {
        await page.locator(name === "global" ? "[data-supervisor-progress]" : "[data-space-supervisor]").scrollIntoViewIfNeeded();
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false, "No horizontal overflow");
        await page.screenshot({ path: join(output, `${width}-${theme}-${name}.png`), fullPage: true });
      };
      await page.goto(`${web}/tracks/qa-finance/new`);
      await editor.getByText("No supervisor assigned", { exact: true }).waitFor();
      await shot("unset");
      await editor.getByRole("combobox").selectOption(sid1);
      writeGate = new Promise((resolve) => { releaseWrite = resolve; });
      await editor.getByRole("button", { name: "Assign supervisor", exact: true }).click();
      await editor.locator('[role="status"]').getByText("Updating supervisor…", { exact: true }).waitFor();
      assert.equal(await editor.getByRole("combobox").isDisabled(), true);
      releaseWrite();
      writeGate = undefined;
      await editor.getByRole("link", { name: "Travel plan", exact: true }).waitFor();
      await shot("assigned");
      rejectWrite = true;
      await editor.getByRole("combobox").selectOption(sid2);
      await editor.getByRole("button", { name: "Replace supervisor", exact: true }).click();
      await editor.getByRole("alert").waitFor();
      await shot("error");
      rejectWrite = false;
      await editor.getByRole("button", { name: "Retry", exact: true }).click();
      await editor.getByRole("link", { name: "Packing list", exact: true }).waitFor();
      await editor.getByRole("button", { name: "Remove supervisor", exact: true }).click();
      await editor.getByText("No supervisor assigned", { exact: true }).waitFor();
      await page.goto(`${web}/overview`);
      await page.locator('[data-supervisor-group="spaces"]').getByText("Book train", { exact: true }).waitFor();
      assert.deepEqual(await page.locator("[data-supervisor-group]").evaluateAll((rows) => rows.map((row) => row.dataset.supervisorGroup)), ["directions", "spaces"]);
      await page.getByText("Private space", { exact: true }).waitFor();
      await shot("global");
      legacy = true;
      await page.reload();
      await page.locator("h1").waitFor();
      assert.equal(await page.locator("[data-supervisor-progress]").count(), 0);
    } finally {
      await context.close();
    }
  }
} finally {
  await browser.close();
}
