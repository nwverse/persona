import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync, readdirSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { ERROR_KEYS, REDACTED, errorKey, errorPresentation, redactSecrets } from "../lib/redact.js";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const messages = JSON.parse(readFileSync(join(root, "_locales/en/messages.json"), "utf8"));

test("redactSecrets removes cookie values, localStorage values and tokens", () => {
  const text = "failed for token=secret-token-123 cookie=cookie-secret-value local=local-storage-secret";
  const redacted = redactSecrets(text, ["secret-token-123", "cookie-secret-value", "local-storage-secret"]);
  assert.equal(redacted.includes("secret-token-123"), false);
  assert.equal(redacted.includes("cookie-secret-value"), false);
  assert.equal(redacted.includes("local-storage-secret"), false);
  assert.ok(redacted.includes(REDACTED));
  assert.equal(redactSecrets("a secret secret", ["secret", "secret value"]), "a [redacted] [redacted]");
  assert.equal(redactSecrets("unchanged", []), "unchanged");
  assert.equal(redactSecrets("", ["x"]), "");
});

test("every error kind maps to a localized key and never carries detail", () => {
  for (const kind of Object.keys(ERROR_KEYS)) {
    const presentation = errorPresentation({ kind, message: "raw server detail cookie-secret-value" });
    assert.deepEqual(Object.keys(presentation), ["key"]);
    assert.equal(presentation.key, ERROR_KEYS[kind]);
    assert.ok(messages[presentation.key]?.message, `${kind} -> ${presentation.key}`);
    assert.equal(JSON.stringify(presentation).includes("cookie-secret-value"), false);
  }
  assert.equal(errorKey("capability_missing"), "errorCapabilityMissing");
  assert.equal(errorKey({ kind: "quota" }), "errorQuota");
  assert.equal(errorKey("unknown-kind"), "errorUnexpected");
  assert.equal(errorKey(undefined), "errorUnexpected");
});

test("production sources never call console and never use innerHTML", () => {
  const files = ["popup.js", ...readdirSync(join(root, "lib")).map((name) => join("lib", name))];
  for (const rel of files) {
    if (!rel.endsWith(".js")) continue;
    const source = readFileSync(join(root, rel), "utf8");
    assert.equal(/\bconsole\s*\.\s*(?:log|info|warn|error|debug|trace|dir|table|assert|time|group|count)\s*\(/.test(source), false, `${rel} must not call console`);
    assert.equal(/\.innerHTML\b/.test(source), false, `${rel} must not assign innerHTML`);
    assert.equal(/document\.write\b/.test(source), false, `${rel} must not use document.write`);
  }
  assert.equal(statSync(join(root, "popup.js")).isFile(), true);
});
