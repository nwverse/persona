import { randomBytes } from "node:crypto";
import { copyFileSync, existsSync, mkdirSync, renameSync, rmSync, statSync } from "node:fs";
import { copyFile, mkdir, rename, rm, stat } from "node:fs/promises";
import { join } from "node:path";

// agy keeps only about the newest 500 conversations in a data directory and deletes older ones as new ones are created
// (observed with agy 1.5.12, not documented by agy). Persona's long-lived assistant conversations (the main chat,
// direction leads, the background supervisor) are the oldest ones, so heavy use of the same account deletes them.
// After each of their turns the companion copies the conversation's store into this Persona-owned directory, one copy
// per conversation, and copies it back when agy can no longer find it (docs/integrations/runtimes.md, #24933).
export const BACKUP_DIR_NAME = "persona-conversation-backups";

// The not_found data.reason, and the message, of a conversation whose store agy deleted with no backup to restore.
export const CONVERSATION_MISSING = "conversation_missing";
export const CONVERSATION_MISSING_MESSAGE =
  "This conversation's history was deleted on the computer (Antigravity keeps only its newest conversations), so it cannot continue. Start a new conversation.";

const UUID = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
// The SQLite sidecars travel with the store. A stale -shm is never restored: SQLite rebuilds it from the store and WAL.
const SIDECARS = ["-wal", "-shm"] as const;
// The WAL goes in before the store, so agy never opens the store without it.
const RESTORED = ["-wal", ""] as const;
const COPY_ATTEMPTS = 3;

export interface ConversationBackupOptions {
  agyDir: string;
  root?: string;
  log?: (message: string) => void;
}

export interface ConversationBackups {
  readonly root: string;
  // present reports whether agy still has the conversation's store.
  present(rawId: string): boolean;
  // has reports whether a backup of the conversation exists.
  has(rawId: string): boolean;
  // backup copies the conversation's store into its backup, replacing the previous copy atomically. It resolves false
  // (and logs) when there is nothing to copy or the copy failed, and never rejects.
  backup(rawId: string): Promise<boolean>;
  // schedule runs backup in the background, coalescing calls for a conversation whose backup is already running.
  schedule(rawId: string): void;
  // restore copies a backup back when agy no longer has the conversation's store; true when it did.
  restore(rawId: string): boolean;
  // idle resolves once every scheduled backup has finished (tests and shutdown).
  idle(): Promise<void>;
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function isMissing(error: unknown): boolean {
  const code = (error as NodeJS.ErrnoException | null)?.code;
  return code === "ENOENT" || code === "ENOTDIR";
}

function suffix(): string {
  return `${process.pid}-${randomBytes(6).toString("hex")}`;
}

export function createConversationBackups(options: ConversationBackupOptions): ConversationBackups {
  const conversations = join(options.agyDir, "conversations");
  const root = options.root || join(options.agyDir, BACKUP_DIR_NAME);
  const log = options.log || (() => {});
  const running = new Map<string, Promise<boolean>>();
  const again = new Set<string>();

  const storeOf = (rawId: string) => join(conversations, `${rawId}.db`);
  const backupDirOf = (rawId: string) => join(root, rawId);

  function valid(rawId: string): boolean {
    return typeof rawId === "string" && UUID.test(rawId);
  }

  function present(rawId: string): boolean {
    if (!valid(rawId)) return false;
    try {
      return statSync(storeOf(rawId)).isFile();
    } catch (error) {
      // Anything but a missing file (a permission error, say) is not evidence that agy deleted it.
      return !isMissing(error);
    }
  }

  function has(rawId: string): boolean {
    if (!valid(rawId)) return false;
    try {
      return statSync(join(backupDirOf(rawId), `${rawId}.db`)).isFile();
    } catch {
      return false;
    }
  }

  async function copyOnce(rawId: string, temp: string): Promise<boolean> {
    const store = storeOf(rawId);
    const before = await stat(store);
    await copyFile(store, join(temp, `${rawId}.db`));
    for (const ext of SIDECARS) {
      try {
        await copyFile(`${store}${ext}`, join(temp, `${rawId}.db${ext}`));
      } catch (error) {
        if (!isMissing(error)) throw error;
        await rm(join(temp, `${rawId}.db${ext}`), { force: true });
      }
    }
    const after = await stat(store);
    return before.size === after.size && before.mtimeMs === after.mtimeMs;
  }

  async function runBackup(rawId: string): Promise<boolean> {
    if (!valid(rawId)) return false;
    if (!present(rawId)) return false; // never replace a good backup with nothing
    const temp = join(root, `.tmp-${rawId}-${suffix()}`);
    const old = join(root, `.old-${rawId}-${suffix()}`);
    try {
      await mkdir(root, { recursive: true, mode: 0o700 });
      await mkdir(temp, { mode: 0o700 });
      let settled = false;
      for (let attempt = 0; attempt < COPY_ATTEMPTS && !settled; attempt++) settled = await copyOnce(rawId, temp);
      if (!settled) log(`agy conversation backup (${rawId}): the store kept changing while it was copied; keeping the last copy`);
      try {
        await rename(backupDirOf(rawId), old);
      } catch (error) {
        if (!isMissing(error)) throw error;
      }
      await rename(temp, backupDirOf(rawId));
      return true;
    } catch (error) {
      if (isMissing(error) && !present(rawId)) return false; // agy deleted it mid-copy: keep the previous backup
      log(`agy conversation backup failed (${rawId}): ${errorText(error)}`);
      // A backup moved aside but not replaced goes back.
      if (!existsSync(backupDirOf(rawId)) && existsSync(old)) {
        try {
          renameSync(old, backupDirOf(rawId));
        } catch {}
      }
      return false;
    } finally {
      await rm(temp, { recursive: true, force: true }).catch(() => {});
      await rm(old, { recursive: true, force: true }).catch(() => {});
    }
  }

  function backup(rawId: string): Promise<boolean> {
    const current = running.get(rawId);
    if (current) {
      again.add(rawId);
      return current;
    }
    const flight: Promise<boolean> = (async () => {
      let ok = false;
      do {
        again.delete(rawId);
        ok = await runBackup(rawId).catch((error: unknown) => {
          log(`agy conversation backup failed (${rawId}): ${errorText(error)}`);
          return false;
        });
      } while (again.has(rawId));
      return ok;
    })().finally(() => {
      if (running.get(rawId) === flight) running.delete(rawId);
    });
    running.set(rawId, flight);
    return flight;
  }

  function schedule(rawId: string): void {
    if (!valid(rawId)) return;
    void backup(rawId);
  }

  function restore(rawId: string): boolean {
    if (!valid(rawId) || present(rawId) || !has(rawId)) return false;
    const dir = backupDirOf(rawId);
    const store = storeOf(rawId);
    const placed: string[] = [];
    try {
      mkdirSync(conversations, { recursive: true, mode: 0o700 });
      rmSync(`${store}-shm`, { force: true });
      for (const ext of RESTORED) {
        const from = join(dir, `${rawId}.db${ext}`);
        if (!existsSync(from)) {
          if (ext) rmSync(`${store}${ext}`, { force: true });
          continue;
        }
        const temp = `${store}${ext}.persona-restore-${suffix()}`;
        try {
          copyFileSync(from, temp);
          renameSync(temp, `${store}${ext}`);
          placed.push(`${store}${ext}`);
        } finally {
          rmSync(temp, { force: true });
        }
      }
      log(`agy conversation restored from Persona's backup (${rawId})`);
      return true;
    } catch (error) {
      log(`agy conversation restore failed (${rawId}): ${errorText(error)}`);
      for (const file of placed) rmSync(file, { force: true });
      return false;
    }
  }

  async function idle(): Promise<void> {
    while (running.size > 0) await Promise.allSettled([...running.values()]);
  }

  return { root, present, has, backup, schedule, restore, idle };
}
