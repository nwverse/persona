import { existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, it, onTestFinished } from "vitest";
import { catalogCacheDir } from "./i18n-catalogs";
import { ModuleFiles, testModulesInMemory } from "./test-pool";

const configured = (vitest: boolean, test: Record<string, unknown> = {}) =>
  (testModulesInMemory(vitest).config as unknown as (config: unknown) => Promise<{ test: { pool: { name: string; createPoolWorker(options: unknown): { name: string; cacheFs: boolean } } } } | undefined>)({ test });

it("runs the tests in worker processes that wait for no temporary file", async () => {
  const pool = (await configured(true))!.test.pool;
  // "forks" would be Vitest's own pool, which it looks up by name before this one
  expect(pool.name).not.toBe("forks");
  const worker = pool.createPoolWorker({ distPath: "/vitest", execArgv: [], env: {}, project: { vitest: { logger: {} } } });
  expect(worker.cacheFs).toBe(false);
  expect(worker.name).toBe(pool.name);
});

it("leaves a pool that was asked for, and everything but Vitest, alone", async () => {
  expect(await configured(true, { pool: "threads" })).toBeUndefined();
  expect(await configured(false)).toBeUndefined();
});

const scratch = () => {
  const dir = mkdtempSync(join(tmpdir(), "persona-module-files-"));
  onTestFinished(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
};
const reply = (code: string) => ({ t: "s", i: "1", r: { id: "/src/a.ts", url: "/src/a.ts", file: "/web/src/a.ts", invalidate: false, code } });

it("names a module's file only once the file holds it", async () => {
  const files = new ModuleFiles(join(scratch(), "modules"));
  const first = reply("one");
  expect(files.answer(first)).toBe(first);
  expect(files.answer(first)).toBe(first); // being written, and not waited for
  await files.settled();
  const { r } = files.answer(first) as { r: { cached: boolean; tmp: string; id: string; code?: string } };
  expect(r).toMatchObject({ cached: true, id: "/src/a.ts" });
  expect(r).not.toHaveProperty("code");
  const { atimeMs, mtimeMs, ctimeMs } = statSync(r.tmp);
  expect(atimeMs).toBeGreaterThan(Math.max(mtimeMs, ctimeMs)); // so that no worker's read has to write
  expect(readFileSync(r.tmp, "utf8")).toBe("one");
  // edited in watch mode: never the old file
  const edited = reply("two");
  expect(files.answer(edited)).toBe(edited);
});

it("keeps answering with the code when no file can be written, and leaves other messages alone", async () => {
  const file = join(scratch(), "not-a-folder");
  writeFileSync(file, "");
  const files = new ModuleFiles(file);
  const module = reply("one");
  for (let asked = 0; asked < 4; asked++) {
    expect(files.answer(module)).toBe(module);
    await files.settled();
  }
  const other = { t: "s", i: "2", r: { externalize: "react", type: "module" } };
  expect(files.answer(other)).toBe(other);
  expect(files.answer(undefined)).toBeUndefined();
});

it("answers this suite's workers without waiting for a file", async ({ task, skip }) => {
  skip(task.file.pool !== "persona-forks", `run with --pool=${task.file.pool}: Vitest's own pools may hand a module over as a temporary file`);
  const { rpc } = (globalThis as unknown as { __vitest_worker__: { rpc: { fetch(url: string, importer: undefined, environment: string): Promise<object> } } }).__vitest_worker__;
  // nobody else in the suite asks for this one by this address
  const module = await rpc.fetch("/test-pool.ts?first", undefined, "ssr");
  expect(module).toHaveProperty("code");
  expect(module).not.toHaveProperty("tmp");
});

it("has the language catalogs written before the first test", () => {
  expect(existsSync(catalogCacheDir) && readdirSync(catalogCacheDir).filter((name) => name.endsWith(".json")).length).toBeGreaterThan(0);
});
