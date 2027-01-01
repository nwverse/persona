import { closeSync, openSync, readSync, readdirSync, statSync } from "node:fs";
import { basename, join } from "node:path";
import { fileURLToPath } from "node:url";
import type { Plugin } from "vite";

const REPOSITORY = fileURLToPath(new URL("../", import.meta.url));
/** What the tests and the modules they load read: the web package with its packages, and the files it shares. */
const READ_BY_TESTS = [
  "web", "web/node_modules/.cache/persona-i18n-catalogs", "spec", "schema", "browser-extension/_locales", "scripts/gen", "scripts/mock", "server/internal/assistant/models", "server/internal/assistant/safetyrefusal",
  "server/internal/assistant/testdata", "server/internal/i18n/locales", "server/internal/pageruntime", "server/internal/resourcequeue/testdata",
  "server/internal/sessionorigin/testdata",
];
/** Of a package, only what runs or what TypeScript reads in a test: no source maps or documents. */
const READ_OF_PACKAGE = /\.(?:[cm]?js|css|json|node|svg|wasm|d\.[cm]?ts)$/;

/** What `read` returns, or undefined when the file or folder is gone: a build beside the tests replaces its output. */
function unlessGone<T>(read: () => T): T | undefined {
  try {
    return read();
  } catch (error) {
    const { code } = error as NodeJS.ErrnoException;
    if (code === "ENOENT" || code === "ENOTDIR") return undefined;
    throw error;
  }
}

/** Reads one byte of a file unless it was read after its last change; whether it did. */
function readFirst(path: string): boolean {
  const { atimeMs, mtimeMs, ctimeMs } = statSync(path);
  if (atimeMs > mtimeMs && atimeMs > ctimeMs) return false;
  const file = openSync(path, "r");
  try {
    readSync(file, Buffer.alloc(1), 0, 1, 0);
  } finally {
    closeSync(file);
  }
  return true;
}

/**
 * Reads every file under `dir` that nobody has read since it was written, and lists every directory. Returns how many
 * files it read. The folders tools keep for themselves in node_modules (.cache, .vite) are left out.
 *
 * Linux notes when a file is read, but under `relatime`, the default, only if it changed since the last time. So the
 * first read of a fresh checkout's file is also a write, and waits for the disk's journal like any other write: up to
 * 48 seconds on a busy CI host, for a file that is in memory already. A second read never waits (#52631).
 */
export function readOnce(dir: string, packages = false): number {
  let count = 0;
  for (const entry of unlessGone(() => readdirSync(dir, { withFileTypes: true })) ?? []) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) {
      if (basename(dir) === "node_modules" && entry.name.startsWith(".")) continue;
      count += readOnce(path, packages || entry.name === "node_modules");
    } else if (entry.isFile() && (!packages || READ_OF_PACKAGE.test(entry.name))) {
      if (unlessGone(() => readFirst(path))) count++;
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
      for (const dir of READ_BY_TESTS) readOnce(join(REPOSITORY, dir));
    },
  };
}
