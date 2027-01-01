import { existsSync, readdirSync } from "node:fs";
import { expect, it } from "vitest";
import { catalogCacheDir } from "./i18n-catalogs";
import { testModulesInMemory } from "./test-pool";

const configured = (vitest: boolean, test: Record<string, unknown> = {}) =>
  (testModulesInMemory(vitest).config as unknown as (config: unknown) => Promise<{ test: { pool: { name: string; createPoolWorker(options: unknown): { cacheFs: boolean } } } } | undefined>)({ test });

it("runs the tests in worker processes that are given modules without a temporary file", async () => {
  const pool = (await configured(true))!.test.pool;
  // "forks" would be Vitest's own pool, which it looks up by name before this one
  expect(pool.name).not.toBe("forks");
  const worker = pool.createPoolWorker({ distPath: "/vitest", execArgv: [], env: {}, project: { vitest: { logger: {} } } });
  expect(worker.cacheFs).toBe(false);
});

it("leaves a pool that was asked for, and everything but Vitest, alone", async () => {
  expect(await configured(true, { pool: "threads" })).toBeUndefined();
  expect(await configured(false)).toBeUndefined();
});

it("is the pool this suite runs in, its language catalogs written before the first test", async () => {
  const { rpc } = (globalThis as unknown as { __vitest_worker__: { rpc: { fetch(url: string, importer: undefined, environment: string): Promise<object> } } }).__vitest_worker__;
  const module = await rpc.fetch("/test-pool.ts", undefined, "ssr");
  expect(module).toHaveProperty("code");
  expect(module).not.toHaveProperty("tmp");
  expect(existsSync(catalogCacheDir) && readdirSync(catalogCacheDir).filter((name) => name.endsWith(".json")).length).toBeGreaterThan(0);
});
