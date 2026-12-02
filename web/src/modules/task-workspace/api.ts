// HTTP client, scoped snapshot cache, and pure helpers for the Task Workspace module
// (/api/v1/modules/task-workspace/*, #19908 P4-6). Kept inside src/modules/task-workspace so
// zero bytes ship on the first screen or while the module is off.
import { api, ApiError, credentialOwner, enc, onCredentialChange } from "../../lib/api";
import { currentHeaders, MANAGER_HEADER } from "../../lib/manager-choice";
import type {
  TodoBoardCounts,
  TodoBoardEntry,
  TodoBoardProjection,
  TodoBoardSectionKey,
  TodoChildSummary,
} from "../../lib/todo-board-wire";

const PREFIX = "/modules/task-workspace";

export const DEFAULT_STALE_HOURS = 72;

export interface WorkspaceBoardQuery {
  manager?: string;
  direction?: string;
  repository?: string;
  stale?: boolean;
  staleHours?: number;
  signal?: AbortSignal;
  owner?: string;
}

export interface WorkspaceDirectionItem {
  id: string;
  name?: string;
  title?: string;
  project?: string;
  ended_at?: string;
}

export interface WorkspaceRepositoryItem {
  id?: string;
  name?: string;
  canonical_key?: string;
  provider?: string;
  provider_name?: string;
  host?: string;
  owner?: string;
  repo?: string;
  url?: string;
  clone_url?: string;
  purpose?: string;
  task_workflow?: string;
  verification_status?: string;
}

export interface WorkspaceHierarchy {
  task_id: string;
  part_of: string;
  children: string[];
}

export interface WorkspaceFilterOption {
  id: string;
  label: string;
  count?: number;
}

export interface TaskWorkspaceContext {
  bucket?: TodoBoardSectionKey;
  direction?: { id: string; label: string };
  projectLabel?: string;
  repositories: { id: string; label: string; providerName?: string; url?: string }[];
  parentTitle?: string;
  childSummary?: TodoChildSummary;
  foldedCount: number;
}

const EMPTY_COUNTS: TodoBoardCounts = {
  needs_you: 0,
  can_wait: 0,
  in_progress: 0,
  pending_review: 0,
  waiting: 0,
  todo: 0,
  someday: 0,
  done: 0,
  cancelled: 0,
  open_total: 0,
};

function managerHeaders(manager?: string): Record<string, string> | undefined {
  const m = manager?.trim();
  return m ? { [MANAGER_HEADER]: m } : currentHeaders();
}

function authFence(owner?: string): (() => boolean) | undefined {
  return owner ? () => owner === credentialOwner() : undefined;
}

function scopeKey(owner: string, manager?: string): string {
  return `${owner}\u0000${manager?.trim() || ""}`;
}

interface WorkspaceSnapshot {
  board?: TodoBoardProjection;
  directions?: WorkspaceDirectionItem[];
  repositories?: WorkspaceRepositoryItem[];
  fetchedAt: number;
}

const snapshots = new Map<string, WorkspaceSnapshot>();

onCredentialChange(() => {
  snapshots.clear();
});

export function clearWorkspaceCache(): void {
  snapshots.clear();
}

export function getCachedWorkspaceSnapshot(owner: string, manager?: string): WorkspaceSnapshot | undefined {
  return snapshots.get(scopeKey(owner, manager));
}

function mergeSnapshot(owner: string, manager: string | undefined, patch: Partial<WorkspaceSnapshot>): void {
  const key = scopeKey(owner, manager);
  const prev = snapshots.get(key);
  snapshots.set(key, {
    ...prev,
    ...patch,
    fetchedAt: Date.now(),
  });
}

function normalizeBoard(raw: Partial<TodoBoardProjection> | null | undefined): TodoBoardProjection {
  return {
    status_groups: Array.isArray(raw?.status_groups)
      ? raw.status_groups.map((g) => ({
          ...g,
          total_count: typeof g.total_count === "number" ? g.total_count : 0,
          visible_count: typeof g.visible_count === "number" ? g.visible_count : 0,
          entries: Array.isArray(g.entries) ? g.entries : [],
        }))
      : [],
    direction_groups: Array.isArray(raw?.direction_groups)
      ? raw.direction_groups.map((g) => ({
          ...g,
          todo_ids: Array.isArray(g.todo_ids) ? g.todo_ids : [],
        }))
      : [],
    project_groups: Array.isArray(raw?.project_groups)
      ? raw.project_groups.map((g) => ({
          ...g,
          repositories: Array.isArray(g.repositories) ? g.repositories : [],
          todo_ids: Array.isArray(g.todo_ids) ? g.todo_ids : [],
        }))
      : [],
    pending_decisions: Array.isArray(raw?.pending_decisions) ? raw.pending_decisions : [],
    sidebar_tree: Array.isArray(raw?.sidebar_tree) ? raw.sidebar_tree : [],
    counts: { ...EMPTY_COUNTS, ...(raw?.counts ?? {}) },
  };
}

/** Validates a positive finite stale-hours input matching server `boardQuery`. */
export function parseStaleHours(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  const n = Number(trimmed);
  if (!Number.isFinite(n) || n <= 0) return undefined;
  return n;
}

/** True when the Manager returned 404 (module not loaded / disabled on this Manager). */
export function isWorkspaceModuleUnavailableError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404;
}

/** True when the Manager is offline or unreachable (503). */
export function isWorkspaceManagerOfflineError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 503;
}

export async function fetchWorkspaceBoard(opts: WorkspaceBoardQuery = {}): Promise<TodoBoardProjection> {
  const query: Record<string, string> = {};
  const dir = opts.direction?.trim();
  const repo = opts.repository?.trim();
  if (dir) query.direction = dir;
  if (repo) query.repository = repo;
  if (opts.stale) {
    query.stale = "true";
    if (opts.staleHours !== undefined && Number.isFinite(opts.staleHours) && opts.staleHours > 0) {
      query.stale_hours = String(opts.staleHours);
    }
  }
  const raw = await api<TodoBoardProjection>(`${PREFIX}/board`, {
    query: Object.keys(query).length ? query : undefined,
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  const board = normalizeBoard(raw);
  const owner = opts.owner ?? credentialOwner();
  if (!dir && !repo && !opts.stale && owner === credentialOwner()) {
    mergeSnapshot(owner, opts.manager, { board });
  }
  return board;
}

export async function fetchWorkspaceDirections(
  opts: { manager?: string; signal?: AbortSignal; owner?: string } = {},
): Promise<WorkspaceDirectionItem[]> {
  const res = await api<{ directions?: WorkspaceDirectionItem[] }>(`${PREFIX}/directions`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  const directions = Array.isArray(res.directions) ? res.directions : [];
  const owner = opts.owner ?? credentialOwner();
  if (owner === credentialOwner()) {
    mergeSnapshot(owner, opts.manager, { directions });
  }
  return directions;
}

export async function fetchWorkspaceRepositories(
  opts: { manager?: string; signal?: AbortSignal; owner?: string } = {},
): Promise<WorkspaceRepositoryItem[]> {
  const res = await api<{ repositories?: WorkspaceRepositoryItem[] }>(`${PREFIX}/repositories`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  const repositories = Array.isArray(res.repositories) ? res.repositories : [];
  const owner = opts.owner ?? credentialOwner();
  if (owner === credentialOwner()) {
    mergeSnapshot(owner, opts.manager, { repositories });
  }
  return repositories;
}

export async function fetchWorkspaceHierarchy(
  taskId: string,
  opts: { manager?: string; signal?: AbortSignal; owner?: string } = {},
): Promise<WorkspaceHierarchy> {
  const res = await api<Partial<WorkspaceHierarchy>>(`${PREFIX}/hierarchy/${enc(taskId)}`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    task_id: res.task_id || taskId,
    part_of: res.part_of || "",
    children: Array.isArray(res.children) ? res.children : [],
  };
}

export function directionDisplayName(d: WorkspaceDirectionItem): string {
  return d.name?.trim() || d.title?.trim() || d.id;
}

export function repositoryDisplayName(r: WorkspaceRepositoryItem): string {
  const name = r.name?.trim();
  if (name) return name;
  if (r.owner && r.repo) return `${r.owner}/${r.repo}`;
  return r.canonical_key?.trim() || r.url?.trim() || r.id || "";
}

/** Merges direction options from catalog and board groups without duplicates. */
export function buildDirectionOptions(
  board: TodoBoardProjection | null | undefined,
  catalog: readonly WorkspaceDirectionItem[],
): WorkspaceFilterOption[] {
  const byId = new Map<string, WorkspaceFilterOption>();
  for (const d of catalog) {
    if (!d.id || d.ended_at) continue;
    byId.set(d.id, { id: d.id, label: directionDisplayName(d) });
  }
  for (const g of board?.direction_groups ?? []) {
    const id = g.direction_id?.trim();
    if (!id) continue;
    const prev = byId.get(id);
    const label = g.label?.trim() || prev?.label || id;
    byId.set(id, { id, label, count: g.counts.total });
  }
  return [...byId.values()].sort((a, b) => a.label.localeCompare(b.label));
}

/** Merges repository options from catalog and board project groups without duplicates. */
export function buildRepositoryOptions(
  board: TodoBoardProjection | null | undefined,
  catalog: readonly WorkspaceRepositoryItem[],
): WorkspaceFilterOption[] {
  const byId = new Map<string, WorkspaceFilterOption>();
  for (const r of catalog) {
    const id = r.id?.trim();
    if (!id) continue;
    byId.set(id, { id, label: repositoryDisplayName(r) || id });
  }
  for (const pg of board?.project_groups ?? []) {
    for (const r of pg.repositories ?? []) {
      const id = r.repo_id?.trim();
      if (!id) continue;
      const prev = byId.get(id);
      const label = r.label?.trim() || prev?.label || id;
      const count = (prev?.count ?? 0) + pg.counts.total;
      byId.set(id, { id, label, count });
    }
  }
  return [...byId.values()].sort((a, b) => a.label.localeCompare(b.label));
}

/** Extracts lightweight workspace metadata for a single task from the board projection and catalogs. */
export function resolveTaskWorkspaceContext(
  taskId: string,
  board: TodoBoardProjection | null | undefined,
  directions: readonly WorkspaceDirectionItem[],
  repositories: readonly WorkspaceRepositoryItem[],
): TaskWorkspaceContext | null {
  if (!board) return null;
  let bucket: TodoBoardSectionKey | undefined;
  let matchedEntry: TodoBoardEntry | undefined;
  for (const group of board.status_groups) {
    const found = group.entries.find((e) => e.todo_id === taskId);
    if (found) {
      bucket = group.key;
      matchedEntry = found;
      break;
    }
  }

  let direction: { id: string; label: string } | undefined;
  for (const dg of board.direction_groups) {
    const id = dg.direction_id?.trim();
    if (!id) continue;
    if (dg.todo_ids.includes(taskId as never)) {
      const catalogMatch = directions.find((d) => d.id === id);
      direction = {
        id,
        label: dg.label?.trim() || (catalogMatch ? directionDisplayName(catalogMatch) : id),
      };
      break;
    }
  }

  const repoCatalogById = new Map(repositories.filter((r) => r.id).map((r) => [r.id!, r]));
  const repoMap = new Map<string, { id: string; label: string; providerName?: string; url?: string }>();
  let projectLabel: string | undefined;
  for (const pg of board.project_groups ?? []) {
    if (!pg.todo_ids.includes(taskId as never)) continue;
    if (!projectLabel && (pg.label?.trim() || pg.project?.trim())) {
      projectLabel = pg.label?.trim() || pg.project?.trim();
    }
    for (const r of pg.repositories ?? []) {
      const id = r.repo_id?.trim();
      if (!id || repoMap.has(id)) continue;
      const cat = repoCatalogById.get(id);
      repoMap.set(id, {
        id,
        label: r.label?.trim() || (cat ? repositoryDisplayName(cat) : id),
        ...(cat?.provider_name ? { providerName: cat.provider_name } : cat?.provider ? { providerName: cat.provider } : {}),
        ...(cat?.url ? { url: cat.url } : {}),
      });
    }
  }

  const repoList = [...repoMap.values()];
  if (!bucket && !direction && !projectLabel && repoList.length === 0 && !matchedEntry?.parent_title && !matchedEntry?.child_summary) {
    return null;
  }

  return {
    ...(bucket ? { bucket } : {}),
    ...(direction ? { direction } : {}),
    ...(projectLabel ? { projectLabel } : {}),
    repositories: repoList,
    ...(matchedEntry?.parent_title ? { parentTitle: matchedEntry.parent_title } : {}),
    ...(matchedEntry?.child_summary && matchedEntry.child_summary.total > 0 ? { childSummary: matchedEntry.child_summary } : {}),
    foldedCount: matchedEntry?.folded_count ?? 0,
  };
}
