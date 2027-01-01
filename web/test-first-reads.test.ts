import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, expect, it } from "vitest";
import { readOnce } from "./test-first-reads";

let dir: string;
beforeEach(() => { dir = mkdtempSync(join(tmpdir(), "persona-first-reads-")); });
afterEach(() => rmSync(dir, { recursive: true, force: true }));

const write = (path: string) => {
  mkdirSync(join(dir, path, ".."), { recursive: true });
  writeFileSync(join(dir, path), "x");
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
