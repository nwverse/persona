import { statSync, readFileSync } from "node:fs";
import { join } from "node:path";

interface Worker {
  proc: object | null;
  startedAt: number;
  promptInactivityMs: number;
  loadedSessions: ReadonlyMap<string, { loadedAt?: number }>;
  isSessionLoaded(id: string): boolean;
}

interface Task {
  id: string;
  kind: string;
  started_at?: string;
  command?: string;
}

interface Inventory {
  running: readonly Task[];
  runningAll?: readonly Task[];
  invokedSubagents?: ReadonlyMap<string, string>;
}

interface NativeState {
  killed?: boolean;
  status?: string;
}

export const PROBE_MS = 8 * 60_000;
export const FOREGROUND_LIMIT_MS = 16 * 60_000;

export function workFloor(worker: Worker, id: string) {
  return Math.max(worker.startedAt, worker.loadedSessions.get(id)?.loadedAt ?? 0) - 2_000;
}

export function ownedTasks(worker: Worker | undefined, id: string, tasks: Inventory) {
  if (!worker?.proc || !worker.isSessionLoaded(id)) return [];
  const floor = workFloor(worker, id);
  // An undated record can protect a loaded conversation without proving progress.
  return (tasks.runningAll ?? tasks.running).filter(task => !(Date.parse(task.started_at ?? "") < floor));
}

const conversationId = /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i;

function swarmWorkers(file: string, coordinator: string): string[] {
  try {
    if (statSync(file).size > 64 << 10) return [];
    const { members } = JSON.parse(readFileSync(file, "utf8"));
    return Object.values(members ?? {}).flatMap(member => {
      const { conversation_id: id, role, killed } = (member ?? {}) as { conversation_id?: unknown; role?: string; killed?: boolean };
      return typeof id === "string" && conversationId.test(id) && id.toLowerCase() !== coordinator &&
        role !== "coordinator" && killed !== true ? [id.toLowerCase()] : [];
    });
  } catch {
    return [];
  }
}

export function createWorkProgress(dir: string, nativeWorking: (state?: NativeState) => boolean) {
  const generated = (id: string, ...parts: string[]) => join(dir, "brain", id, ".system_generated", ...parts);

  function writtenAt(id: string, requireContent: boolean) {
    const db = join(dir, "conversations", `${id}.db`);
    let latest = 0;
    for (const file of [db, `${db}-wal`, generated(id, "logs", "transcript.jsonl"), generated(id, "logs", "transcript_full.jsonl")]) {
      try {
        const stat = statSync(file);
        if (!requireContent || stat.size > 0) latest = Math.max(latest, stat.mtimeMs);
      } catch (error) {
        const { code } = error as NodeJS.ErrnoException;
        if (code !== "ENOENT" && code !== "ENOTDIR") return 0;
      }
    }
    return latest;
  }

  function swarmProgress(worker: Worker, id: string, states: ReadonlyMap<string, NativeState>) {
    const since = Math.max(Date.now() - (worker.promptInactivityMs || PROBE_MS), workFloor(worker, id));
    return swarmWorkers(generated(id, "swarm", "members.json"), id.toLowerCase()).some(child =>
      nativeWorking(states.get(child)) && writtenAt(child, false) >= since);
  }

  // The worker can own tasks left by another turn, including one in a different loaded session.
  function protectsWorker(worker: Worker, id: string, states: ReadonlyMap<string, NativeState>, inventory: Inventory, finite: boolean) {
    if (states.get(id)?.killed || !worker.isSessionLoaded(id)) return false;
    if (ownedTasks(worker, id, inventory).some(task => !finite || task.command || task.kind === "workflow" || task.kind === "agent")) return true;
    const floor = workFloor(worker, id);
    for (const [child, at] of inventory.invokedSubagents ?? []) {
      if (Date.parse(at) >= floor && nativeWorking(states.get(child))) return true;
    }
    return swarmProgress(worker, id, states);
  }

  return {
    protectsWorker, swarmProgress,
    quiet(id: string) {
      const at = writtenAt(id, false);
      return at > 0 && Date.now() - at >= 60_000;
    },
  };
}
