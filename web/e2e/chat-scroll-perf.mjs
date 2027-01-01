// Deterministic high-load scroll smoothness and main-thread performance guard for the chat transcript:
// the real app against a synthetic hub, under CPU throttling, with zero external requests.
// node web/e2e/chat-scroll-perf.mjs <web origin> <artifact-directory> [--cpu-rate <x>] [--turns <n>] [--chromium <executable>]
//   [--max-long-task <ms>] [--max-tbt <ms>] [--max-frame-p95 <ms>] [--max-redundant-ro <n>] [--open-ms <ms>]
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name, fallback) => { const i = args.indexOf(name); return i < 0 ? fallback : args[i + 1]; };
const origin = args[0]?.replace(/\/$/, "");
const output = args[1];
if (!origin || !output || output.startsWith("--")) {
  console.error("usage: node web/e2e/chat-scroll-perf.mjs <web origin> <artifact-directory> [--cpu-rate <x>] [--turns <n>] [--chromium <executable>] [--max-long-task <ms>] [--max-tbt <ms>] [--max-frame-p95 <ms>] [--max-redundant-ro <n>] [--open-ms <ms>]");
  process.exit(2);
}
mkdirSync(output, { recursive: true });

const CPU_RATE = Number(flag("--cpu-rate", 4));
const TURNS = Number(flag("--turns", 210));
// Per-scenario ceilings under CPU throttling. Open pays the app's first parse and render; the scroll scenarios bound
// sustained jank and stalls. Each ceiling can be overridden with --max-long-task, --max-tbt or --max-frame-p95.
const BUDGETS = {
  open: { longTask: Number(flag("--max-long-task", 3500)), tbt: Number(flag("--max-tbt", 16000)), frameP95: Number(flag("--max-frame-p95", 2200)) },
  wheel: { longTask: Number(flag("--max-long-task", 1000)), tbt: Number(flag("--max-tbt", 6000)), frameP95: Number(flag("--max-frame-p95", 1000)) },
  drag: { longTask: Number(flag("--max-long-task", 1500)), tbt: Number(flag("--max-tbt", 8000)), frameP95: Number(flag("--max-frame-p95", 3000)) },
  stream: { longTask: Number(flag("--max-long-task", 2000)), tbt: Number(flag("--max-tbt", 15000)), frameP95: Number(flag("--max-frame-p95", 1600)) },
};
const MAX_REDUNDANT_RO = Number(flag("--max-redundant-ro", 0));
const OPEN_MS = Number(flag("--open-ms", 30000));
const SETTLE_MS = Number(flag("--settle-ms", 1000));
const WHEEL_STEPS = Number(flag("--wheel-steps", 32));
const WHEEL_DELTA = Number(flag("--wheel-delta", 480));
const STREAM_STEPS = Number(flag("--stream-steps", 16));
const STREAM_MS = Number(flag("--stream-ms", 6000));
const DRAG_STEPS = Number(flag("--drag-steps", 16));
const DRAG_DISTANCE = Number(flag("--drag-distance", 48));
const ONLY = (flag("--only", "") || "").split(",").filter(Boolean);

const MID = "demo";
const SID = "main-chat";
const CHAT = "[data-chat-scroll]";
const RAIL = "[data-nav-rail]";
const AT = Date.parse("2026-11-01T10:00:00Z");
const ts = (seq) => new Date(AT + seq * 1000).toISOString();

// Invented text shaped like a working conversation: tables, code blocks and long prose, plus folded supervision rows.
function markdown(t, wide) {
  const tableRows = wide ? 10 : 5;
  const codeLines = wide ? 22 : 10;
  const paragraphs = wide ? 4 : 2;
  const table = [
    "| step | result | notes |",
    "|---|---|---|",
    ...Array.from({ length: tableRows }, (_, k) => `| check ${k + 1} | ok | fix/${1000 + t}-${k} passed |`),
  ].join("\n");
  const code = ["```ts", ...Array.from({ length: codeLines }, (_, k) => `const result${k} = await verify("fix/${1000 + t}-${k}");`), "```"].join("\n");
  const prose = Array.from({ length: paragraphs }, (_, k) => `Paragraph ${k + 1} of turn ${t + 1}: the transcript keeps its place while rows recycle through the virtual window.`).join("\n\n");
  return `Answer ${t + 1}:\n\n${prose}\n\n${table}\n\n${code}`;
}

function conversation(turns) {
  const items = [];
  let seq = 1;
  for (let t = 0; t < turns; t++) {
    const uSeq = seq++;
    items.push({ id: `u${t}#0`, seq: uSeq, ts: ts(uSeq), role: "user", kind: "text", text: `Turn ${t + 1}: check fix/${1000 + t}-attendance-followups and report the scroll result.`, client_msg_id: `m${t}` });
    if (t === 0) {
      // An unfinished subagent keeps the live window from trimming to its newest 128 items when deltas arrive.
      const call = "task0";
      const s = seq;
      seq += 2;
      items.push({ id: `${call}#u`, seq: s, ts: ts(s), role: "assistant", kind: "tool_use", tool_name: "Task", tool_use_id: call, tool_input: { description: "Example part", prompt: "Check the example." } });
      items.push({ id: `${call}#r`, seq: s + 1, ts: ts(s + 1), role: "user", kind: "tool_result", tool_use_id: call, text: "Async agent launched successfully." });
    }
    if (t % 4 === 0) {
      // Folded supervision stretch: a long run of background work folded into one compact row.
      const from = seq;
      const through = seq + 23;
      items.push({ id: `fold-${t}#0`, seq: from, ts: ts(from), role: "assistant", kind: "fold", fold: { through_seq: through, items: 24, tools: 12, supervision_user: true } });
      seq = through + 1;
    } else {
      for (let k = 0; k < 6; k++) {
        const call = `c${seq}`;
        const s = seq;
        seq += 2;
        items.push({
          id: `${call}#u`, seq: s, ts: ts(s), role: "assistant", kind: "tool_use", tool_name: k % 2 ? "Read" : "Bash", tool_use_id: call,
          tool_input: k % 2 ? { file_path: `example/file-${t}-${k}.ts` } : { command: `git log --oneline fix/${1000 + t}-attendance-followups` },
        });
        items.push({ id: `${call}#r`, seq: s + 1, ts: ts(s + 1), role: "user", kind: "tool_result", tool_use_id: call, text: `${call} example/payments-service-internal ok\n`.repeat(6) });
      }
    }
    const aSeq = seq++;
    items.push({ id: `a${t}#0`, seq: aSeq, ts: ts(aSeq), role: "assistant", kind: "text", text: markdown(t, t % 7 === 0) });
  }
  return items;
}

const ITEMS = conversation(TURNS);
const USER_INPUTS = ITEMS.filter((item) => item.role === "user" && item.kind === "text").map((item) => ({ id: item.id, seq: item.seq }));
const SESSION = {
  machine_id: MID, session_id: SID, title: "Persona", cwd: "/tmp/example", started_by_persona: true, assistant: true,
  state: "working", status: "working", updated_at: ts(ITEMS.at(-1).seq), state_since: ts(ITEMS.at(-1).seq),
  capabilities: { send: true, interrupt: true, approve: true },
};
const MACHINE = { id: MID, name: "Example computer", online: true, os: "linux" };
const LAST_TEXT = `Answer ${TURNS}:`;
const STREAM_REPLY = `## Branches\n\n${Array.from({ length: 240 }, (_, i) => `- fix/${2000 + i}-attendance-followups is pushed`).join("\n")}\n`;

const results = { origin, cpuRate: CPU_RATE, turns: TURNS, items: ITEMS.length, userInputs: USER_INPUTS.length, scenarios: [], errors: [], status: "running" };
const finish = (status) => {
  results.status = status;
  writeFileSync(join(output, "results.json"), JSON.stringify(results, null, 2) + "\n");
  const worst = Math.max(0, ...results.scenarios.map((s) => s.metrics.maxLongTask ?? 0));
  console.log(`${status.toUpperCase()} chat-scroll-perf: longest task ${worst} ms; ${results.scenarios.map((s) => `${s.name} ${s.verdict}`).join(", ")}`);
};
const watchdog = setTimeout(() => { finish("timeout"); process.exit(124); }, 9 * 60_000);

const round = (value, digits = 1) => Math.round(value * 10 ** digits) / 10 ** digits;
const percentile = (values, q) => {
  if (!values.length) return 0;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))];
};
function summarize(snapshot) {
  const durations = snapshot.longTasks.map((entry) => entry.duration);
  const maxLongTask = durations.length ? Math.max(...durations) : 0;
  const tbt = durations.reduce((sum, duration) => sum + Math.max(0, duration - 50), 0);
  const gaps = [];
  for (let i = 1; i < snapshot.frames.length; i++) gaps.push({ gap: snapshot.frames[i] - snapshot.frames[i - 1], at: snapshot.frames[i] - snapshot.frames[0] });
  const slowestFrames = [...gaps].sort((a, b) => b.gap - a.gap).slice(0, 5).map((entry) => ({ gap: round(entry.gap), at: round(entry.at) }));
  const values = gaps.map((entry) => entry.gap);
  const ro = snapshot.ro;
  return {
    longTasks: durations.length,
    maxLongTask: round(maxLongTask),
    tbt: round(tbt),
    frames: values.length + 1,
    frameP50: round(percentile(values, 0.5)),
    frameP95: round(percentile(values, 0.95)),
    frameMax: round(values.length ? Math.max(...values) : 0),
    slowestFrames,
    ro: {
      rowObserve: ro.rowObserve,
      rowUnobserve: ro.rowUnobserve,
      rowRedundantObserve: ro.rowRedundantObserve,
      rowRedundantUnobserve: ro.rowRedundantUnobserve,
      redundant: ro.rowRedundantObserve + ro.rowRedundantUnobserve,
    },
  };
}
// Scroll samples whose scrollTop moves against the sweep direction by more than the tolerance.
function backwardJumps(samples, direction, tolerance = 2) {
  let count = 0;
  let worst = 0;
  const details = [];
  for (let i = 1; i < samples.length; i++) {
    const delta = samples[i].top - samples[i - 1].top;
    if ((direction > 0 && delta < -tolerance) || (direction < 0 && delta > tolerance)) {
      count++;
      worst = direction > 0 ? Math.min(worst, delta) : Math.max(worst, delta);
      if (details.length < 5) details.push({ from: round(samples[i - 1].top), to: round(samples[i].top), delta: round(delta), at: round(samples[i].t - samples[0].t) });
    }
  }
  return { count, worst: round(worst), details };
}
function budgetFailures(name, metrics) {
  const budget = BUDGETS[name];
  const failures = [];
  if (metrics.maxLongTask > budget.longTask) failures.push(`max long task ${metrics.maxLongTask} ms (> ${budget.longTask} ms)`);
  if (metrics.tbt > budget.tbt) failures.push(`TBT ${metrics.tbt} ms (> ${budget.tbt} ms)`);
  if (metrics.frameP95 > budget.frameP95) failures.push(`frame p95 ${metrics.frameP95} ms (> ${budget.frameP95} ms)`);
  if (metrics.ro.redundant > MAX_REDUNDANT_RO) failures.push(`redundant ResizeObserver re-subscriptions ${metrics.ro.redundant} (> ${MAX_REDUNDANT_RO})`);
  return failures;
}

const scrollDistance = (samples) => (samples.length < 2 ? 0 : round(samples[samples.length - 1].top - samples[0].top));

async function openScenario(browser, name, { streaming = false } = {}) {
  const context = await browser.newContext({ viewport: { width: 1600, height: 900 }, locale: "en-US", colorScheme: "light", reducedMotion: "no-preference", serviceWorkers: "block" });
  const outside = [];
  context.on("request", (request) => {
    if (!request.url().startsWith(origin) && !/^(data|blob):/.test(request.url())) outside.push(request.url());
  });
  await context.addInitScript(() => {
    localStorage.setItem("persona.token", "synthetic-token");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", "light");
    const blankRo = () => ({ observe: 0, unobserve: 0, rowObserve: 0, rowUnobserve: 0, rowRedundantObserve: 0, rowRedundantUnobserve: 0 });
    const perf = window.__perf = {
      longTasks: [], frames: [], scrollSamples: [], ro: blankRo(), recordFrames: true, sampling: false,
      reset() { this.longTasks = []; this.frames = []; this.scrollSamples = []; this.ro = blankRo(); },
    };
    new PerformanceObserver((list) => { for (const entry of list.getEntries()) perf.longTasks.push({ start: Math.round(entry.startTime), duration: Math.round(entry.duration) }); }).observe({ type: "longtask", buffered: true });
    const frameLoop = (time) => {
      if (perf.recordFrames) {
        perf.frames.push(time);
        if (perf.frames.length > 12000) perf.frames.shift();
      }
      if (perf.sampling) {
        const scroller = document.querySelector("[data-chat-scroll]");
        perf.scrollSamples.push({ t: time, top: scroller ? scroller.scrollTop : 0 });
      }
      requestAnimationFrame(frameLoop);
    };
    requestAnimationFrame(frameLoop);
    // Track ResizeObserver subscriptions of virtual transcript rows: re-observing or unobserving a row that is still
    // mounted is the subscription churn the smooth-scroll path must not cause.
    const NativeRO = window.ResizeObserver;
    if (NativeRO) {
      const seen = new WeakSet();
      const pending = new Map();
      const isVirtualRow = (el) => el instanceof Element && (el.hasAttribute("data-virtual-row") || Boolean(el.closest && el.closest("[data-virtual-transcript]")));
      const checkPending = () => {
        for (const [el, count] of pending) {
          if (el.isConnected && el.closest && el.closest("[data-virtual-transcript]")) perf.ro.rowRedundantUnobserve += count;
        }
        pending.clear();
      };
      window.ResizeObserver = class TrackedResizeObserver {
        constructor(callback) { this.inner = new NativeRO(callback); }
        observe(el, options) {
          perf.ro.observe++;
          if (isVirtualRow(el)) {
            perf.ro.rowObserve++;
            if (seen.has(el) && el.isConnected) perf.ro.rowRedundantObserve++;
            seen.add(el);
          }
          this.inner.observe(el, options);
        }
        unobserve(el) {
          perf.ro.unobserve++;
          if (isVirtualRow(el)) {
            perf.ro.rowUnobserve++;
            if (el.isConnected) {
              pending.set(el, (pending.get(el) ?? 0) + 1);
              if (pending.size === 1) queueMicrotask(checkPending);
            }
          }
          this.inner.unobserve(el);
        }
        disconnect() { this.inner.disconnect(); }
      };
    }
  });
  await context.route((url) => !url.href.startsWith(origin), (route) => route.abort());
  await context.route("**/api/v1/**", async (route) => {
    const url = new URL(route.request().url());
    const p = url.pathname.replace(/^.*\/api\/v1/, "");
    if (route.request().method() !== "GET") return route.fulfill({ json: { ok: true } });
    let body = {};
    if (p === "/machines") body = { machines: [MACHINE] };
    else if (p === "/sessions") body = { sessions: [SESSION], total: 1, has_more: false };
    else if (p === "/interactions") body = { interactions: [] };
    else if (p === "/assistant") body = { machine_id: MID, main: SID, conversations: [SESSION], tasks: [], memory: [] };
    else if (p.endsWith("/feed")) body = { items: [], plans: {}, task_cards: [] };
    else if (p === "/todos") body = { todos: [] };
    else if (p === "/extensions") body = { extensions: [] };
    else if (p === "/managers") body = { managers: [] };
    else if (p === `/sessions/${MID}/${SID}/items`) {
      if (url.searchParams.get("user_inputs") === "1") body = { total: USER_INPUTS.length, history: "perf-fixture", inputs: USER_INPUTS };
      else if (url.searchParams.has("before_seq") || url.searchParams.has("after_seq")) body = { items: [], history: "perf-fixture", has_more: false };
      else body = { items: ITEMS, history: "perf-fixture", from_seq: 0, to_seq: ITEMS.at(-1).seq, has_more: false };
    } else if (p === `/sessions/${MID}/${SID}` || p === `/sessions/${MID}/${SID}/info`) body = p.endsWith("/info") ? SESSION : { session: SESSION };
    await route.fulfill({ contentType: "application/json", body: JSON.stringify(body) });
  });
  let socket;
  await context.routeWebSocket((url) => url.pathname.endsWith("/api/v1/ws"), (ws) => {
    socket = ws;
    ws.send(JSON.stringify({ type: "hello", server_version: "synthetic", hub_name: "Example hub", features: [] }));
    ws.send(JSON.stringify({ type: "machines", machines: [MACHINE] }));
    ws.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: [SESSION] }));
    ws.onMessage((raw) => { if (JSON.parse(String(raw)).type === "app_ping") ws.send(JSON.stringify({ type: "pong" })); });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  const cdp = await context.newCDPSession(page);
  if (CPU_RATE > 1) await cdp.send("Emulation.setCPUThrottlingRate", { rate: CPU_RATE });
  const started = Date.now();
  await page.goto(`${origin}/persona/${SID}`);
  await page.waitForFunction(({ chat, rail, turns }) => {
    const scroller = document.querySelector(chat);
    const virtual = scroller?.querySelector("[data-virtual-transcript]");
    if (!virtual || Number(virtual.dataset.virtualCount ?? 0) < Math.max(24, Math.min(turns, 200))) return false;
    if (!document.querySelector(`${rail} button[data-tick]`)) return false;
    if (scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight > 4) return false;
    return scroller.textContent.includes("Answer ");
  }, { chat: CHAT, rail: RAIL, turns: TURNS }, { timeout: OPEN_MS, polling: 100 });
  const drawnAfter = Date.now() - started;
  await page.waitForTimeout(SETTLE_MS);
  const dom = await page.evaluate(({ chat, rail }) => {
    const scroller = document.querySelector(chat);
    const virtual = scroller.querySelector("[data-virtual-transcript]");
    return {
      totalElements: document.querySelectorAll("*").length,
      chatElements: scroller.querySelectorAll("*").length,
      virtualCount: Number(virtual?.dataset.virtualCount ?? 0),
      virtualMounted: Number(virtual?.dataset.virtualMounted ?? 0),
      navTicks: document.querySelectorAll(`${rail} button[data-tick]`).length,
      navTotal: Number(document.querySelector(rail)?.dataset.navTotal ?? 0),
      scrollHeight: scroller.scrollHeight,
      clientHeight: scroller.clientHeight,
      gutter: scroller.offsetWidth - scroller.clientWidth,
    };
  }, { chat: CHAT, rail: RAIL });
  return { context, page, errors, outside, drawnAfter, dom, cdp, getSocket: () => socket };
}

const perfSnapshot = (page) => page.evaluate(() => ({
  longTasks: window.__perf.longTasks,
  frames: window.__perf.frames,
  scrollSamples: window.__perf.scrollSamples,
  ro: window.__perf.ro,
}));
const perfReset = (page, { recordFrames = true } = {}) => page.evaluate((record) => {
  window.__perf.reset();
  window.__perf.recordFrames = record;
  window.__perf.sampling = false;
}, recordFrames);
const mark = (page) => page.evaluate(() => performance.now());
const samplesBetween = (samples, from, to) => samples.filter((sample) => sample.t >= from && sample.t <= to);

async function scenarioOpen(browser) {
  const session = await openScenario(browser, "open");
  try {
    const snapshot = await perfSnapshot(session.page);
    const metrics = summarize(snapshot);
    const failures = [];
    if (session.errors.length) failures.push(`page errors: ${session.errors[0]}`);
    if (session.outside.length) failures.push(`requests left the origin: ${session.outside[0]}`);
    if (ITEMS.length < 2000) failures.push(`fixture has ${ITEMS.length} items (< 2000)`);
    if (TURNS < 200) failures.push(`fixture has ${TURNS} turns (< 200)`);
    if (session.dom.virtualCount < Math.min(TURNS, 200)) failures.push(`virtual count ${session.dom.virtualCount} below ${TURNS}`);
    if (session.dom.navTicks < 70) failures.push(`nav rail shows ${session.dom.navTicks} ticks (< 70)`);
    if (session.drawnAfter > OPEN_MS) failures.push(`open took ${session.drawnAfter} ms (> ${OPEN_MS} ms)`);
    failures.push(...budgetFailures("open", metrics));
    return { name: "open", verdict: failures.length ? "fail" : "pass", failures, budget: BUDGETS.open, metrics: { ...metrics, openMs: session.drawnAfter, ...session.dom }, errors: session.errors, outside: session.outside.slice(0, 5) };
  } finally { await session.context.close(); }
}

async function moveToChatCenter(page) {
  const box = await page.locator(CHAT).boundingBox();
  if (!box) throw new Error("the chat scroller has no box");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
}

async function wheelSweep(page, direction, steps = WHEEL_STEPS) {
  const from = await mark(page);
  for (let step = 0; step < steps; step++) {
    await page.mouse.wheel(0, direction * WHEEL_DELTA);
    await page.waitForTimeout(16);
  }
  await page.waitForTimeout(120);
  const to = await mark(page);
  return { from, to };
}

// One unmeasured sweep populates the row-height cache; the measured sweeps then revisit the same rows, so a
// scrollTop move is a real jump and not the first-measure anchor compensation that keeps reading position steady.
async function warmUpSweeps(page, steps = WHEEL_STEPS + 2) {
  await wheelSweep(page, -1, steps);
  await wheelSweep(page, 1, steps);
  await page.waitForTimeout(200);
}

async function scenarioWheel(browser) {
  const session = await openScenario(browser, "wheel");
  try {
    await moveToChatCenter(session.page);
    await warmUpSweeps(session.page);
    await perfReset(session.page);
    await session.page.evaluate(() => { window.__perf.sampling = true; });
    const up = await wheelSweep(session.page, -1);
    const down = await wheelSweep(session.page, 1);
    await session.page.evaluate(() => { window.__perf.sampling = false; });
    const snapshot = await perfSnapshot(session.page);
    const metrics = summarize(snapshot);
    const upSamples = samplesBetween(snapshot.scrollSamples, up.from, up.to);
    const downSamples = samplesBetween(snapshot.scrollSamples, down.from, down.to);
    const upJump = backwardJumps(upSamples, -1);
    const downJump = backwardJumps(downSamples, 1);
    const upTravel = scrollDistance(upSamples);
    const downTravel = scrollDistance(downSamples);
    const failures = [];
    if (session.errors.length) failures.push(`page errors: ${session.errors[0]}`);
    if (session.outside.length) failures.push(`requests left the origin: ${session.outside[0]}`);
    if (upTravel > -100) failures.push(`wheel up sweep moved only ${upTravel} px`);
    if (downTravel < 100) failures.push(`wheel down sweep moved only ${downTravel} px`);
    if (upJump.count) failures.push(`wheel up sweep jumped backward ${upJump.count} times (worst ${upJump.worst} px)`);
    if (downJump.count) failures.push(`wheel down sweep jumped backward ${downJump.count} times (worst ${downJump.worst} px)`);
    failures.push(...budgetFailures("wheel", metrics));
    return {
      name: "wheel", verdict: failures.length ? "fail" : "pass", failures, budget: BUDGETS.wheel,
      metrics: { ...metrics, upTravel, downTravel, upBackwardJumps: upJump.count, downBackwardJumps: downJump.count, upWorstJump: upJump.worst, downWorstJump: downJump.worst, upJumpDetails: upJump.details, downJumpDetails: downJump.details },
      errors: session.errors, outside: session.outside.slice(0, 5),
    };
  } finally { await session.context.close(); }
}

async function dragLeg(page, x, fromY, toY, steps) {
  for (let step = 1; step <= steps; step++) {
    await page.mouse.move(x, fromY + ((toY - fromY) * step) / steps);
    await page.waitForTimeout(12);
  }
}

async function scenarioDrag(browser) {
  const session = await openScenario(browser, "drag");
  const { page } = session;
  try {
    // Start in the middle so the native thumb has room to travel both ways.
    await page.evaluate((chat) => {
      const scroller = document.querySelector(chat);
      scroller.scrollTop = Math.round((scroller.scrollHeight - scroller.clientHeight) / 2);
      scroller.dispatchEvent(new Event("scroll"));
    }, CHAT);
    await page.waitForTimeout(600);
    const geometryOf = () => page.evaluate((chat) => {
      const scroller = document.querySelector(chat);
      const rect = scroller.getBoundingClientRect();
      const gutter = scroller.offsetWidth - scroller.clientWidth;
      return { left: rect.left, top: rect.top, right: rect.right, height: scroller.clientHeight, gutter, scrollHeight: scroller.scrollHeight, scrollTop: scroller.scrollTop };
    }, CHAT);
    let geometry = await geometryOf();
    const thumbOf = (g) => {
      const thumbHeight = Math.max(20, g.height * g.height / g.scrollHeight);
      const range = Math.max(1, g.scrollHeight - g.height);
      const progress = Math.min(1, Math.max(0, g.scrollTop / range));
      return { thumbHeight, y: g.top + thumbHeight / 2 + progress * (g.height - thumbHeight) };
    };
    if (geometry.gutter <= 0) {
      return { name: "drag", verdict: "fail", failures: ["the chat scroller has no native scrollbar gutter to drag"], metrics: { ...summarize(await perfSnapshot(page)), geometry }, errors: session.errors, outside: [] };
    }
    const x = geometry.right - Math.max(geometry.gutter / 2, 2);
    // Warm-up drag over the same legs fills the height cache without measuring.
    let thumb = thumbOf(geometry);
    await page.mouse.move(x, thumb.y);
    await page.mouse.down();
    await dragLeg(page, x, thumb.y, thumb.y - DRAG_DISTANCE, DRAG_STEPS);
    await dragLeg(page, x, thumb.y - DRAG_DISTANCE, thumb.y + DRAG_DISTANCE, DRAG_STEPS);
    await page.mouse.up();
    await page.waitForTimeout(400);

    geometry = await geometryOf();
    thumb = thumbOf(geometry);
    await perfReset(page);
    await page.mouse.move(x, thumb.y);
    await page.mouse.down();
    await page.evaluate(() => { window.__perf.sampling = true; });
    const upFrom = await mark(page);
    await dragLeg(page, x, thumb.y, thumb.y - DRAG_DISTANCE, DRAG_STEPS);
    await page.waitForTimeout(120);
    const upTo = await mark(page);
    const downFrom = upTo;
    await dragLeg(page, x, thumb.y - DRAG_DISTANCE, thumb.y + DRAG_DISTANCE, DRAG_STEPS);
    await page.waitForTimeout(120);
    const downTo = await mark(page);
    await page.evaluate(() => { window.__perf.sampling = false; });
    await page.mouse.up();
    const snapshot = await perfSnapshot(page);
    const metrics = summarize(snapshot);
    const upSamples = samplesBetween(snapshot.scrollSamples, upFrom, upTo);
    const downSamples = samplesBetween(snapshot.scrollSamples, downFrom, downTo);
    const upJump = backwardJumps(upSamples, -1);
    const downJump = backwardJumps(downSamples, 1);
    const upTravel = scrollDistance(upSamples);
    const downTravel = scrollDistance(downSamples);
    const failures = [];
    const thumbHeight = thumb.thumbHeight;
    if (session.errors.length) failures.push(`page errors: ${session.errors[0]}`);
    if (session.outside.length) failures.push(`requests left the origin: ${session.outside[0]}`);
    if (upTravel > -100) failures.push(`thumb drag up moved only ${upTravel} px`);
    if (downTravel < 100) failures.push(`thumb drag down moved only ${downTravel} px`);
    if (upJump.count) failures.push(`thumb drag up jumped backward ${upJump.count} times (worst ${upJump.worst} px)`);
    if (downJump.count) failures.push(`thumb drag down jumped backward ${downJump.count} times (worst ${downJump.worst} px)`);
    failures.push(...budgetFailures("drag", metrics));
    return {
      name: "drag", verdict: failures.length ? "fail" : "pass", failures, budget: BUDGETS.drag,
      metrics: { ...metrics, upTravel, downTravel, upBackwardJumps: upJump.count, downBackwardJumps: downJump.count, upWorstJump: upJump.worst, downWorstJump: downJump.worst, upJumpDetails: upJump.details, downJumpDetails: downJump.details, gutter: geometry.gutter, thumbHeight: round(thumbHeight) },
      errors: session.errors, outside: session.outside.slice(0, 5),
    };
  } finally { await session.context.close(); }
}

async function scenarioStream(browser) {
  const session = await openScenario(browser, "stream");
  const { page } = session;
  try {
    await moveToChatCenter(page);
    await warmUpSweeps(page);
    // Leave the end so streaming deltas do not auto-follow while the first upward wheel arrives.
    await page.mouse.wheel(0, -WHEEL_DELTA);
    await page.waitForTimeout(200);
    await perfReset(page);
    const socket = session.getSocket();
    if (!socket) {
      return {
        name: "stream", verdict: "fail", failures: ["stream scenario has no live WebSocket"], budget: BUDGETS.stream, metrics: {},
        errors: session.errors, outside: session.outside.slice(0, 5),
      };
    }
    let seq = ITEMS.at(-1).seq + 1;
    let deltas = 0;
    let pushed = 0;
    let stop = false;
    const streamStarted = Date.now();
    const streaming = (async () => {
      while (!stop && Date.now() - streamStarted < STREAM_MS) {
        deltas++;
        const written = Math.min(STREAM_REPLY.length, deltas * 90);
        socket.send(JSON.stringify({ type: "delta", machine_id: MID, session_id: SID, text: STREAM_REPLY.slice(0, written) }));
        if (deltas % 12 === 0) {
          const call = `live${seq}`;
          const from = seq - 1;
          socket.send(JSON.stringify({ type: "items", machine_id: MID, session_id: SID, history: "perf-fixture", from_seq: from, to_seq: seq, items: [
            { id: `${call}#0`, seq, ts: ts(seq), role: "user", kind: "text", text: "live-stream-item-ok", queued: true },
          ] }));
          seq += 1;
          pushed++;
        }
        await new Promise((done) => setTimeout(done, 60));
      }
    })();
    await page.evaluate(() => { window.__perf.sampling = true; });
    const up = await wheelSweep(page, -1, STREAM_STEPS);
    const down = await wheelSweep(page, 1, STREAM_STEPS);
    stop = true;
    await streaming;
    await page.evaluate(() => { window.__perf.sampling = false; });
    const streamMs = Date.now() - streamStarted;
    const snapshot = await perfSnapshot(page);
    const metrics = summarize(snapshot);
    const upSamples = samplesBetween(snapshot.scrollSamples, up.from, up.to);
    const downSamples = samplesBetween(snapshot.scrollSamples, down.from, down.to);
    const upJump = backwardJumps(upSamples, -1);
    const downJump = backwardJumps(downSamples, 1);
    const upTravel = scrollDistance(upSamples);
    const downTravel = scrollDistance(downSamples);
    // Settle at the newest end so live rows pushed below the streamed reply are mounted when checked.
    await page.evaluate((chat) => {
      const scroller = document.querySelector(chat);
      scroller.scrollTop = scroller.scrollHeight;
      scroller.dispatchEvent(new Event("scroll"));
    }, CHAT);
    await page.waitForTimeout(400);
    const streamState = await page.evaluate(() => {
      const text = document.querySelector("[data-chat-scroll]")?.textContent ?? "";
      return {
        hasStreamText: text.includes("attendance-followups is pushed"),
        hasLiveItem: text.includes("live-stream-item-ok"),
        virtualCount: Number(document.querySelector("[data-virtual-transcript]")?.dataset.virtualCount ?? 0),
      };
    });
    const failures = [];
    if (session.errors.length) failures.push(`page errors: ${session.errors[0]}`);
    if (session.outside.length) failures.push(`requests left the origin: ${session.outside[0]}`);
    if (deltas < 20) failures.push(`stream sent only ${deltas} deltas`);
    if (pushed < 1) failures.push("stream pushed no live items");
    if (!streamState.hasStreamText) failures.push("streamed reply text never appeared in the transcript");
    if (!streamState.hasLiveItem) failures.push("pushed live item never appeared in the transcript");
    if (upTravel > -100) failures.push(`wheel up sweep during streaming moved only ${upTravel} px`);
    if (downTravel < 100) failures.push(`wheel down sweep during streaming moved only ${downTravel} px`);
    if (upJump.count) failures.push(`wheel up sweep during streaming jumped backward ${upJump.count} times (worst ${upJump.worst} px)`);
    if (downJump.count) failures.push(`wheel down sweep during streaming jumped backward ${downJump.count} times (worst ${downJump.worst} px)`);
    failures.push(...budgetFailures("stream", metrics));
    return {
      name: "stream", verdict: failures.length ? "fail" : "pass", failures, budget: BUDGETS.stream,
      metrics: {
        ...metrics, deltas, liveItems: pushed, streamMs, hasStreamText: streamState.hasStreamText, hasLiveItem: streamState.hasLiveItem, virtualCountAfter: streamState.virtualCount,
        upTravel, downTravel, upBackwardJumps: upJump.count, downBackwardJumps: downJump.count, upWorstJump: upJump.worst, downWorstJump: downJump.worst,
        upJumpDetails: upJump.details, downJumpDetails: downJump.details,
      },
      errors: session.errors, outside: session.outside.slice(0, 5),
    };
  } finally { await session.context.close(); }
}

let browser;
try {
  browser = await chromium.launch({
    executablePath: flag("--chromium") ?? process.env.PERSONA_E2E_CHROMIUM ?? chromium.executablePath(),
    // Classic scrollbars keep a native thumb to drag, as on a desktop with always-visible scrollbars.
    args: ["--no-sandbox", "--no-proxy-server", "--disable-features=OverlayScrollbar"],
    ignoreDefaultArgs: ["--hide-scrollbars"],
  });
  for (const run of [scenarioOpen, scenarioWheel, scenarioDrag, scenarioStream]) {
    if (ONLY.length && !ONLY.includes(run.name.replace(/^scenario/, "").toLowerCase())) continue;
    const row = await run(browser);
    results.scenarios.push(row);
    console.log(JSON.stringify({ name: row.name, verdict: row.verdict, failures: row.failures, metrics: row.metrics }));
  }
  finish(results.scenarios.every((row) => row.verdict === "pass") ? "pass" : "fail");
  if (results.scenarios.some((row) => row.verdict !== "pass")) process.exitCode = 1;
} catch (error) {
  results.errors.push(String(error?.stack ?? error));
  finish("fail");
  process.exitCode = 1;
} finally {
  clearTimeout(watchdog);
  await browser?.close();
}
