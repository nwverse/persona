import test from "node:test";
import assert from "node:assert/strict";
import { existsSync, readFileSync, readdirSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { ERROR_KEYS } from "../lib/redact.js";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const manifest = JSON.parse(readFileSync(join(root, "manifest.json"), "utf8"));
const html = readFileSync(join(root, "popup.html"), "utf8");

// The hard gate for this extension's manifest: MV3, no host_permissions key, no <all_urls> token,
// optional_host_permissions limited to http/https origins, and only the four least-privilege
// permissions the popup needs.
function manifestErrors(candidate) {
  const errors = [];
  const text = JSON.stringify(candidate);
  if (candidate.manifest_version !== 3) errors.push("manifest_version must be 3");
  if (Object.prototype.hasOwnProperty.call(candidate, "host_permissions")) errors.push("host_permissions is forbidden");
  if (text.includes("<all_urls>")) errors.push("<all_urls> is forbidden");
  const optional = candidate.optional_host_permissions;
  if (!Array.isArray(optional) || optional.length === 0) {
    errors.push("optional_host_permissions is required");
  } else {
    for (const origin of optional) {
      if (!/^https?:\/\/\*\/\*$/.test(origin)) errors.push(`optional_host_permissions entry must be an http(s) wildcard origin: ${origin}`);
    }
  }
  const allowedPermissions = ["activeTab", "cookies", "scripting", "storage"];
  const permissions = Array.isArray(candidate.permissions) ? candidate.permissions : null;
  if (!permissions) errors.push("permissions must be an array");
  else {
    for (const permission of permissions) {
      if (!allowedPermissions.includes(permission)) errors.push(`unexpected permission: ${permission}`);
    }
    for (const required of allowedPermissions) {
      if (!permissions.includes(required)) errors.push(`missing permission: ${required}`);
    }
  }
  for (const forbiddenKey of [
    "background",
    "content_scripts",
    "web_accessible_resources",
    "declarative_net_request",
    "externally_connectable",
    "commands",
    "omnibox",
    "options_page",
    "options_ui",
    "chrome_url_overrides",
    "side_panel",
    "devtools_page",
  ]) {
    if (Object.prototype.hasOwnProperty.call(candidate, forbiddenKey)) errors.push(`${forbiddenKey} is forbidden`);
  }
  return errors;
}

test("manifest passes the least-privilege MV3 hard gate", () => {
  assert.deepEqual(manifestErrors(manifest), []);
  assert.equal(manifest.manifest_version, 3);
  assert.equal(Object.prototype.hasOwnProperty.call(manifest, "host_permissions"), false);
  assert.deepEqual(manifest.optional_host_permissions, ["https://*/*", "http://*/*"]);
  assert.deepEqual([...manifest.permissions].sort(), ["activeTab", "cookies", "scripting", "storage"]);
  assert.equal(manifest.action.default_popup, "popup.html");
  assert.equal(manifest.default_locale, "en");
  assert.equal(JSON.stringify(manifest).includes("<all_urls>"), false);
});

test("manifest hard gate rejects broader permissions and background execution", () => {
  const withHost = { ...manifest, host_permissions: ["https://*/*"] };
  assert.ok(manifestErrors(withHost).some((error) => error.includes("host_permissions")));
  const allUrls = { ...manifest, optional_host_permissions: ["<all_urls>"] };
  assert.ok(manifestErrors(allUrls).some((error) => error.includes("<all_urls>")));
  const broad = { ...manifest, optional_host_permissions: ["*://*/*"] };
  assert.ok(manifestErrors(broad).length > 0);
  const extraPermission = { ...manifest, permissions: [...manifest.permissions, "tabs"] };
  assert.ok(manifestErrors(extraPermission).some((error) => error.includes("unexpected permission")));
  const background = { ...manifest, background: { service_worker: "background.js" } };
  assert.ok(manifestErrors(background).some((error) => error.includes("background")));
  const contentScripts = { ...manifest, content_scripts: [{ matches: ["https://*/*"], js: ["content.js"] }] };
  assert.ok(manifestErrors(contentScripts).some((error) => error.includes("content_scripts")));
});

test("manifest-referenced files exist and production sources never mention <all_urls>", () => {
  for (const rel of ["popup.html", "popup.css", "popup.js", "lib/site.js", "lib/public-suffixes.js", "lib/collect.js", "lib/redact.js", "lib/hub-client.js", "lib/flow.js"]) {
    assert.equal(existsSync(join(root, rel)), true, rel);
  }
  for (const lang of ["en", "ja", "zh_CN"]) {
    assert.equal(existsSync(join(root, "_locales", lang, "messages.json")), true, lang);
  }
  const production = ["popup.js", "popup.html", ...readdirSync(join(root, "lib")).filter((name) => name.endsWith(".js")).map((name) => join("lib", name))];
  for (const rel of production) {
    const text = readFileSync(join(root, rel), "utf8");
    assert.equal(text.includes("<all_urls>"), false, `${rel} must not mention <all_urls>`);
    assert.equal(/host_permissions/.test(text), false, `${rel} must not declare host permissions`);
  }
});

test("popup.html has zero pre-checked inputs, no inline script and no auto-running handlers", () => {
  assert.equal(/type\s*=\s*["']checkbox["']/i.test(html), false, "no checkboxes are rendered at all");
  assert.equal(/\bchecked\b/i.test(html), false, "nothing is checked by default");
  assert.equal(/\son[a-z]+\s*=/i.test(html), false, "no inline event handlers");
  assert.equal(/\sstyle\s*=/i.test(html), false, "no inline styles");
  const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)];
  assert.equal(scripts.length, 1);
  assert.match(scripts[0][1], /type="module"/);
  assert.match(scripts[0][1], /src="popup\.js"/);
  assert.equal(scripts[0][2].trim(), "", "no inline script body");
  for (const id of ["review-btn", "revoke-btn", "push-btn"]) {
    assert.match(html, new RegExp(`id="${id}"[^>]*disabled`), `${id} starts disabled`);
  }
  assert.match(html, /<link rel="stylesheet" href="popup\.css">/);
  assert.equal(/<select[^>]*>[\s\S]*?<option/i.test(html), false, "selects start empty and are filled by popup.js");
});

test("locale catalogs ship together with identical keys and placeholders", () => {
  const catalogs = {};
  for (const lang of ["en", "ja", "zh_CN"]) {
    catalogs[lang] = JSON.parse(readFileSync(join(root, "_locales", lang, "messages.json"), "utf8"));
  }
  const enKeys = Object.keys(catalogs.en).sort();
  for (const lang of ["ja", "zh_CN"]) {
    assert.deepEqual(Object.keys(catalogs[lang]).sort(), enKeys, `${lang} keys match en`);
  }
  for (const key of enKeys) {
    for (const lang of ["en", "ja", "zh_CN"]) {
      const entry = catalogs[lang][key];
      assert.equal(typeof entry.message, "string");
      assert.ok(entry.message.trim().length > 0, `${lang}.${key} is not empty`);
      assert.deepEqual(Object.keys(entry.placeholders || {}).sort(), Object.keys(catalogs.en[key].placeholders || {}).sort(), `${lang}.${key} placeholders`);
      for (const [name, spec] of Object.entries(entry.placeholders || {})) {
        assert.match(spec.content, /^\$[1-9]$/, `${lang}.${key}.${name}`);
        assert.ok(entry.message.includes(`$${name.toUpperCase()}$`), `${lang}.${key} references $${name.toUpperCase()}$`);
      }
    }
  }
  const usedKeys = new Set(["extName", "extDescription", ...Object.values(ERROR_KEYS)]);
  const popup = readFileSync(join(root, "popup.js"), "utf8");
  for (const match of popup.matchAll(/\bt\("([A-Za-z0-9]+)"/g)) usedKeys.add(match[1]);
  for (const match of popup.matchAll(/setText\("[a-z-]+",\s*t\("([A-Za-z0-9]+)"/g)) usedKeys.add(match[1]);
  for (const key of usedKeys) {
    assert.ok(catalogs.en[key], `missing en message for ${key}`);
  }
});
