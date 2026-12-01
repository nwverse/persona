import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const locales = ["en", "zh_CN", "ja"];

test("all browser extension locales (en, zh_CN, ja) define the exact same non-empty keys", () => {
  const loaded = Object.fromEntries(
    locales.map((loc) => [loc, JSON.parse(readFileSync(join(root, "_locales", loc, "messages.json"), "utf8"))]),
  );
  const enKeys = Object.keys(loaded.en).sort();
  assert.ok(enKeys.length > 0);
  for (const loc of locales) {
    const keys = Object.keys(loaded[loc]).sort();
    assert.deepEqual(keys, enKeys, `locale ${loc} keys differ from en`);
    for (const k of keys) {
      assert.equal(typeof loaded[loc][k]?.message, "string", `${loc}.${k} missing message`);
      assert.ok(loaded[loc][k].message.trim().length > 0, `${loc}.${k} message is empty`);
    }
  }
});

test("manifest.json is valid Manifest V3 and references existing locale messages and icons", () => {
  const manifest = JSON.parse(readFileSync(join(root, "manifest.json"), "utf8"));
  const en = JSON.parse(readFileSync(join(root, "_locales/en/messages.json"), "utf8"));
  assert.equal(manifest.manifest_version, 3);
  assert.equal(manifest.background?.type, "module");
  for (const field of [manifest.name, manifest.description, manifest.action?.default_title]) {
    const m = /^__MSG_(.+)__$/.exec(field || "");
    assert.ok(m && en[m[1]], `manifest message ${field} missing in en`);
  }
  for (const rel of Object.values(manifest.icons || {})) {
    const bytes = readFileSync(join(root, rel));
    assert.ok(bytes.length > 0, `icon ${rel} is empty`);
  }
});
