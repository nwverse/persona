import { closeSync, existsSync, openSync, readSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { Plugin } from "vite";

const REPOSITORY = fileURLToPath(new URL("../", import.meta.url));
/** What the tests and the modules they load read: the web package with its packages, and the files it shares. */
const READ_BY_TESTS = [
  "web", "spec", "schema", "browser-extension/_locales", "scripts/gen", "scripts/mock", "server/internal/assistant/models", "server/internal/assistant/safetyrefusal",
  "server/internal/assistant/testdata", "server/internal/i18n/locales", "server/internal/pageruntime", "server/internal/resourcequeue/testdata",
  "server/internal/sessionorigin/testdata",
];
/** Of a package, only what runs or what TypeScript reads in a test: no source maps or documents. */
const READ_OF_PACKAGE = /\.(?:[cm]?js|css|json|node|svg|wasm|d\.[cm]?ts)$/;

/**
 * Reads every file under `dir` that nobody has read since it was written, and lists every directory. Returns how many
 * files it read.
 *
 * Linux notes when a file is read, but under `relatime`, the default, only if it changed since the last time. So the
 * first read of a fresh checkout's file is also a write, and waits for the disk's journal like any other write: up to
 * 48 seconds on a busy CI host, for a file that is in memory already. A second read never waits (#52631).
 */
export function readOnce(dir: string, packages = false): number {
  let count = 0;
  const byte = Buffer.alloc(1);
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) {
      count += readOnce(path, packages || entry.name === "node_modules");
    } else if (entry.isFile() && (!packages || READ_OF_PACKAGE.test(entry.name))) {
      const { atimeMs, mtimeMs, ctimeMs } = statSync(path);
      if (atimeMs > mtimeMs && atimeMs > ctimeMs) continue;
      const file = openSync(path, "r");
      try {
        readSync(file, byte, 0, 1, 0);
      } finally {
        closeSync(file);
      }
      count++;
    }
  }
  return count;
}

/** In CI, where every shard starts from a fresh checkout: the first reads are over before the first test starts. */
export function testFilesReadOnce(enabled = Boolean(process.env.VITEST && process.env.CI)): Plugin {
  return {
    name: "persona-test-files-read-once",
    configureServer() {
      if (!enabled) return;
      for (const dir of READ_BY_TESTS) if (existsSync(join(REPOSITORY, dir))) readOnce(join(REPOSITORY, dir));
    },
  };
}
