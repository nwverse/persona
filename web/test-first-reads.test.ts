import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { readOnce } from "./test-first-reads";

// What another process does between two of the scan's calls: runs just before each of them, with its path.
const meanwhile = vi.hoisted(() => ({ before: undefined as ((call: string, path: string) => void) | undefined }));
// The timestamps each written file should report. Real disk access time is not deterministic: under relatime another
// process reading a file updates it, which made the scan count fewer files (#52631).
const timestamps = vi.hoisted(() => new Map<string, { atimeMs: number; mtimeMs: number; ctimeMs: number }>());
vi.mock("node:fs", async (original) => {
  const fs = await original<typeof import("node:fs")>();
  const after = <T extends (path: never, ...rest: never[]) => unknown>(call: string, real: T) =>
    ((path: never, ...rest: never[]) => { meanwhile.before?.(call, String(path)); return real(path, ...rest); }) as T;
  const statSync = ((path: never, ...rest: never[]) => {
    meanwhile.before?.("stat", String(path));
    const stats = fs.statSync(path, ...rest); // A missing file still throws ENOENT before the table is consulted.
    const times = timestamps.get(String(path));
    return times ? { ...stats, ...times } : stats;
  }) as typeof fs.statSync;
  return { ...fs, openSync: after("open", fs.openSync as never), readdirSync: after("list", fs.readdirSync as never), statSync };
});

let dir: string;
beforeEach(() => { dir = mkdtempSync(join(tmpdir(), "persona-first-reads-")); });
afterEach(() => { meanwhile.before = undefined; timestamps.clear(); rmSync(dir, { recursive: true, force: true }); });

const write = (path: string) => {
  const full = join(dir, path);
  mkdirSync(join(full, ".."), { recursive: true });
  writeFileSync(full, "x");
  // The recorded read time is an hour before the last change, so the scan counts the file, whatever the disk noted.
  const now = Date.now();
  timestamps.set(full, { atimeMs: now - 3600_000, mtimeMs: now, ctimeMs: now });
};

it("reads each file nobody has read since it was written, in every folder", () => {
  write("a.test.ts");
  write("src/deep/b.json");
  write("empty/c");
  expect(readOnce(dir)).toBe(3);
});

it("leaves a file alone that was read after its last change", () => {
  write("read.ts");
  write("changed.ts");
  const now = Date.now();
  const later = now + 60_000;
  timestamps.set(join(dir, "read.ts"), { atimeMs: later, mtimeMs: later - 3600_000, ctimeMs: now });
  timestamps.set(join(dir, "changed.ts"), { atimeMs: later - 3600_000, mtimeMs: later, ctimeMs: now });
  expect(readOnce(dir)).toBe(1);
});

it("leaves out a package's source maps and documents", () => {
  write("node_modules/pkg/index.mjs");
  write("node_modules/pkg/index.d.ts");
  write("node_modules/pkg/index.mjs.map");
  write("node_modules/pkg/README.md");
  expect(readOnce(dir)).toBe(2);
});

it.each([["list", "dist/assets"], ["stat", "dist/assets/a.js"], ["open", "dist/assets/a.js"]])("goes on when a build removes its output before the scan's %s", (call, gone) => {
  write("dist/assets/a.js");
  write("src/z.ts");
  meanwhile.before = (next, path) => { if (next === call && path === join(dir, gone)) rmSync(join(dir, "dist"), { recursive: true }); };
  expect(readOnce(dir)).toBe(1);
});

it("has nothing to read in a folder that is not there, and still reports any other failure", () => {
  expect(readOnce(join(dir, "missing"))).toBe(0);
  write("a.ts");
  meanwhile.before = (call) => { if (call === "open") throw Object.assign(new Error("too many open files"), { code: "EMFILE" }); };
  expect(() => readOnce(dir)).toThrow("too many open files");
});

it("leaves out the folders tools keep in node_modules", () => {
  write("node_modules/.cache/persona-core-only/index.js");
  write("node_modules/.vite/deps/react.js");
  write("node_modules/pkg/index.js");
  expect(readOnce(dir)).toBe(1);
});
