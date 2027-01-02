import test from "node:test";
import assert from "node:assert/strict";
import { existsSync, readFileSync, readdirSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const production = ["popup.js", ...readdirSync(join(root, "lib")).filter((name) => name.endsWith(".js")).map((name) => join("lib", name))];

test("every production module links in Node and imports only relative files inside this extension", async () => {
  for (const rel of production) {
    const source = readFileSync(join(root, rel), "utf8");
    const specifiers = [...source.matchAll(/(?:^|\n)\s*import\s+(?:[^"']*?\s+from\s+)?["']([^"']+)["']/g)].map((match) => match[1]);
    for (const specifier of specifiers) {
      assert.ok(specifier.startsWith("./") || specifier.startsWith("../"), `${rel}: import ${specifier} must be relative`);
      const target = resolve(root, dirname(rel), specifier);
      const inside = relative(root, target);
      assert.ok(inside && !inside.startsWith(".."), `${rel}: import ${specifier} must stay inside the extension`);
      assert.equal(existsSync(target), true, `${rel}: import ${specifier} is missing`);
    }
  }
  await import("../popup.js");
  for (const rel of production) {
    if (rel === "popup.js") continue;
    await import(`../${rel}`);
  }
});

test("extension sources reference no outer repository paths", () => {
  for (const rel of production) {
    const source = readFileSync(join(root, rel), "utf8");
    for (const outer of ["server/", "web/", "scripts/", "catalog/", "sdk/", "extensions/"]) {
      assert.equal(source.includes(outer), false, `${rel} must not reference ${outer}`);
    }
  }
});
