// Real Chromium acceptance for chat viewport fill after a history rewrite.
// Simulates an auto-fresh segment rotation (36th segment) whose newest page paints one folded supervision row plus a
// streaming thinking indicator while older pages remain. Synthetic hub traffic only; never uses a real account or hub.
// Usage: node web/e2e/chat-viewport-fill.mjs <loopback web origin> <artifact directory> [Chromium executable]
import assert from "node:assert/strict";
import { mkdir, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { chromium } from "playwright-core";

const [address, directory, executable] = process.argv.slice(2);
const base = new URL(address);
assert.ok(["127.0.0.1", "localhost", "[::1]"].includes(base.hostname));
assert.equal(base.pathname, "/");
const output = resolve(directory);
await mkdir(output, { recursive: true });
const health = await (await fetch(new URL("/api/v1/health", base), { signal: AbortSignal.timeout(5000) })).json();
assert.equal(health.version, "mock", "Refuse production, including through a loopback proxy");

const MID = "demo";
const SID = "viewport-fill-demo";
const CHAT = "[data-chat-scroll]";
const AT = "2026-11-01T10:00:00Z";
const at = (seq) => new Date(Date.parse(AT) + seq * 60_000).toISOString();
const item = (seq, role, kind, extra) => ({ id: `demo-${seq}#0`, seq, ts: at(seq), role, kind, ...extra });

const initialItems = [
  item(1, "user", "text", { text: "How did the previous example go?" }),
  item(2, "assistant", "text", { text: "The previous example is complete." }),
];
const supervisionInput = {
  id: "segment-36-sup#0", seq: 3601, ts: at(3601), role: "user", kind: "text",
  text: "Supervision check for the fictional release.",
  source: { kind: "supervision" },
  injected: { kind: "system", state: "supervise", line: "Supervision", level: "triage" },
};
const supervisionThought = {
  id: "segment-36-thought#0", seq: 3602, ts: at(3602), role: "assistant", kind: "thinking",
  text: "Checking the fictional evidence against the acceptance criteria.",
};
const supervisionRead = {
  id: "segment-36-read#0", seq: 3603, ts: at(3603), role: "assistant", kind: "tool_use",
  tool_name: "Read", tool_use_id: "segment-36-read", tool_input: { file_path: "/tmp/fictional-evidence.txt" },
};
const supervisionResult = {
  id: "segment-36-result#0", seq: 3604, ts: at(3604), role: "user", kind: "tool_result",
  tool_use_id: "segment-36-read", text: "The synthetic checks passed.",
};
const supervisionFold = {
  id: "fold:segment-36", seq: 3601, ts: at(3604), role: "assistant", kind: "fold",
  fold: { items: 3, tools: 1, thoughts: 1, through_seq: 3604, supervision_user: true },
};
const segment36Items = [supervisionInput, supervisionThought, supervisionRead, supervisionResult, supervisionFold];
const streamingText = "Thinking about the older pages and the fictional release evidence...";
const LONG_PARAGRAPH = "This invented older response fills the transcript with readable text so the viewport stays full. " +
  "No real account, conversation or private content is used in this synthetic fixture. ".repeat(6);

const results = { status: "running", checks: [], screenshots: [], errors: [] };
let browser;
const deadline = setTimeout(() => { results.status = "timeout"; void browser?.close(); }, 180_000);

function olderPage(beforeSeq) {
  const start = beforeSeq - 6;
  return [
    { id: `older-${start}#0`, seq: start, ts: at(start), role: "user", kind: "text", text: `Older question ${start} about the fictional rollout.` },
    { id: `older-${start + 1}#0`, seq: start + 1, ts: at(start + 1), role: "assistant", kind: "text", text: `Older answer ${start + 1}. ${LONG_PARAGRAPH}` },
    { id: `older-${start + 2}#0`, seq: start + 2, ts: at(start + 2), role: "user", kind: "text", text: `Older question ${start + 2} about the fictional checks.` },
    { id: `older-${start + 3}#0`, seq: start + 3, ts: at(start + 3), role: "assistant", kind: "text", text: `Older answer ${start + 3}. ${LONG_PARAGRAPH}` },
    { id: `older-${start + 4}#0`, seq: start + 4, ts: at(start + 4), role: "user", kind: "text", text: `Older question ${start + 4} about the fictional evidence.` },
    { id: `older-${start + 5}#0`, seq: start + 5, ts: at(start + 5), role: "assistant", kind: "text", text: `Older answer ${start + 5}. ${LONG_PARAGRAPH}` },
  ];
}

async function run(theme) {
  const session = {
    machine_id: MID, session_id: SID, title: "Viewport fill example", cwd: "/tmp/fictional-project",
    assistant: true, started_by_persona: true, state: "idle", status: "idle",
    updated_at: at(3600), state_since: at(3600), capabilities: { send: true, read: true },
  };
  const machine = { id: MID, name: "Example computer", online: true, os: "linux" };
  const context = await browser.newContext({
    viewport: { width: 1280, height: 820 }, locale: "en-US", colorScheme: theme, reducedMotion: "reduce",
  });
  await context.addInitScript(({ theme }) => {
    localStorage.setItem("persona.token", "synthetic-viewport-fill-token");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
  }, { theme });
  const olderRequests = [];
  await context.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (request.method() !== "GET") return route.fulfill({ json: { ok: true } });
    let body = {};
    if (path === "/machines") body = { machines: [machine] };
    else if (path === "/sessions") body = { sessions: [session], total: 1, has_more: false };
    else if (path === `/sessions/${MID}/${SID}`) body = { session };
    else if (path === `/sessions/${MID}/${SID}/info`) body = session;
    else if (path === `/sessions/${MID}/${SID}/items`) {
      const before = url.searchParams.get("before_seq");
      if (before !== null) {
        const cursor = Number(before);
        olderRequests.push(cursor);
        const items = olderPage(Number.isFinite(cursor) && cursor > 6 ? cursor : 3601);
        body = {
          items, history: "segment:36", has_more: olderRequests.length < 20, more_after: false,
          from_seq: items[0].seq, to_seq: items.at(-1).seq,
        };
      } else if (url.searchParams.has("after_seq")) {
        body = { items: [], history: "segment:36", has_more: true, more_after: false };
      } else {
        body = { items: initialItems, history: "segment:35", has_more: false, more_after: false, from_seq: 1, to_seq: 2 };
      }
    } else if (path === "/assistant") {
      body = { machine_id: MID, main: SID, conversations: [session], tasks: [], memory: [] };
    } else if (path === `/assistant/conversations/${SID}/segments`) {
      body = { enabled: true, epoch: 36, fresh_sessions: [] };
    } else if (path === "/interactions") body = { interactions: [] };
    else if (path === "/todos") body = { todos: [] };
    else if (path === "/managers") body = { managers: [] };
    else if (path === "/workspaces") body = { workspaces: [] };
    else if (path === "/extensions") body = { extensions: [] };
    else if (path === "/extensions/ui") body = { slots: [] };
    else if (path === "/pins") body = { spaces: [], sessions: [], sections: [] };
    else if (path === "/mutes") body = { spaces: [], sessions: [], allowed: [] };
    else if (path === "/agents/sessions") body = { sessions: [] };
    else if (path === "/personas" || path === "/assistant/personas") body = { personas: [] };
    else if (path.endsWith("/feed")) body = { items: [] };
    return route.fulfill({ json: body });
  });
  let socket;
  await context.routeWebSocket(/\/api\/v1\/ws/, (ws) => {
    socket = ws;
    ws.send(JSON.stringify({ type: "hello", server_version: "mock", features: [], protocol: 1, hub_name: "Example hub" }));
    ws.send(JSON.stringify({ type: "machines", machines: [machine] }));
    ws.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [session] }));
    ws.onMessage((raw) => {
      const message = JSON.parse(String(raw));
      if (message.type === "app_ping") ws.send(JSON.stringify({ type: "pong", id: message.id }));
    });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  page.setDefaultTimeout(20_000);
  try {
    await page.goto(`${base.origin}/persona`);
    await page.waitForFunction(chat => document.querySelector(chat)?.textContent?.includes("The previous example is complete."), CHAT);
    await page.waitForFunction(dark => document.documentElement.classList.contains("dark") === dark, theme === "dark");
    assert.ok(socket, "The synthetic socket connected");
    const geometry = () => page.evaluate((chat) => {
      const sc = document.querySelector(chat);
      return {
        scrollHeight: sc.scrollHeight, clientHeight: sc.clientHeight, scrollTop: sc.scrollTop,
        textLength: sc.textContent?.length ?? 0,
        rows: sc.querySelectorAll("[data-line], [data-virtual-key], [data-flow-row], [data-supervision], [data-work-group]").length,
        supervisionRows: sc.querySelectorAll("[data-supervision], [data-work-group], [data-background-fold-group]").length,
        loadingEarlier: document.body.textContent?.includes("Loading earlier messages") ?? false,
      };
    }, CHAT);

    // The 36th auto-fresh segment arrives as a history rewrite: one folded supervision row plus a live thinking
    // indicator, with older pages still available.
    socket.send(JSON.stringify({
      type: "items", machine_id: MID, session_id: SID, history: "segment:36",
      from_seq: 3600, to_seq: 3605, has_more: true, more_after: false, items: segment36Items,
    }));
    socket.send(JSON.stringify({
      type: "sessions", machine_id: MID,
      sessions: [{ ...session, state: "working", status: "working", updated_at: at(3605) }],
    }));
    socket.send(JSON.stringify({ type: "delta", machine_id: MID, session_id: SID, text: streamingText }));
    await page.waitForFunction(chat => {
      const sc = document.querySelector(chat);
      return sc && sc.scrollHeight >= sc.clientHeight && sc.querySelector("[data-supervision], [data-work-group], [data-background-fold-group]");
    }, CHAT, { timeout: 15_000 });
    await page.waitForFunction(() => {
      const sc = document.querySelector("[data-chat-scroll]");
      return sc && sc.scrollHeight >= sc.clientHeight && (document.body.textContent ?? "").includes("Older answer");
    }, undefined, { timeout: 15_000 });
    await page.waitForTimeout(300);
    const filled = await geometry();
    assert.ok(filled.scrollHeight >= filled.clientHeight, `viewport filled after rewrite: ${JSON.stringify(filled)}`);
    assert.ok(olderRequests.length >= 1, "auto-fill requested older history without a reader gesture");
    assert.ok(filled.textLength > 200, "the filled viewport shows real rows, not an empty screen");
    assert.ok(filled.supervisionRows >= 1, "the single folded supervision row stays painted");
    assert.equal(filled.loadingEarlier, false, "auto-fill settled without a stuck loading label");
    await page.screenshot({ path: join(output, `${theme}-after-fill.png`) });
    results.screenshots.push(`${theme}-after-fill.png`);
    results.checks.push({ name: `${theme} auto-fills after the 36th segment rewrite`, detail: { ...filled, olderRequests: olderRequests.length } });

    // Live streaming pushes keep the viewport filled.
    for (const suffix of ["", " Checking the first older page.", " Checking the second older page."]) {
      socket.send(JSON.stringify({ type: "delta", machine_id: MID, session_id: SID, text: streamingText + suffix }));
      await page.waitForTimeout(120);
      const during = await geometry();
      assert.ok(during.scrollHeight >= during.clientHeight, `viewport stays filled during streaming: ${JSON.stringify(during)}`);
      assert.ok(during.textLength > 200, "streaming pushes never blank the timeline");
    }
    await page.screenshot({ path: join(output, `${theme}-during-stream.png`) });
    results.screenshots.push(`${theme}-during-stream.png`);
    results.checks.push({ name: `${theme} stays filled during live streaming pushes`, detail: await geometry() });

    // Scrolling up pages older history smoothly without trapping the reader on an empty screen.
    const beforeScroll = olderRequests.length;
    const box = await page.locator(CHAT).boundingBox();
    assert.ok(box, "chat scroller box");
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    for (let step = 0; step < 10; step++) {
      await page.mouse.wheel(0, -1200);
      await page.waitForTimeout(120);
      if (olderRequests.length > beforeScroll) break;
    }
    for (let waited = 0; waited < 30 && olderRequests.length <= beforeScroll; waited++) {
      await page.mouse.wheel(0, -1200);
      await page.waitForTimeout(150);
    }
    await page.waitForTimeout(500);
    const afterScroll = await geometry();
    assert.ok(afterScroll.scrollHeight >= afterScroll.clientHeight, `viewport stays filled after scrolling up: ${JSON.stringify(afterScroll)}`);
    assert.ok(afterScroll.textLength > 200, "scrolling up keeps rendered rows");
    assert.ok(olderRequests.length > beforeScroll, "scrolling up pages older history before hitting the ceiling");
    assert.equal(afterScroll.loadingEarlier, false, "scroll-up settled without a stuck loading label");
    await page.screenshot({ path: join(output, `${theme}-after-scroll-up.png`) });
    results.screenshots.push(`${theme}-after-scroll-up.png`);
    results.checks.push({ name: `${theme} scrolls up without an empty trap`, detail: { ...afterScroll, olderRequests: olderRequests.length } });
    assert.deepEqual(errors, [], "no page errors");
  } finally {
    await context.close();
  }
}

try {
  browser = await chromium.launch(executable ? { executablePath: executable, headless: true, args: ["--no-sandbox"] } : { headless: true, args: ["--no-sandbox"] });
  for (const theme of ["light", "dark"]) await run(theme);
  results.status = "pass";
} catch (error) {
  results.status = results.status === "timeout" ? "timeout" : "fail";
  results.errors.push(error.stack ?? String(error));
  process.exitCode = 1;
} finally {
  clearTimeout(deadline);
  await browser?.close();
  await writeFile(join(output, "results.json"), JSON.stringify(results, null, 2) + "\n");
  console.log(`${results.status.toUpperCase()} chat-viewport-fill: ${results.checks.length} checks`);
  for (const error of results.errors) console.error(error);
}
