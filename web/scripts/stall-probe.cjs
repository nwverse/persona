// Temporary diagnosis for #52631, removed before review: what holds Vitest's main process during a shard's pauses?
if (process.argv[1]?.endsWith("vitest.mjs") && process.env.CI) {
  const fs = require("node:fs"), os = require("node:os"), path = require("node:path");
  const say = (line) => process.stderr.write(`[probe] ${line}\n`);
  const read = (file) => { try { return fs.readFileSync(file, "utf8").trim().replace(/\n/g, "; "); } catch (e) { return e.code; } };
  const t0 = performance.now(), at = () => ((performance.now() - t0) / 1000).toFixed(1);
  const free = (dir) => { try { const s = fs.statfsSync(dir); return `${dir} type 0x${s.type.toString(16)} free ${Math.round(s.bavail * s.bsize / 1e6)} MB`; } catch (e) { return `${dir} ${e.code}`; } };
  say(`cpu.max ${read("/sys/fs/cgroup/cpu.max")} memory.max ${read("/sys/fs/cgroup/memory.max")} parallelism ${os.availableParallelism()} ${free(os.tmpdir())} ${free("/dev/shm")} dirty ${read("/proc/sys/vm/dirty_ratio")}/${read("/proc/sys/vm/dirty_background_ratio")}`);
  const pressure = () => `throttled ${/throttled_usec (\d+)/.exec(read("/sys/fs/cgroup/cpu.stat"))?.[1]} | host io ${read("/proc/pressure/io")} | host cpu ${read("/proc/pressure/cpu")} | own io ${read("/sys/fs/cgroup/io.pressure")} | ${/Dirty: +\d+/.exec(read("/proc/meminfo"))?.[0]} ${/Writeback: +\d+/.exec(read("/proc/meminfo"))?.[0]} | rss ${Math.round(process.memoryUsage.rss() / 1e6)}`;
  // A second thread notes where the kernel holds the main thread and the file-system threads while the event loop is stuck.
  const beat = new Int32Array(new SharedArrayBuffer(8));
  const { Worker } = require("node:worker_threads");
  const watch = new Worker(`const { workerData: { beat, pid, t0 }, parentPort } = require("node:worker_threads"); const fs = require("node:fs");
    const get = (f) => { try { return fs.readFileSync(f, "utf8").trim(); } catch (e) { return e.code; } };
    let seen = -1, since = Date.now(), notes = [], last = Date.now(), worst = 0;
    setInterval(() => { const now = Date.now(); worst = Math.max(worst, now - last - 250); last = now; const b = Atomics.load(beat, 0);
      if (b !== seen) { if (notes.length) { parentPort.postMessage("main thread held " + (now - since) + " ms, watcher late " + worst + " ms: " + notes.join(" || ")); notes = []; } seen = b; since = now; worst = 0; return; }
      if (now - since > 1200 && notes.length < 6) { const all = {}; for (const t of fs.readdirSync("/proc/self/task")) { const k = get("/proc/self/task/" + t + "/comm") + ":" + (/^State:\\s+(\\S)/m.exec(get("/proc/self/task/" + t + "/status"))?.[1]) + ":" + get("/proc/self/task/" + t + "/wchan"); all[k] = (all[k] || 0) + 1; }
        notes.push("main syscall " + get("/proc/self/task/" + pid + "/syscall") + " wchan " + get("/proc/self/task/" + pid + "/wchan") + " threads " + JSON.stringify(all)); } }, 250);`, { eval: true, workerData: { beat, pid: process.pid, t0 } });
  watch.on("message", (m) => say(`${at()}s ${m}`)); watch.unref();
  setInterval(() => Atomics.add(beat, 0, 1), 100).unref();
  let last = performance.now(), worstLag = 0, worstWrite = 0, worstRead = 0, slow = 0;
  setInterval(() => { const now = performance.now(), lag = now - last - 200; last = now; worstLag = Math.max(worstLag, lag); if (lag > 1500) say(`${at()}s event loop held ${Math.round(lag)} ms | ${pressure()}`); }, 200).unref();
  const rest = (ms) => new Promise((resolve) => setTimeout(resolve, ms).unref());
  const loop = async (name, work, worst) => { for (;;) { const s = performance.now(); let late = setTimeout(() => say(`${at()}s ${name} still waiting after 2 s | ${pressure()}`), 2000); late.unref(); try { await work(); } catch (e) { say(`${name} ${e.code}`); } clearTimeout(late); const took = performance.now() - s; worst(took); if (took > 1500) { slow++; say(`${at()}s ${name} took ${Math.round(took)} ms | ${pressure()}`); } await rest(250); } };
  const file = path.join(os.tmpdir(), `stall-probe-${process.pid}`), data = "x".repeat(32768);
  void loop("write", async () => { await fs.promises.writeFile(`${file}.partial`, data); await fs.promises.rename(`${file}.partial`, file); }, (ms) => { worstWrite = Math.max(worstWrite, ms); });
  void loop("read", () => fs.promises.readFile("package.json"), (ms) => { worstRead = Math.max(worstRead, ms); });
  process.on("exit", () => { say(`end ${at()}s worst event loop ${Math.round(worstLag)} ms, write ${Math.round(worstWrite)} ms, read ${Math.round(worstRead)} ms, slow ${slow} | cpu ${JSON.stringify(process.cpuUsage())} | ${pressure()}`); try { fs.unlinkSync(file); } catch {} });
}
