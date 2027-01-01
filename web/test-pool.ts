import type { Plugin } from "vite";

/**
 * Vitest's worker processes, given each module over the worker's own channel instead of a file.
 *
 * With its built-in `forks` pool, Vitest's main process creates a temporary file for every module it transforms (about
 * 70 MB in a CI shard) and answers the worker only once the file is there. On a CI host shared by many jobs, creating a
 * file can wait 15 to 48 seconds for the host's file-system journal. Nothing else in the worker is slow then, but a
 * test that loads a lazy part, or switches the language, for the first time runs out of its 15 seconds, and the tests
 * after it in the file fail with it (#52631). `cacheFs` is the pool worker's own switch for those files.
 *
 * Writing the files afterwards, for the workers that ask later, was tried and is no better: a worker's first read of such a
 * file waits for the same journal (test-first-reads.ts).
 */
export function testModulesInMemory(vitest = Boolean(process.env.VITEST)): Plugin {
  return {
    name: "persona-test-modules-in-memory",
    async config(config) {
      // --pool and a project's own pool still win.
      if (!vitest || config.test?.pool !== undefined) return;
      const { ForksPoolWorker } = await import("vitest/node");
      // Not "forks": Vitest looks its built-in pools up by name first. A worker's own name is what a test file's `pool`
      // says, and what Vitest runs the file in again.
      const name = "persona-forks";
      class InMemoryForksWorker extends ForksPoolWorker {
        override readonly name = name;
        override readonly cacheFs = false;
      }
      return { test: { pool: { name, createPoolWorker: (options) => new InMemoryForksWorker(options) } } };
    },
  };
}
