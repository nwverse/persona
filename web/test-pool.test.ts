import { existsSync, readdirSync } from "node:fs";
import { expect, it } from "vitest";
import { catalogCacheDir } from "./i18n-catalogs";
import { testModulesInMemory } from "./test-pool";

const configured = (vitest: boolean, test: Record<string, unknown> = {}) =>
  (testModulesInMemory(vitest).config as unknown as (config: unknown) => Promise<{ test: { pool: { name: string; createPoolWorker(options: unknown): { name: string; cacheFs: boolean } } } } | undefined>)({ test });

it("runs the tests in worker processes that are given modules without a temporary file", async () => {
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

it("gives this suite's workers their modules in memory", async ({ task, skip }) => {
  skip(task.file.pool !== "persona-forks", `run with --pool=${task.file.pool}: Vitest's own pools may hand a module over as a temporary file`);
  const { rpc } = (globalThis as unknown as { __vitest_worker__: { rpc: { fetch(url: string, importer: undefined, environment: string): Promise<object> } } }).__vitest_worker__;
  const module = await rpc.fetch("/test-pool.ts", undefined, "ssr");
  expect(module).toHaveProperty("code");
  expect(module).not.toHaveProperty("tmp");
});

it("has the language catalogs written before the first test", () => {
  expect(existsSync(catalogCacheDir) && readdirSync(catalogCacheDir).filter((name) => name.endsWith(".json")).length).toBeGreaterThan(0);
});
