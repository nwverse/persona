import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { readOnce } from "./test-first-reads";

// What another process does between two of the scan's calls: runs just before each of them, with its path.
const meanwhile = vi.hoisted(() => ({ before: undefined as ((call: string, path: string) => void) | undefined }));
vi.mock("node:fs", async (original) => {
  const fs = await original<typeof import("node:fs")>();
  const after = <T extends (path: never, ...rest: never[]) => unknown>(call: string, real: T) =>
    ((path: never, ...rest: never[]) => { meanwhile.before?.(call, String(path)); return real(path, ...rest); }) as T;
  return { ...fs, openSync: after("open", fs.openSync as never), readdirSync: after("list", fs.readdirSync as never), statSync: after("stat", fs.statSync as never) };
});

let dir: string;
beforeEach(() => { dir = mkdtempSync(join(tmpdir(), "persona-first-reads-")); });
afterEach(() => { meanwhile.before = undefined; rmSync(dir, { recursive: true, force: true }); });

const write = (path: string) => {
  mkdirSync(join(dir, path, ".."), { recursive: true });
  writeFileSync(join(dir, path), "x");
  // Read last an hour before the change, whatever the disk noted when it made the file: on some CI hosts that time is
  // later than the change, and the file counts as read.
  const now = Date.now() / 1000;
  utimesSync(join(dir, path), now - 3600, now);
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
  const later = Date.now() / 1000 + 60;
  utimesSync(join(dir, "read.ts"), later, later - 3600);
  utimesSync(join(dir, "changed.ts"), later - 3600, later);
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
