// Antigravity remote agents (`agy --remote-agent`): conversations that run in a hosted remote project instead of on this
// computer. A remote agent runs as its own companion instance (its own runtime id, launcher and session prefix) that
// declares caps.remote_agent, so the node gives it the remote posture (no local environment, memory_read/memory_write,
// writes always confirmed, no "always allow" keys). caps.remote_agent is per connection and the node latches it on every
// session the connection lists, so it must never be declared on the shared `agy` runtime id.
//
// The companion drives agy over ACP. Up to at least agy 1.5.22, `--remote-agent` exists only on the interactive top-level
// command: `agy acp` rejects it and `agy --remote-agent -p` says "does not support --print yet". The instance therefore
// starts only when probeRemoteAgent proves the installed agy's ACP server lists the flag, and fails closed otherwise.
// docs/integrations/runtimes.md "Antigravity remote agents".
import { spawn } from "node:child_process";

export const REMOTE_RUNTIME = "agy-remote";
export const REMOTE_LAUNCHER = "agy-remote";
export const REMOTE_DISPLAY_NAME = "Antigravity Remote";
export const REMOTE_PREFIX = "agyr-";
export const REMOTE_FLAG = "--remote-agent";
const PROJECT_FLAG = "--project";
// A project id or name: letters, digits and the separators Google Cloud project ids and display names use; never a flag.
const PROJECT_RE = /^[A-Za-z0-9][A-Za-z0-9 _.:-]{0,127}$/;
const PROBE_TIMEOUT_MS = 10_000;
const HELP_LIMIT = 256 * 1024;

/** The flags a `--help` text lists: every `--name` that starts a line's first column of flags. */
export function helpFlags(text) {
  const flags = new Set();
  for (const line of String(text ?? "").split(/\r?\n/)) {
    const m = /^\s*(?:-[A-Za-z],\s*)?(--[A-Za-z0-9][A-Za-z0-9_-]*)(?:[\s=]|$)/.exec(line);
    if (m) flags.add(m[1]);
  }
  return flags;
}

/**
 * Whether the installed agy's ACP server accepts --remote-agent (and --project).
 * @param {{agyBin?: string, run?: (bin: string, args: string[]) => Promise<{code: number|null, stdout: string, stderr: string}>}} [opts]
 * @returns {Promise<{state: "supported"|"unsupported"|"unverified", detail: string, project: boolean}>}
 */
export async function probeRemoteAgent(opts = {}) {
  const bin = opts.agyBin || "agy";
  const run = opts.run ?? runHelp;
  let out;
  try {
    out = await run(bin, ["acp", "--help"]);
  } catch (err) {
    return { state: "unverified", detail: `could not run ${bin} acp --help: ${err?.message ?? err}`, project: false };
  }
  const flags = helpFlags(`${out?.stdout ?? ""}\n${out?.stderr ?? ""}`);
  if (flags.size === 0) {
    return { state: "unverified", detail: `${bin} acp --help listed no flags (exit ${out?.code})`, project: false };
  }
  if (!flags.has(REMOTE_FLAG)) {
    return {
      state: "unsupported",
      detail: `this agy's ACP server has no ${REMOTE_FLAG}; remote agents only open in agy's own terminal view for now`,
      project: false,
    };
  }
  return { state: "supported", detail: `${bin} acp accepts ${REMOTE_FLAG}`, project: flags.has(PROJECT_FLAG) };
}

/** Normalizes a remote project id or name; "" means the account's default remote project. Throws on anything else. */
export function remoteProject(value) {
  const project = typeof value === "string" ? value.trim() : "";
  if (project && !PROJECT_RE.test(project)) throw new Error("Unsupported Antigravity remote project");
  return project;
}

/** The ACP arguments a remote-agent instance starts agy with. */
export function remoteAcpArgs({ project = "", projectFlag = true } = {}) {
  const p = remoteProject(project);
  if (p && !projectFlag) throw new Error(`this agy's ACP server has no ${PROJECT_FLAG}; leave the remote project unset`);
  return ["acp", REMOTE_FLAG, ...(p ? [PROJECT_FLAG, p] : [])];
}

/** createAgyRuntime options for a remote-agent instance; explicit values (from the command line) win. */
export function remoteInstanceOptions(explicit = {}) {
  const pick = (v, d) => (typeof v === "string" && v.trim() ? v.trim() : d);
  const runtime = pick(explicit.runtime, REMOTE_RUNTIME);
  if (runtime === "agy") throw new Error("An Antigravity remote agent needs its own runtime id, never the shared agy one");
  return {
    remoteAgent: true,
    runtime,
    launcher: pick(explicit.launcher, REMOTE_LAUNCHER),
    displayName: pick(explicit.displayName, REMOTE_DISPLAY_NAME),
    prefix: pick(explicit.prefix, REMOTE_PREFIX),
  };
}

function runHelp(bin, args) {
  return new Promise((resolve, reject) => {
    let child;
    try {
      child = spawn(bin, args, { stdio: ["ignore", "pipe", "pipe"] });
    } catch (err) {
      reject(err);
      return;
    }
    let stdout = "";
    let stderr = "";
    const take = (cur, chunk) => (cur.length < HELP_LIMIT ? cur + chunk.toString("utf8") : cur);
    child.stdout.on("data", (c) => (stdout = take(stdout, c)));
    child.stderr.on("data", (c) => (stderr = take(stderr, c)));
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      reject(new Error(`timed out after ${PROBE_TIMEOUT_MS} ms`));
    }, PROBE_TIMEOUT_MS);
    child.on("error", (err) => {
      clearTimeout(timer);
      reject(err);
    });
    child.on("close", (code) => {
      clearTimeout(timer);
      resolve({ code, stdout, stderr });
    });
  });
}
