// Where the agy CLI keeps its sign-in, as a metadata-only stamp (#10368, #17860).
//
// agy reads the account once when a process starts, keeps it in memory and writes that account's token back at every
// hourly refresh. A sign-in made after an `agy acp` process started therefore never reaches it. The runtime compares the
// stamp a process started under with the current one to tell when to replace the process.
//
// The stamp is never the credential: on Linux it is the token file's stat, on macOS the attributes of the login-keychain
// item (`security find-generic-password` without -g or -w, which prints no secret). Nothing here reads, logs or copies a
// token.
import { execFile } from "node:child_process";
import { stat } from "node:fs/promises";
import { join } from "node:path";

const TOKEN_FILE = "antigravity-oauth-token",
  KEYCHAIN_SERVICE = "gemini",
  KEYCHAIN_ACCOUNT = "antigravity",
  SECURITY = "/usr/bin/security",
  // `security` exits 44 when the item does not exist.
  KEYCHAIN_MISSING = 44,
  // Only these attribute lines go into the stamp: the item's creation and modification dates.
  KEYCHAIN_DATE = /^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)/;

async function tokenFileStamp(agyDir) {
  try {
    const s = await stat(join(agyDir, TOKEN_FILE));
    return `file:${s.ino}:${s.size}:${s.mtimeMs}`;
  } catch (error) {
    return error?.code === "ENOENT" ? "file:none" : null;
  }
}

/** The login-keychain item's dates, "keychain:none" when there is none, or null when it cannot be read. */
function keychainStamp({ program = SECURITY, timeoutMs = 5e3, execFileImpl = execFile } = {}) {
  return new Promise((resolve) => {
    execFileImpl(
      program,
      ["find-generic-password", "-s", KEYCHAIN_SERVICE, "-a", KEYCHAIN_ACCOUNT],
      { timeout: timeoutMs, maxBuffer: 64 * 1024, encoding: "utf8" },
      (error, stdout) => {
        if (error) return resolve(error.code === KEYCHAIN_MISSING ? "keychain:none" : null);
        const dates = {};
        for (const line of String(stdout).split("\n")) {
          const m = KEYCHAIN_DATE.exec(line);
          m && (dates[m[1]] = m[2]);
        }
        resolve(dates.mdat ? `keychain:${dates.cdat || ""}:${dates.mdat}` : null);
      },
    );
  });
}

/**
 * Returns an async function that answers the current sign-in stamp, or null when part of it could not be read (a
 * transient failure must not look like a new sign-in). `keychain` adds the macOS login-keychain item.
 */
function credentialStampReader({ agyDir, keychain = false, platform = process.platform, security } = {}) {
  const useKeychain = keychain && platform === "darwin";
  return async () => {
    const [file, item] = await Promise.all([tokenFileStamp(agyDir), useKeychain ? keychainStamp(security) : "keychain:off"]);
    return file === null || item === null ? null : `${file} ${item}`;
  };
}

export { credentialStampReader, keychainStamp, tokenFileStamp, KEYCHAIN_ACCOUNT, KEYCHAIN_SERVICE, TOKEN_FILE };
