// Energy profile of the web client: the real build against a synthetic hub, four scenarios measured over CDP.
// node web/e2e/energy-profile.mjs <dist directory> <artifact-directory> [--compare <second dist directory>] [--secs <n>]
//   [--only idle,away,stream,hidden,blur,scroll]
//   [--chromium <executable>] [--runs <n>] [--attribute]
// Build the dist with readable names for attribution: npx vite build --minify false --sourcemap --outDir <dist directory>
// With --compare, each scenario's runs alternate between the two builds in ABBA order so a busy machine and the run
// order weigh on both alike; results.json holds both and compare.md the table. CPU figures are thread and process CPU time, which a
// loaded machine inflates less than wall time.
import { createServer } from "node:http";
import { existsSync, mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { extname, join, normalize } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name, fallback) => { const i = args.indexOf(name); return i < 0 ? fallback : args[i + 1]; };
const dist = args[0];
const output = args[1];
if (!dist || !output || output.startsWith("--") || !existsSync(join(dist, "index.html"))) {
  console.error("usage: node web/e2e/energy-profile.mjs <dist directory> <artifact-directory> [--secs <n>] [--only idle,away,stream,hidden,blur,scroll] [--runs <n>] [--away-wait <s>] [--attribute] [--theme dark|light] [--screenshot] [--chromium <executable>]");
  process.exit(2);
}
mkdirSync(output, { recursive: true });
const SECS = Number(flag("--secs", 20));
const RUNS = Number(flag("--runs", 1));
const THEME = flag("--theme", "dark");
const AWAY_WAIT = Number(flag("--away-wait", 75));
const ATTRIBUTE = args.includes("--attribute");
const ONLY = (flag("--only", "") || "").split(",").filter(Boolean);

const COMPARE = flag("--compare");
// ---- static server: the build under any route, as the hub serves it ----
const TYPES = { ".html": "text/html", ".js": "text/javascript", ".mjs": "text/javascript", ".css": "text/css", ".json": "application/json", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".wasm": "application/wasm", ".map": "application/json", ".webmanifest": "application/manifest+json" };
function resolveFile(pathname, root = dist) {
  const parts = normalize(decodeURIComponent(pathname)).split("/").filter((p) => p && p !== "..");
  for (let i = 0; i < parts.length; i++) {
    const file = join(root, ...parts.slice(i));
    if (existsSync(file) && statSync(file).isFile()) return file;
  }
  return join(root, "index.html");
}
const servers = [];
const sites = new Map(); // origin -> dist
async function serve(root) {
  const server = createServer((req, res) => {
    const file = resolveFile(new URL(req.url, "http://x").pathname, root);
    res.writeHead(200, { "content-type": TYPES[extname(file)] ?? "application/octet-stream", "cache-control": "no-store" });
    res.end(readFileSync(file));
  });
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  servers.push(server);
  const at = `http://127.0.0.1:${server.address().port}`;
  sites.set(at, root);
  return at;
}
const originA = await serve(dist);
const originB = COMPARE ? await serve(COMPARE) : undefined;

// ---- source maps: readable attribution for trace and profile frames ----
const B64 = Object.fromEntries([..."ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"].map((c, i) => [c, i]));
const maps = new Map();
function sourceMap(url) {
  if (maps.has(url)) return maps.get(url);
  let map = null;
  try {
    const u = new URL(url);
    const file = resolveFile(u.pathname, sites.get(u.origin) ?? dist) + ".map";
    if (existsSync(file)) {
      const raw = JSON.parse(readFileSync(file, "utf8"));
      const lines = [];
      let src = 0, sl = 0, sc = 0;
      for (const line of raw.mappings.split(";")) {
        const segs = [];
        let col = 0;
        for (const seg of line.split(",")) {
          if (!seg) continue;
          const v = [];
          let value = 0, shift = 0;
          for (const ch of seg) {
            const d = B64[ch];
            value += (d & 31) << shift;
            if (d & 32) shift += 5;
            else { v.push(value & 1 ? -(value >> 1) : value >> 1); value = 0; shift = 0; }
          }
          col += v[0];
          if (v.length >= 4) { src += v[1]; sl += v[2]; sc += v[3]; segs.push([col, src, sl]); }
        }
        lines.push(segs);
      }
      map = { sources: raw.sources, lines };
    }
  } catch { map = null; }
  maps.set(url, map);
  return map;
}
function where(url, line, column) {
  if (!url) return "(native)";
  const map = sourceMap(url);
  const segs = map?.lines[line];
  if (segs?.length) {
    let hit = segs[0];
    for (const s of segs) { if (s[0] <= column) hit = s; else break; }
    const source = map.sources[hit[1]].replace(/^(\.\.\/)+/, "").replace(/^.*node_modules\//, "npm:");
    return `${source}:${hit[2] + 1}`;
  }
  return `${url.replace(/^https?:\/\/[^/]+/, "").replace(/^.*\/assets\//, "assets/")}:${line + 1}`;
}
const frameName = (f) => `${f.functionName || "(anonymous)"} ${where(f.url, f.lineNumber, f.columnNumber)}`;
// The first frame that is app code, not the vendored React scheduler or the browser.
function appFrame(stack) {
  if (!stack?.length) return "(no stack)";
  const named = stack.map((f) => ({ f, at: where(f.url, f.lineNumber, f.columnNumber) }));
  const app = named.find((n) => n.at.startsWith("src/")) ?? named[0];
  return `${app.f.functionName || "(anonymous)"} ${app.at}`;
}

// ---- synthetic hub ----
const MID = "demo";
const MAIN = "main-chat";
const OTHER = "agent-1";
const AT = Date.parse("2026-11-01T10:00:00Z");
const ts = (seq) => new Date(AT + seq * 1000).toISOString();
const iso = () => new Date().toISOString();
function conversation(turns, tag) {
  const items = [];
  let seq = 1;
  for (let t = 0; t < turns; t++) {
    const u = seq++;
    items.push({ id: `${tag}u${t}#0`, seq: u, ts: ts(u), role: "user", kind: "text", text: `Turn ${t + 1}: check fix/${1000 + t} and report.`, client_msg_id: `${tag}m${t}` });
    for (let k = 0; k < 3; k++) {
      const call = `${tag}c${seq}`;
      const s = seq;
      seq += 2;
      items.push({ id: `${call}#u`, seq: s, ts: ts(s), role: "assistant", kind: "tool_use", tool_name: k % 2 ? "Read" : "Bash", tool_use_id: call, tool_input: k % 2 ? { file_path: `example/file-${t}-${k}.ts` } : { command: `git log --oneline fix/${1000 + t}` } });
      items.push({ id: `${call}#r`, seq: s + 1, ts: ts(s + 1), role: "user", kind: "tool_result", tool_use_id: call, text: `${call} ok\n`.repeat(4) });
    }
    const a = seq++;
    const code = ["```ts", ...Array.from({ length: 8 }, (_, k) => `const r${k} = await verify("fix/${1000 + t}-${k}");`), "```"].join("\n");
    items.push({ id: `${tag}a${t}#0`, seq: a, ts: ts(a), role: "assistant", kind: "text", text: `Answer ${t + 1}:\n\nThe check passed for fix/${1000 + t}.\n\n| step | result |\n|---|---|\n| build | ok |\n| test | ok |\n\n${code}` });
  }
  return items;
}
const CHATS = { [MAIN]: conversation(120, "m"), [OTHER]: conversation(80, "o") };
const AGENTS = Array.from({ length: 5 }, (_, i) => `agent-${i + 1}`);
const started = new Date(Date.now() - 20 * 60_000).toISOString();
const sessionRow = (sid, extra = {}) => ({
  machine_id: MID, session_id: sid, title: sid === MAIN ? "Persona" : `Example task ${sid.slice(-1)}`, cwd: "/tmp/example",
  started_by_persona: true, assistant: sid === MAIN, agent: "claude", state: "working", status: "working",
  updated_at: iso(), state_since: started, capabilities: { send: true, interrupt: true, approve: true }, ...extra,
});
const sessions = () => [sessionRow(MAIN), ...AGENTS.map((sid) => sessionRow(sid))];
const MACHINE = { id: MID, name: "Example computer", online: true, os: "linux" };

async function openPage(browser, origin, route) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: "en-US", colorScheme: THEME, reducedMotion: "no-preference", serviceWorkers: "block" });
  await context.addInitScript((theme) => {
    localStorage.setItem("persona.token", "synthetic-token");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
    // Hidden-tab emulation: headless Chromium keeps one visible page, so the scenario flips these and dispatches the events.
    let hidden = false;
    Object.defineProperty(Document.prototype, "visibilityState", { configurable: true, get: () => (hidden ? "hidden" : "visible") });
    Object.defineProperty(Document.prototype, "hidden", { configurable: true, get: () => hidden });
    const hasFocus = Document.prototype.hasFocus;
    Document.prototype.hasFocus = function () { return hidden ? false : hasFocus.call(this); };
    window.__energyHide = (value) => {
      hidden = value;
      if (value) { window.dispatchEvent(new Event("blur")); document.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new PageTransitionEvent("pagehide", { persisted: true })); }
      else { window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })); document.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new Event("focus")); }
    };
  }, THEME);
  // --dom-writes: which attributes the page sets and removes, on which elements (costly itself; for finding, not timing).
  if (args.includes("--dom-writes")) await context.addInitScript(() => {
    const counts = (window.__energyWrites = new Map());
    const tag = (el) => `${el.tagName.toLowerCase()}${typeof el.className === "string" && el.className ? "." + el.className.split(/\s+/).slice(0, 2).join(".") : ""}`;
    for (const method of ["setAttribute", "removeAttribute"]) {
      const native = Element.prototype[method];
      Element.prototype[method] = function (name, ...rest) {
        const k = `${method} ${name} on ${tag(this)}`;
        const t0 = performance.now();
        const out = native.call(this, name, ...rest);
        const row = counts.get(k) ?? { n: 0, ms: 0 };
        row.n++; row.ms += performance.now() - t0;
        counts.set(k, row);
        return out;
      };
    }
  });
  // --timer-sources: every repeating timer from page start, with where it was set and how often it fired.
  if (args.includes("--timer-sources")) await context.addInitScript(() => {
    const fires = (window.__energyTimers = new Map());
    const native = window.setInterval;
    window.setInterval = function (fn, ms, ...rest) {
      const at = (new Error().stack ?? "").split("\n").slice(2, 4).map((l) => l.trim().replace(/^at /, "").replace(/\?[^:)]*/, "")).join(" < ");
      const k = `${at} [${ms}ms]`;
      return native.call(this, (...a) => { fires.set(k, (fires.get(k) ?? 0) + 1); return typeof fn === "function" ? fn(...a) : undefined; }, ms, ...rest);
    };
  });
  const requests = [];
  await context.route((url) => !url.href.startsWith(origin), (r) => r.abort());
  await context.route("**/api/v1/**", async (r) => {
    const url = new URL(r.request().url());
    const p = url.pathname.replace(/^.*\/api\/v1/, "");
    requests.push(`${r.request().method()} ${p}`);
    if (r.request().method() !== "GET") return r.fulfill({ json: { ok: true } });
    let body = {};
    const chat = Object.keys(CHATS).find((sid) => p === `/sessions/${MID}/${sid}/items`);
    if (p === "/machines") body = { machines: [MACHINE] };
    else if (p === "/sessions") body = { sessions: sessions(), total: sessions().length, has_more: false };
    else if (p === "/interactions") body = { interactions: [] };
    else if (p === "/assistant") body = { machine_id: MID, main: MAIN, conversations: [sessionRow(MAIN)], tasks: [], memory: [] };
    else if (p.endsWith("/feed")) body = { items: [], plans: {}, task_cards: [] };
    else if (p === "/todos") body = { todos: [] };
    else if (p === "/extensions") body = { extensions: [] };
    else if (p === "/managers") body = { managers: [] };
    else if (chat) {
      const items = CHATS[chat];
      const inputs = items.filter((i) => i.role === "user" && i.kind === "text").map((i) => ({ id: i.id, seq: i.seq }));
      if (url.searchParams.get("user_inputs") === "1") body = { total: inputs.length, history: "energy", inputs };
      else if (url.searchParams.has("before_seq") || url.searchParams.has("after_seq")) body = { items: [], history: "energy", has_more: false };
      else body = { items, history: "energy", from_seq: 0, to_seq: items.at(-1).seq, has_more: false };
    } else {
      const sid = [MAIN, ...AGENTS].find((s) => p === `/sessions/${MID}/${s}` || p === `/sessions/${MID}/${s}/info`);
      if (sid) body = p.endsWith("/info") ? sessionRow(sid) : { session: sessionRow(sid) };
    }
    await r.fulfill({ contentType: "application/json", body: JSON.stringify(body) });
  });
  let socket;
  let frames = 0;
  await context.routeWebSocket((url) => url.pathname.endsWith("/api/v1/ws"), (ws) => {
    socket = ws;
    ws.send(JSON.stringify({ type: "hello", server_version: "synthetic", hub_name: "Example hub", features: [] }));
    ws.send(JSON.stringify({ type: "machines", machines: [MACHINE] }));
    ws.send(JSON.stringify({ type: "sessions", machine_id: MID, sessions: sessions() }));
    ws.onMessage((raw) => { if (JSON.parse(String(raw)).type === "app_ping") ws.send(JSON.stringify({ type: "pong" })); });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  await page.goto(`${origin}${route}`);
  await page.waitForFunction(() => (document.querySelector("[data-chat-scroll]")?.textContent ?? "").includes("Answer "), null, { timeout: 90_000, polling: 200 });
  await page.waitForTimeout(3000);
  const send = (msg) => { if (socket) { frames++; socket.send(JSON.stringify(msg)); } };
  return { context, page, errors, requests, send, frames: () => frames };
}

// Background activity of a fleet with working Agents: one Agent's row changes every two seconds.
function fleetTicker(session, periodMs) {
  let n = 0;
  const timer = setInterval(() => {
    const sid = AGENTS[n++ % AGENTS.length];
    session.send({ type: "session", session: sessionRow(sid, { last_text: `Step ${n}: running the checks`, updated_at: iso() }) });
  }, periodMs);
  return () => clearInterval(timer);
}

const DRIVERS = {
  // A: the page left alone in the foreground while Agents work.
  idle: async (s) => { const stop = fleetTicker(s, 2000); await s.page.waitForTimeout(SECS * 1000); stop(); },
  // A2: the same page after nobody touched it for --away-wait seconds (someone walked away from the laptop).
  away: async (s) => { const stop = fleetTicker(s, 2000); await s.page.waitForTimeout(SECS * 1000); stop(); },
  // C2: the tab still shown but its window unfocused, as beside an editor, with Agents working.
  blur: async (s) => { const stop = fleetTicker(s, 2000); await s.page.waitForTimeout(SECS * 1000); stop(); },
  // B: a streamed reply (a delta every 50 ms), a new item every second and Agent rows changing four times a second.
  stream: async (s) => {
    const stopFleet = fleetTicker(s, 250);
    const reply = Array.from({ length: 400 }, (_, i) => `- fix/${2000 + i} is pushed and checked`).join("\n");
    let seq = CHATS[MAIN].at(-1).seq + 1, n = 0;
    const end = Date.now() + SECS * 1000;
    while (Date.now() < end) {
      n++;
      s.send({ type: "delta", machine_id: MID, session_id: MAIN, text: reply.slice(0, Math.min(reply.length, n * 40)) });
      if (n % 20 === 0) {
        s.send({ type: "items", machine_id: MID, session_id: MAIN, history: "energy", from_seq: seq - 1, to_seq: seq, items: [
          { id: `live${seq}#0`, seq, ts: iso(), role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: `live${seq}`, tool_input: { command: `npm test -- ${seq}` } },
        ] });
        seq++;
      }
      await new Promise((done) => setTimeout(done, 50));
    }
    stopFleet();
  },
  // C: the tab hidden and unfocused, as when switching to an editor or closing the lid, with Agents still working.
  hidden: async (s) => {
    const stop = fleetTicker(s, 2000);
    await s.page.waitForTimeout(SECS * 1000);
    stop();
  },
  // D: wheel through the long conversation, then switch between two conversations every 2.5 seconds.
  scroll: async (s) => {
    const stop = fleetTicker(s, 2000);
    const box = await s.page.locator("[data-chat-scroll]").boundingBox();
    await s.page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    const half = Date.now() + (SECS * 1000) / 2;
    let dir = -1, steps = 0;
    while (Date.now() < half) {
      await s.page.mouse.wheel(0, dir * 400);
      await s.page.waitForTimeout(30);
      if (++steps % 40 === 0) dir = -dir;
    }
    const end = Date.now() + (SECS * 1000) / 2;
    let i = 0;
    while (Date.now() < end) {
      const sid = i++ % 2 ? MAIN : OTHER;
      await s.page.evaluate((path) => { history.pushState(null, "", path); dispatchEvent(new PopStateEvent("popstate")); }, `/s/${MID}/${sid}`);
      await s.page.waitForTimeout(2500);
    }
    stop();
  },
};

const TRACE_CATEGORIES = ["-*", "toplevel", "devtools.timeline", "disabled-by-default-devtools.timeline", "disabled-by-default-devtools.timeline.frame", "disabled-by-default-devtools.timeline.stack", "blink.animations", "cc", "gpu", "v8.execute"];
// --invalidations: which nodes each frame restyles and why. It records a stack per invalidation, which slows a
// streaming page several times over, so it is for finding, not timing.
if (flag("--categories")) TRACE_CATEGORIES.push(...flag("--categories").split(","));
if (args.includes("--invalidations")) TRACE_CATEGORIES.push("disabled-by-default-devtools.timeline.invalidationTracking");
const METRIC_KEYS = ["TaskDuration", "ScriptDuration", "LayoutDuration", "RecalcStyleDuration", "LayoutCount", "RecalcStyleCount", "Nodes", "JSHeapUsedSize", "JSEventListeners", "LayoutObjects"];

async function metrics(cdp) {
  const { metrics: list } = await cdp.send("Performance.getMetrics");
  return Object.fromEntries(list.map((m) => [m.name, m.value]));
}

function analyzeProfile(profile) {
  const byId = new Map(profile.nodes.map((n) => [n.id, n]));
  const parent = new Map();
  for (const n of profile.nodes) for (const c of n.children ?? []) parent.set(c, n.id);
  const self = new Map();
  profile.samples.forEach((id, i) => self.set(id, (self.get(id) ?? 0) + (profile.timeDeltas[i + 1] ?? 0) / 1000));
  const selfBy = new Map();
  const totalBy = new Map();
  for (const [id, ms] of self) {
    const n = byId.get(id);
    const name = frameName(n.callFrame);
    selfBy.set(name, (selfBy.get(name) ?? 0) + ms);
    const seen = new Set();
    for (let cur = id; cur !== undefined; cur = parent.get(cur)) {
      const nm = frameName(byId.get(cur).callFrame);
      if (seen.has(nm)) continue;
      seen.add(nm);
      totalBy.set(nm, (totalBy.get(nm) ?? 0) + ms);
    }
  }
  const skip = /^\((idle|program|root|garbage collector)\)/;
  const top = (m) => [...m].filter(([k]) => !skip.test(k)).sort((a, b) => b[1] - a[1]).slice(0, 20).map(([fn, ms]) => ({ fn, ms: round(ms) }));
  const sum = (re) => round([...selfBy].filter(([k]) => re.test(k)).reduce((s, [, v]) => s + v, 0));
  return { selfTop: top(selfBy), totalTop: top(totalBy), programMs: sum(/^\(program\)/), gcMs: sum(/^\(garbage collector\)/) };
}

function analyzeTrace(events, secs) {
  const threads = new Map();
  for (const e of events) if (e.ph === "M" && e.name === "thread_name") threads.set(`${e.pid}:${e.tid}`, e.args.name);
  const renderer = events.find((e) => e.name === "TracingStartedInBrowser")?.args?.data?.frames?.[0]?.processId;
  const mainKey = [...threads].find(([k, n]) => n === "CrRendererMain" && (!renderer || k.startsWith(`${renderer}:`)))?.[0];
  const onMain = (e) => `${e.pid}:${e.tid}` === mainKey;
  const count = {}, dur = {};
  for (const e of events) {
    if (!onMain(e) || (e.ph !== "X" && e.ph !== "I" && e.ph !== "i")) continue;
    count[e.name] = (count[e.name] ?? 0) + 1;
    dur[e.name] = (dur[e.name] ?? 0) + (e.dur ?? 0) / 1000;
  }
  // Busy time per thread from top-level tasks: the renderer's main and compositor threads and the GPU process's.
  const busy = {}, cpu = {};
  for (const e of events) {
    if (e.ph !== "X" || e.name !== "ThreadControllerImpl::RunTask") continue;
    const t = (threads.get(`${e.pid}:${e.tid}`) ?? "other").replace(/\d+$/, "");
    busy[t] = (busy[t] ?? 0) + (e.dur ?? 0) / 1000;
    cpu[t] = (cpu[t] ?? 0) + (e.tdur ?? e.dur ?? 0) / 1000;
  }
  const threadMsPerSec = Object.fromEntries(Object.entries(busy).sort((a, b) => b[1] - a[1]).slice(0, 8).map(([t, ms]) => [t, round(ms / secs)]));
  const threadCpuMsPerSec = Object.fromEntries(Object.entries(cpu).sort((a, b) => b[1] - a[1]).slice(0, 8).map(([t, ms]) => [t, round(ms / secs)]));
  const compositorBeginFrames = events.filter((e) => threads.get(`${e.pid}:${e.tid}`) === "Compositor" && e.name === "Scheduler::BeginFrame").length;
  const drawnFrames = events.filter((e) => threads.get(`${e.pid}:${e.tid}`) === "Compositor" && e.name === "PipelineReporter" && e.ph === "b").length;
  const gpuBusy = events.filter((e) => threads.get(`${e.pid}:${e.tid}`) === "CrGpuMain" && e.ph === "X" && /RunTask/.test(e.name)).reduce((s, e) => s + (e.dur ?? 0) / 1000, 0);
  const compositorFrames = events.filter((e) => /^Compositor$/.test(threads.get(`${e.pid}:${e.tid}`) ?? "") && (e.name === "DrawFrame" || e.name === "Graphics.Pipeline.DrawAndSwap" || e.name === "SubmitCompositorFrame")).length;
  // Timer and rAF sources: install stacks keyed by id, fires counted against them.
  const install = new Map(), rafInstall = new Map();
  for (const e of events) {
    const d = e.args?.data;
    if (e.name === "TimerInstall" && d) install.set(`${d.frame}:${d.timerId}`, { at: appFrame(d.stackTrace), timeout: d.timeout, single: d.singleShot });
    if (e.name === "RequestAnimationFrame" && d) rafInstall.set(`${d.frame}:${d.id}`, appFrame(d.stackTrace));
  }
  const timerFires = new Map(), rafFires = new Map();
  for (const e of events) {
    const d = e.args?.data;
    if (e.name === "TimerFire" && d) {
      const src = install.get(`${d.frame}:${d.timerId}`);
      const keyName = src ? `${src.at} [${src.single ? "timeout" : "interval"} ${src.timeout}ms]` : "(installed before tracing)";
      const row = timerFires.get(keyName) ?? { fires: 0, ms: 0 };
      row.fires++; row.ms += (e.dur ?? 0) / 1000;
      timerFires.set(keyName, row);
    }
    if (e.name === "FireAnimationFrame" && d) {
      const keyName = rafInstall.get(`${d.frame}:${d.id}`) ?? "(requested before tracing)";
      const row = rafFires.get(keyName) ?? { fires: 0, ms: 0 };
      row.fires++; row.ms += (e.dur ?? 0) / 1000;
      rafFires.set(keyName, row);
    }
  }
  const rank = (m) => [...m].sort((a, b) => b[1].fires - a[1].fires).slice(0, 15).map(([src, v]) => ({ src, fires: v.fires, ms: round(v.ms) }));
  // Animations the compositor could not take: the DevTools "non-composited animation" signal.
  const nonComposited = new Map();
  for (const e of events) {
    if (e.cat?.includes("blink.animations") && e.args?.data?.compositeFailed) {
      const d = e.args.data;
      const keyName = `${d.displayName ?? d.name ?? "(unnamed)"} props=${(d.unsupportedProperties ?? []).join("|") || "-"} reason=${d.compositeFailed}`;
      nonComposited.set(keyName, (nonComposited.get(keyName) ?? 0) + 1);
    }
  }
  const per = (n) => round((n ?? 0) / secs, 2);
  return {
    wakeups: count.RunTask ?? 0, wakeupsPerSec: per(count.RunTask), runTaskMs: round(dur.RunTask ?? 0),
    beginMainFrame: count.BeginMainThreadFrame ?? 0, beginMainFramePerSec: per(count.BeginMainThreadFrame),
    paint: count.Paint ?? 0, paintMs: round(dur.Paint ?? 0),
    prePaint: count.PrePaint ?? 0, updateLayerTree: count.UpdateLayerTree ?? 0, updateLayerTreeMs: round(dur.UpdateLayerTree ?? 0),
    layerize: (count.Layerize ?? 0) + (count.CompositeLayers ?? 0), commit: count.Commit ?? 0,
    recalcStyle: count.UpdateLayoutTree ?? 0, recalcStyleMs: round(dur.UpdateLayoutTree ?? 0), layout: count.Layout ?? 0, layoutMs: round(dur.Layout ?? 0),
    timerFire: count.TimerFire ?? 0, timerFirePerSec: per(count.TimerFire), fireAnimationFrame: count.FireAnimationFrame ?? 0,
    functionCall: count.FunctionCall ?? 0, eventDispatch: count.EventDispatch ?? 0,
    gpuMainMs: round(gpuBusy), compositorFrames, compositorBeginFramesPerSec: per(compositorBeginFrames), drawnFramesPerSec: per(drawnFrames), threadMsPerSec, threadCpuMsPerSec,
    mainCpuMsPerSec: round((cpu.CrRendererMain ?? 0) / secs),
    timers: rank(timerFires), rafs: rank(rafFires),
    nonComposited: [...nonComposited].sort((a, b) => b[1] - a[1]).slice(0, 20).map(([what, n]) => ({ what, n })),
  };
}

// What is on screen: running infinite animations and what they animate, blur layers, will-change and DOM size.
const domAudit = (page) => page.evaluate(() => {
  const composited = new Set(["transform", "opacity", "translate", "rotate", "scale", "offset", "computedOffset", "easing", "composite"]);
  const visible = (el) => {
    if (!(el instanceof Element)) return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0 && r.bottom > 0 && r.right > 0 && r.top < innerHeight && r.left < innerWidth && getComputedStyle(el).visibility !== "hidden";
  };
  const describe = (el) => {
    if (!(el instanceof Element)) return "(pseudo)";
    const cls = typeof el.className === "string" ? el.className.split(/\s+/).filter(Boolean).slice(0, 3).join(".") : "";
    const data = [...el.attributes].filter((a) => a.name.startsWith("data-") && a.value.length < 20).slice(0, 2).map((a) => `[${a.name}=${a.value}]`).join("");
    return `${el.tagName.toLowerCase()}${cls ? "." + cls : ""}${data}`;
  };
  const anims = [];
  for (const a of document.getAnimations()) {
    if (a.playState !== "running") continue;
    const timing = a.effect?.getComputedTiming?.();
    const target = a.effect?.target;
    const props = new Set();
    for (const k of a.effect?.getKeyframes?.() ?? []) for (const p of Object.keys(k)) if (!composited.has(p)) props.add(p);
    anims.push({ name: a.animationName || a.transitionProperty || a.id || a.constructor.name, infinite: timing?.iterations === Infinity, visible: visible(target), target: describe(target), paintProps: [...props] });
  }
  const blur = [];
  let willChange = 0;
  for (const el of document.querySelectorAll("*")) {
    const cs = getComputedStyle(el);
    if (cs.willChange && cs.willChange !== "auto") willChange++;
    if (cs.backdropFilter && cs.backdropFilter !== "none" && visible(el)) {
      const r = el.getBoundingClientRect();
      blur.push({ el: describe(el), filter: cs.backdropFilter, area: Math.round(r.width * r.height) });
    }
  }
  const group = (list) => Object.values(list.reduce((acc, a) => { const k = `${a.name} ${a.target} ${a.paintProps.join("|")}`; (acc[k] ??= { ...a, n: 0 }).n++; return acc; }, {}));
  return {
    nodes: document.querySelectorAll("*").length,
    runningAnimations: anims.length,
    infiniteVisible: anims.filter((a) => a.infinite && a.visible).length,
    infiniteHidden: anims.filter((a) => a.infinite && !a.visible).length,
    paintAnimations: anims.filter((a) => a.paintProps.length).length,
    animations: group(anims).sort((a, b) => b.n - a.n).slice(0, 25),
    backdropLayers: blur.length,
    backdropArea: blur.reduce((s, b) => s + b.area, 0),
    viewportArea: innerWidth * innerHeight,
    backdrop: blur.sort((a, b) => b.area - a.area).slice(0, 15),
    willChange,
  };
});

// Leave-one-in attribution: with every running animation paused, play one group at a time and measure what the
// renderer does for it alone; then the same with every backdrop-filter removed and all animations playing.
async function attribute(browser, page, cdp, secs = 4) {
  await page.evaluate(() => {
    const key = (a) => {
      const t = a.effect?.target;
      const cls = t && typeof t.className === "string" ? t.className.split(/\s+/).filter(Boolean).slice(0, 2).join(".") : t?.tagName?.toLowerCase();
      return `${a.animationName || a.transitionProperty || a.constructor.name} on ${t?.tagName?.toLowerCase() ?? "?"}.${cls ?? ""}${t?.closest?.("svg")?.getAttribute("class") ? " in svg." + t.closest("svg").getAttribute("class").split(/\s+/)[0] : ""}`;
    };
    window.__energyGroups = () => {
      const groups = new Map();
      for (const a of document.getAnimations()) if (a.playState === "running" || a.playState === "paused") groups.set(key(a), [...(groups.get(key(a)) ?? []), a]);
      return groups;
    };
    window.__energyKeys = () => [...window.__energyGroups().keys()];
    window.__energyOnly = (k) => { for (const [g, list] of window.__energyGroups()) for (const a of list) (k === "*" || g === k ? a.play() : a.pause()); };
  });
  const measure = async () => {
    await page.waitForTimeout(500);
    const m0 = await metrics(cdp);
    const c0 = await processCpu(browser);
    await page.waitForTimeout(secs * 1000);
    const m1 = await metrics(cdp);
    const c1 = await processCpu(browser);
    const cpu = (k) => round(((c1[k] - c0[k]) * 1000) / secs);
    return { gpuCpuMsPerSec: cpu("GPU"), rendererCpuMsPerSec: cpu("renderer"), taskMsPerSec: round(((m1.TaskDuration - m0.TaskDuration) * 1000) / secs), stylePerSec: round((m1.RecalcStyleCount - m0.RecalcStyleCount) / secs), layoutPerSec: round((m1.LayoutCount - m0.LayoutCount) / secs) };
  };
  const keys = await page.evaluate(() => window.__energyKeys());
  const rows = [];
  await page.evaluate(() => window.__energyOnly(""));
  rows.push({ what: "(all animations paused)", ...(await measure()) });
  for (const k of keys) {
    await page.evaluate((x) => window.__energyOnly(x), k);
    rows.push({ what: k, ...(await measure()) });
  }
  await page.evaluate(() => window.__energyOnly("*"));
  rows.push({ what: "(all animations playing)", ...(await measure()) });
  await page.addStyleTag({ content: "*{backdrop-filter:none!important;-webkit-backdrop-filter:none!important}" });
  rows.push({ what: "(all playing, backdrop-filter removed)", ...(await measure()) });
  return rows;
}

const round = (v, d = 1) => Math.round(v * 10 ** d) / 10 ** d;

// CPU time of every browser process (renderer, GPU, browser, utilities), as the OS counts it.
async function processCpu(browser) {
  const cdp = await browser.newBrowserCDPSession();
  try {
    const { processInfo } = await cdp.send("SystemInfo.getProcessInfo");
    const by = {};
    for (const p of processInfo) by[p.type] = (by[p.type] ?? 0) + p.cpuTime;
    return by;
  } finally { await cdp.detach(); }
}

async function runScenario(browser, name, origin) {
  const route = `/persona/${MAIN}`;
  const s = await openPage(browser, origin, route);
  const cdp = await s.context.newCDPSession(s.page);
  try {
    // Chromium stops drawing a tab another tab covers; the page is also told it is hidden and unfocused, as a real
    // background tab is. Timers are not throttled the way a real background tab's are, so timer counts are an upper bound.
    if (name === "hidden") {
      const cover = await s.context.newPage();
      await cover.bringToFront();
      await s.page.evaluate(() => window.__energyHide(true));
      await s.page.waitForTimeout(1000);
    }
    if (name === "blur") {
      await s.page.evaluate(() => { Document.prototype.hasFocus = () => false; window.dispatchEvent(new Event("blur")); });
      await s.page.waitForTimeout(12_000);
    }
    if (name === "away") {
      const stop = fleetTicker(s, 2000);
      await s.page.waitForTimeout(AWAY_WAIT * 1000);
      stop();
    }
    await cdp.send("Performance.enable", { timeDomain: "timeTicks" });
    await cdp.send("Profiler.enable");
    await cdp.send("Profiler.setSamplingInterval", { interval: 500 });
    const events = [];
    cdp.on("Tracing.dataCollected", ({ value }) => { for (const e of value) events.push(e); });
    const traced = new Promise((done) => cdp.once("Tracing.tracingComplete", done));
    await cdp.send("Tracing.start", { transferMode: "ReportEvents", traceConfig: { includedCategories: TRACE_CATEGORIES.filter((c) => c !== "-*"), excludedCategories: ["*"] } });
    const before = await metrics(cdp);
    const requestsBefore = s.requests.length;
    const framesBefore = s.frames();
    const cpu0 = await processCpu(browser);
    await cdp.send("Profiler.start");
    const t0 = Date.now();
    const probe = flag("--probe") ? s.page.evaluate(readFileSync(flag("--probe"), "utf8")) : undefined;
    await DRIVERS[name](s);
    if (probe) writeFileSync(join(output, `${name}-probe.json`), JSON.stringify(await probe, null, 1));
    const secs = (Date.now() - t0) / 1000;
    const cpu1 = await processCpu(browser);
    const { profile } = await cdp.send("Profiler.stop");
    const processCpuMsPerSec = Object.fromEntries(Object.keys(cpu1).map((k) => [k, round(((cpu1[k] - (cpu0[k] ?? 0)) * 1000) / secs)]));
    processCpuMsPerSec.total = round(Object.values(processCpuMsPerSec).reduce((a, b) => a + b, 0));
    const after = await metrics(cdp);
    const audit = await domAudit(s.page);
    // --screenshot: what the scenario ended on, per build (A, B) and theme, for checking nothing looks different.
    if (args.includes("--screenshot") && name !== "hidden") await s.page.screenshot({ path: join(output, `${name}-${origin === originA ? "A" : "B"}-${THEME}.png`) });
    if (args.includes("--timer-sources")) audit.intervals = await s.page.evaluate(() => [...window.__energyTimers].sort((a, b) => b[1] - a[1]).slice(0, 25));
    if (args.includes("--dom-writes")) audit.writes = await s.page.evaluate(() => [...window.__energyWrites].map(([k, v]) => [k, v.n, Math.round(v.ms)]).sort((a, b) => b[2] - a[2]).slice(0, 25));
    const attribution = ATTRIBUTE && name === "idle" ? await attribute(browser, s.page, cdp) : undefined;
    await cdp.send("Tracing.end");
    await traced;
    if (args.includes("--dump-trace")) {
      writeFileSync(join(output, `${name}-trace.json`), JSON.stringify(events));
      writeFileSync(join(output, `${name}.cpuprofile`), JSON.stringify(profile));
    }
    const delta = Object.fromEntries(METRIC_KEYS.map((k) => [k, /Duration$/.test(k) ? round((after[k] - before[k]) * 1000) : ["Nodes", "JSHeapUsedSize", "JSEventListeners", "LayoutObjects"].includes(k) ? after[k] : after[k] - before[k]]));
    const requests = s.requests.slice(requestsBefore).reduce((acc, r) => { acc[r] = (acc[r] ?? 0) + 1; return acc; }, {});
    return {
      name, secs: round(secs), wsFrames: s.frames() - framesBefore, errors: s.errors.slice(0, 3),
      processCpuMsPerSec,
      metrics: { ...delta, TaskPerSec: round(delta.TaskDuration / secs), ScriptPerSec: round(delta.ScriptDuration / secs) },
      trace: analyzeTrace(events, secs), profile: analyzeProfile(profile), dom: audit,
      attribution,
      fetches: Object.entries(requests).sort((a, b) => b[1] - a[1]).map(([r, n]) => ({ r, n })),
    };
  } finally { await s.context.close(); }
}


const SCENARIOS = ["idle", "away", "stream", "hidden", "blur", "scroll"];
// The figures the comparison table shows, per second of the scenario where it says so.
const ROWS = [
  ["Renderer main-thread CPU (ms/s)", (r) => r.trace.mainCpuMsPerSec],
  ["Renderer process CPU (ms/s)", (r) => r.processCpuMsPerSec.renderer],
  ["GPU process CPU (ms/s)", (r) => r.processCpuMsPerSec.GPU],
  ["All processes CPU (ms/s)", (r) => r.processCpuMsPerSec.total],
  ["TaskDuration (ms)", (r) => r.metrics.TaskDuration],
  ["ScriptDuration (ms)", (r) => r.metrics.ScriptDuration],
  ["RecalcStyleCount", (r) => r.metrics.RecalcStyleCount],
  ["LayoutCount", (r) => r.metrics.LayoutCount],
  ["BeginMainFrame/s", (r) => r.trace.beginMainFramePerSec],
  ["Frames drawn/s (compositor)", (r) => r.trace.drawnFramesPerSec],
  ["Paint", (r) => r.trace.paint],
  ["TimerFire", (r) => r.trace.timerFire],
  ["FireAnimationFrame", (r) => r.trace.fireAnimationFrame],
  ["Main-thread wakeups/s (RunTask)", (r) => r.trace.wakeupsPerSec],
  ["Running animations at end", (r) => r.dom.runningAnimations],
];
const median = (values) => { const v = [...values].sort((a, b) => a - b); return v.length ? v[Math.floor(v.length / 2)] : 0; };
const summary = (rows) => Object.fromEntries(ROWS.map(([label, pick]) => [label, median(rows.map(pick))]));

// Playwright keeps the process alive on SIGTERM to close the browser; a watchdog ends an overrunning run for sure.
const watchdog = setTimeout(() => { console.error("energy-profile: watchdog"); process.exit(124); }, Number(flag("--max-minutes", 60)) * 60_000);
watchdog.unref();
// A run whose page never drew (a busy machine) is tried once more, not counted.
async function retry(run) {
  try { return await run(); } catch (e) { console.error(`  retrying after: ${String(e).split("\n")[0]}`); return run(); }
}
let browser;
const results = { dist, compare: COMPARE, secs: SECS, runs: RUNS, scenarios: [] };
try {
  browser = await chromium.launch({
    executablePath: flag("--chromium") ?? process.env.PERSONA_E2E_CHROMIUM ?? chromium.executablePath(),
    headless: !args.includes("--headed"),
    args: ["--no-sandbox", "--no-proxy-server"],
  });
  for (const name of SCENARIOS) {
    if (ONLY.length && !ONLY.includes(name)) continue;
    const runs = { a: [], b: [] };
    // ABBA: the second run of a pair pays for what the first left behind (an A/A control measured +7% main-thread
    // and +37% GPU CPU in the second slot), so the order flips every pair.
    const one = async (side, r) => {
      const row = await retry(() => runScenario(browser, name, side === "a" ? originA : originB));
      runs[side].push(row);
      console.error(`  ${name} ${side.toUpperCase()} run ${r + 1}: main CPU ${row.trace.mainCpuMsPerSec} ms/s`);
    };
    for (let r = 0; r < RUNS; r++) {
      const order = !originB ? ["a"] : r % 2 ? ["b", "a"] : ["a", "b"];
      for (const side of order) await one(side, r);
    }
    const pick = (rows) => {
      const row = [...rows].sort((x, y) => x.trace.mainCpuMsPerSec - y.trace.mainCpuMsPerSec)[Math.floor(rows.length / 2)];
      return { ...row, median: summary(rows), runs: rows.map((x) => ({ mainCpuMsPerSec: x.trace.mainCpuMsPerSec, processCpuMsPerSec: x.processCpuMsPerSec, TaskDuration: x.metrics.TaskDuration })) };
    };
    const entry = { name, a: pick(runs.a), b: originB ? pick(runs.b) : undefined };
    results.scenarios.push(entry);
    for (const [label, side] of [["A", entry.a], ["B", entry.b]]) {
      if (!side) continue;
      const m = side.median;
      console.log(`${name} ${label}: main CPU ${m["Renderer main-thread CPU (ms/s)"]} ms/s, renderer ${m["Renderer process CPU (ms/s)"]}, GPU ${m["GPU process CPU (ms/s)"]}, task ${m["TaskDuration (ms)"]}ms, script ${m["ScriptDuration (ms)"]}ms, style ${m.RecalcStyleCount}, layout ${m.LayoutCount}, BMF/s ${m["BeginMainFrame/s"]}, drawn/s ${m["Frames drawn/s (compositor)"]}, timers ${m.TimerFire}`);
    }
  }
  writeFileSync(join(output, "results.json"), JSON.stringify(results, null, 2) + "\n");
  if (COMPARE) {
    const pct = (a, b) => (a ? `${Math.round(((b - a) / a) * 100)}%` : "-");
    const lines = [`Medians of ${RUNS} runs per build in ABBA order of ${SECS} s each; A = ${dist}, B = ${COMPARE}.`, ""];
    for (const e of results.scenarios) {
      lines.push(`### ${e.name}`, "", "| Metric | A | B | Change |", "|---|---:|---:|---:|");
      for (const [label] of ROWS) lines.push(`| ${label} | ${e.a.median[label]} | ${e.b.median[label]} | ${pct(e.a.median[label], e.b.median[label])} |`);
      lines.push("");
    }
    writeFileSync(join(output, "compare.md"), lines.join("\n"));
  }
} finally {
  await browser?.close();
  for (const server of servers) server.close();
}
