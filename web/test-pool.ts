import { rmSync } from "node:fs";
import { mkdir, utimes, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Plugin } from "vite";

/** The part of a transformed module Vitest answers a worker with that matters here. */
interface ServedModule {
  id: string;
  code: string;
}

const served = (message: unknown): ServedModule | undefined => {
  const module = (message as { r?: Partial<ServedModule> } | null)?.r;
  return typeof module?.id === "string" && typeof module.code === "string" ? (module as ServedModule) : undefined;
};

/**
 * The modules' files, written while the workers go on. Sending a module's code to every worker that asks keeps Vitest's
 * main process busy, and lazy parts arrive later for it. So once a file holds the code, the answer names the file, as
 * Vitest's own pool does. Nobody waits for one: until it is there, and if it never is, the answer carries the code.
 */
export class ModuleFiles {
  private readonly modules = new Map<string, { code: string; path?: string }>();
  private last: Promise<unknown>;
  private count = 0;

  constructor(private readonly dir: string) {
    this.last = mkdir(dir, { recursive: true }).catch(() => {}); // without the folder no write succeeds, and every answer carries the code
  }

  /** `message`, a reply to a worker, or the same reply with the module's file in place of its code. */
  answer(message: unknown): unknown {
    const module = served(message);
    if (!module) return message;
    const known = this.modules.get(module.id);
    if (known?.code !== module.code) this.write(module);
    else if (known.path) {
      const { code: _, ...rest } = module;
      return { ...(message as object), r: { ...rest, cached: true, tmp: known.path } };
    }
    return message;
  }

  /** One at a time: a write that waits for the disk holds one of Node's four file threads, never all of them. */
  private write({ id, code }: ServedModule) {
    const module: { code: string; path?: string } = { code };
    this.modules.set(id, module);
    const path = join(this.dir, String(this.count++));
    const done = this.last.then(async () => {
      await writeFile(path, code);
      // A read is a write too while the access time is no later than the change (test-first-reads.ts). Reading the file
      // here would not do: both times can fall in one tick of the clock.
      const now = Date.now() / 1000;
      await utimes(path, now + 60, now);
      module.path = path;
    });
    this.last = done.catch(() => {});
  }

  /** Resolves once everything asked for so far is written. */
  async settled() {
    await this.last;
  }
}

/**
 * Vitest's worker processes, given each module without waiting for a file.
 *
 * With its built-in `forks` pool, Vitest's main process creates a temporary file for every module it transforms (about
 * 70 MB in a CI shard) and answers the worker only once the file is there. On a CI host shared by many jobs, creating a
 * file can wait 15 to 48 seconds for the host's file-system journal. Nothing else in the worker is slow then, but a
 * test that loads a lazy part, or switches the language, for the first time runs out of its 15 seconds, and the tests
 * after it in the file fail with it (#52631). `cacheFs` is the pool worker's own switch for those files.
 */
export function testModulesInMemory(vitest = Boolean(process.env.VITEST)): Plugin {
  return {
    name: "persona-test-modules-in-memory",
    async config(config) {
      // --pool and a project's own pool still win.
      if (!vitest || config.test?.pool !== undefined) return;
      const { ForksPoolWorker } = await import("vitest/node");
      const dir = join(tmpdir(), `persona-vitest-${process.pid}-${Date.now()}`);
      let files: ModuleFiles | undefined;
      // Not "forks": Vitest looks its built-in pools up by name first. A worker's own name is what a test file's `pool`
      // says, and what Vitest runs the file in again.
      const name = "persona-forks";
      class InMemoryForksWorker extends ForksPoolWorker {
        override readonly name = name;
        override readonly cacheFs = false;
        override send(message: Parameters<InstanceType<typeof ForksPoolWorker>["send"]>[0]) {
          if (!files) {
            files = new ModuleFiles(dir);
            process.once("exit", () => rmSync(dir, { recursive: true, force: true }));
          }
          super.send(files.answer(message) as typeof message);
        }
      }
      return { test: { pool: { name, createPoolWorker: (options) => new InMemoryForksWorker(options) } } };
    },
  };
}
