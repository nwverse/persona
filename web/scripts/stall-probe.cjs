// Temporary diagnosis for #52631, removed before review: what holds Vitest's main process during a shard's pauses?
if (process.argv[1]?.endsWith("vitest.mjs") && process.env.CI) {
  const fs = require("node:fs"), os = require("node:os"), path = require("node:path");
  const say = (line) => process.stderr.write(`[probe] ${line}\n`);
  const read = (file) => { try { return fs.readFileSync(file, "utf8").trim().replace(/\n/g, "; "); } catch (e) { return e.code; } };
  const t0 = performance.now(), at = () => ((performance.now() - t0) / 1000).toFixed(1);
  const free = (dir) => { try { const s = fs.statfsSync(dir); return `${dir} type 0x${s.type.toString(16)} free ${Math.round(s.bavail * s.bsize / 1e6)} MB`; } catch (e) { return `${dir} ${e.code}`; } };
  say(`cpu.max ${read("/sys/fs/cgroup/cpu.max")} memory.max ${read("/sys/fs/cgroup/memory.max")} parallelism ${os.availableParallelism()} ${free(os.tmpdir())} ${free("/dev/shm")} dirty ${read("/proc/sys/vm/dirty_ratio")}/${read("/proc/sys/vm/dirty_background_ratio")}`);
  const pressure = () => `throttled ${/throttled_usec (\d+)/.exec(read("/sys/fs/cgroup/cpu.stat"))?.[1]} | host io ${read("/proc/pressure/io")} | host cpu ${read("/proc/pressure/cpu")} | own io ${read("/sys/fs/cgroup/io.pressure")} | ${/Dirty: +\d+/.exec(read("/proc/meminfo"))?.[0]} ${/Writeback: +\d+/.exec(read("/proc/meminfo"))?.[0]} | rss ${Math.round(process.memoryUsage.rss() / 1e6)}`;
  let last = performance.now(), worstLag = 0, worstWrite = 0, worstRead = 0, slow = 0;
  setInterval(() => { const now = performance.now(), lag = now - last - 200; last = now; worstLag = Math.max(worstLag, lag); if (lag > 1500) say(`${at()}s event loop held ${Math.round(lag)} ms | ${pressure()}`); }, 200).unref();
  const rest = (ms) => new Promise((resolve) => setTimeout(resolve, ms).unref());
  const loop = async (name, work, worst) => { for (;;) { const s = performance.now(); let late = setTimeout(() => say(`${at()}s ${name} still waiting after 2 s | ${pressure()}`), 2000); late.unref(); try { await work(); } catch (e) { say(`${name} ${e.code}`); } clearTimeout(late); const took = performance.now() - s; worst(took); if (took > 1500) { slow++; say(`${at()}s ${name} took ${Math.round(took)} ms | ${pressure()}`); } await rest(250); } };
  const file = path.join(os.tmpdir(), `stall-probe-${process.pid}`), data = "x".repeat(32768);
  void loop("write", async () => { await fs.promises.writeFile(`${file}.partial`, data); await fs.promises.rename(`${file}.partial`, file); }, (ms) => { worstWrite = Math.max(worstWrite, ms); });
  void loop("read", () => fs.promises.readFile("package.json"), (ms) => { worstRead = Math.max(worstRead, ms); });
  process.on("exit", () => { say(`end ${at()}s worst event loop ${Math.round(worstLag)} ms, write ${Math.round(worstWrite)} ms, read ${Math.round(worstRead)} ms, slow ${slow} | cpu ${JSON.stringify(process.cpuUsage())} | ${pressure()}`); try { fs.unlinkSync(file); } catch {} });
}
