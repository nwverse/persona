import assert from "node:assert/strict";
import test from "node:test";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { homedir, tmpdir } from "node:os";
import { join } from "node:path";
import {
  MAC_BUNDLED_PERSONA_LINK,
  linkInstalled,
  macServiceProfilePath,
  personaLinkDataDir,
  personaLinkEnvironment,
  personaLinkExecutable,
} from "../src/link.js";

const name = process.platform === "win32" ? "persona-link.exe" : "persona-link";

test("the connector is a fixed separate installation, not a renderer-chosen executable", () => {
  const opts = { env: {}, exists: () => false, readFile: () => { throw new Error("ENOENT"); } };
  assert.equal(personaLinkExecutable(join("home", "example"), opts), join("home", "example", ".persona", "bin", name));
});

test("the connector is looked up in the person's home directory on every platform", () => {
  // Windows has no HOME variable by default; an empty home would make the path relative to the working directory.
  const opts = { env: {}, exists: () => false, readFile: () => { throw new Error("ENOENT"); } };
  assert.equal(personaLinkExecutable(undefined, opts), join(homedir(), ".persona", "bin", name));
  assert.notEqual(homedir(), "");
});

test("mac-service.json and PERSONA_HOME resolve the state directory and executable", () => {
  const tempHome = mkdtempSync(join(tmpdir(), "persona-link-test-"));
  try {
    const customXdg = join(tempHome, "xdg");
    const serviceRoot = join(tempHome, ".persona-custom");
    const profileFile = macServiceProfilePath(tempHome, { XDG_CONFIG_HOME: customXdg });
    mkdirSync(join(customXdg, "persona"), { recursive: true });
    writeFileSync(profileFile, JSON.stringify({ persona_home: serviceRoot }), "utf8");

    const env = { XDG_CONFIG_HOME: customXdg };
    assert.equal(personaLinkDataDir(tempHome, { env, platform: "darwin" }), serviceRoot);
    assert.deepEqual(personaLinkEnvironment(tempHome, { env, platform: "darwin" }), {
      ...env,
      PERSONA_HOME: serviceRoot,
    });

    // Linux/Windows ignore mac-service.json.
    assert.equal(personaLinkDataDir(tempHome, { env, platform: "linux" }), join(tempHome, ".persona"));
    assert.deepEqual(personaLinkEnvironment(tempHome, { env, platform: "linux" }), env);

    // Explicit PERSONA_HOME wins over mac-service.json.
    const explicitRoot = join(tempHome, ".persona-explicit");
    const explicitEnv = { ...env, PERSONA_HOME: explicitRoot };
    assert.equal(personaLinkDataDir(tempHome, { env: explicitEnv, platform: "darwin" }), explicitRoot);
    assert.deepEqual(personaLinkEnvironment(tempHome, { env: explicitEnv, platform: "darwin" }), explicitEnv);

    // When <persona_home>/bin/persona-link does not exist, darwin falls back to the app bundle helper.
    const bundled = join(tempHome, "Applications", "Persona Link.app", "Contents", "Helpers", "persona-link");
    mkdirSync(join(tempHome, "Applications", "Persona Link.app", "Contents", "Helpers"), { recursive: true });
    writeFileSync(bundled, "#!/bin/sh\n", "utf8");
    chmodSync(bundled, 0o755);

    assert.equal(
      personaLinkExecutable(tempHome, { env, platform: "darwin", bundledExecutable: bundled }),
      bundled,
    );
    assert.equal(
      linkInstalled(tempHome, { env, platform: "darwin", bundledExecutable: bundled }),
      true,
    );

    // Non-darwin platforms do not fall back to the macOS .app bundle.
    assert.equal(
      personaLinkExecutable(tempHome, { env, platform: "linux", bundledExecutable: bundled }),
      join(tempHome, ".persona", "bin", "persona-link"),
    );

    // Existing <persona_home>/bin/persona-link preserves precedence over the bundled helper.
    const installed = join(serviceRoot, "bin", "persona-link");
    mkdirSync(join(serviceRoot, "bin"), { recursive: true });
    writeFileSync(installed, "#!/bin/sh\n", "utf8");
    chmodSync(installed, 0o755);

    assert.equal(
      personaLinkExecutable(tempHome, { env, platform: "darwin", bundledExecutable: bundled }),
      installed,
    );
  } finally {
    rmSync(tempHome, { recursive: true, force: true });
  }
});

test("invalid mac-service.json payloads fall back cleanly and bundled constant stays canonical", () => {
  assert.equal(MAC_BUNDLED_PERSONA_LINK, "/Applications/Persona Link.app/Contents/Helpers/persona-link");
  for (const bad of ["{bad", "{}", "{\"persona_home\":\"relative\"}", "{\"persona_home\":\"/tmp/../escape\"}", "{\"persona_home\":\"/\"}"]) {
    const exe = personaLinkExecutable("/Users/example", {
      env: {},
      platform: "darwin",
      readFile: () => bad,
      exists: path => path === MAC_BUNDLED_PERSONA_LINK,
    });
    assert.equal(exe, MAC_BUNDLED_PERSONA_LINK);
    assert.equal(
      personaLinkDataDir("/Users/example", { env: {}, platform: "darwin", readFile: () => bad }),
      join("/Users/example", ".persona"),
    );
  }
});
