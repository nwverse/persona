import { readFileSync, statSync } from "node:fs";

// An agy CLI in a terminal holds an exclusive flock on presence/<conversation>.lock for as long as it has that
// conversation open, and leaves the empty file behind when it exits; the companion's `agy acp` takes none (#13451).
// The companion only reads that lock. Taking it, even a shared lock for an instant, makes a CLI that opens the
// conversation in that instant warn that it is already open and run its whole session without the lock: agy tries
// LOCK_EX|LOCK_NB once and never again (#14561). On Linux the kernel lists held flocks in /proc/locks; elsewhere the
// companion cannot tell, and a presence file whose conversation another process wrote in the last minute counts as open.
// The node reads the same lock the same way (server/internal/node/agentexec/agy/panebind/presence_linux.go).

/** What the companion can tell about a conversation's presence lock without taking it. */
export type LockState =
  /** no presence file: no agy CLI ever opened the conversation */
  | "missing"
  /** an agy CLI has the conversation open */
  | "held"
  /** a CLI opened the conversation once and has closed it */
  | "free"
  /** there is a presence file, and whether it is held cannot be read */
  | "unknown";

/** How long after another process wrote a conversation it counts as at work there. */
export const CLI_WRITE_MS = 60_000;

/** The files /proc/locks lists with an exclusive flock, each as "<major>:<minor>:<inode>" in decimal. */
export function heldFlocks(text: string): Set<string> {
  const held = new Set<string>();
  for (const line of text.split("\n")) {
    // Linux fs/locks.c: "<id>: FLOCK  ADVISORY  WRITE <pid> <major hex>:<minor hex>:<inode> <start> <end>". A waiter's
    // line puts "->" after the id, so its second field is never FLOCK.
    const fields = line.trim().split(/\s+/);
    if (fields.length < 8 || !/^\d+:$/.test(fields[0]!) || fields[1] !== "FLOCK" || fields[3] !== "WRITE") continue;
    const file = /^([\da-f]+):([\da-f]+):(\d+)$/i.exec(fields[5]!);
    if (file) held.add(`${parseInt(file[1]!, 16)}:${parseInt(file[2]!, 16)}:${BigInt(file[3]!)}`);
  }
  return held;
}

/** A Linux file's device and inode as heldFlocks names them; dev is st_dev as the kernel encodes it (glibc's major/minor). */
export function flockKey(dev: bigint, ino: bigint): string {
  const major = ((dev >> 8n) & 0xfffn) | ((dev >> 32n) & ~0xfffn);
  const minor = (dev & 0xffn) | ((dev >> 12n) & ~0xffn);
  return `${major}:${minor}:${ino}`;
}

export interface PresenceProbeOptions {
  /** the system to read the lock for; process.platform when absent */
  platform?: NodeJS.Platform;
  /** the kernel's lock table; /proc/locks when absent */
  procLocks?: string;
  /** how long a read of the lock table answers for every conversation; 1s when absent */
  ttlMs?: number;
  now?: () => number;
}

/**
 * Reads the presence lock of a conversation without taking it. paths are the candidate presence files (agy's data
 * directory and the one that keeps the conversation); the answer is the strongest of theirs: held, unknown, free, missing.
 * fresh reads the lock table again, for a call that would drive the conversation.
 */
export function createPresenceProbe(opts: PresenceProbeOptions = {}): (paths: readonly string[], fresh?: boolean) => LockState {
  const platform = opts.platform ?? process.platform, procLocks = opts.procLocks ?? "/proc/locks";
  const ttlMs = opts.ttlMs ?? 1000, now = opts.now ?? Date.now;
  let table: Set<string> | null = null, readAt = -Infinity;
  const held = (fresh: boolean): Set<string> | null => {
    const at = now();
    if (fresh || at - readAt >= ttlMs) {
      try {
        table = heldFlocks(readFileSync(procLocks, "utf8"));
      } catch {
        table = null;
      }
      readAt = at;
    }
    return table;
  };
  const one = (path: string, fresh: boolean): LockState => {
    let file;
    try {
      file = statSync(path, { bigint: true });
    } catch (error) {
      const { code } = error as NodeJS.ErrnoException;
      return code === "ENOENT" || code === "ENOTDIR" ? "missing" : "unknown";
    }
    if (file.isDirectory()) return "missing";
    if (platform !== "linux") return "unknown";
    // The file is stat-ed before the table is read, as the node does: a CLI that creates the file and takes its lock
    // after the read leaves it missing here, never free.
    const locks = held(fresh);
    if (!locks) return "unknown";
    return locks.has(flockKey(file.dev, file.ino)) ? "held" : "free";
  };
  return (paths, fresh = false) => {
    const rank: LockState[] = ["missing", "free", "unknown", "held"];
    let best: LockState = "missing";
    for (const path of new Set(paths)) {
      const state = one(path, fresh);
      if (rank.indexOf(state) > rank.indexOf(best)) best = state;
      if (best === "held") break;
    }
    return best;
  };
}

/** What a presence lock and the conversation's last write say about an agy CLI on it. */
export interface CliPresence {
  state: LockState;
  /** a CLI has it open: its lock is held, or, where that cannot be read, another process wrote it in the last minute */
  open: boolean;
  /** another process than the companion wrote it in the last minute, while a CLI has it open or may have */
  writing: boolean;
  /** the CLI closed it, or nobody wrote it for a minute */
  settled: boolean;
  /** when writing stops counting, 0 when not writing */
  quietAt: number;
}

/**
 * The CLI's part in a conversation from its presence lock state and when its files were last written (0: never, or not
 * known). ownWrite: the companion's own turn may have written them. undefined for a conversation no CLI ever opened.
 */
export function cliPresence(state: LockState, writtenAt: number, now: number, ownWrite: boolean): CliPresence | undefined {
  if (state === "missing") return undefined;
  const recent = writtenAt > 0 && now - writtenAt < CLI_WRITE_MS;
  const writing = (state === "held" || state === "unknown") && recent && !ownWrite;
  return {
    state,
    open: state === "held" || state === "unknown" && writing,
    writing,
    settled: state === "free" || writtenAt > 0 && !recent,
    quietAt: writing ? writtenAt + CLI_WRITE_MS : 0,
  };
}
