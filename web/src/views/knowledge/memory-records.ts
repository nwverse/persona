// The manager's owner-only memory record projection.
export type RecordKind = "note" | "fact" | "preference" | "feedback" | "rule" | "decision" | "experience" | "lesson" | "unknown";
export type RecordStatus = "saved" | "active" | "published" | "superseded" | "expired" | "wrong" | "stale" | "unknown";
export type RecordSource = "memory_file" | "ledger" | "project_memory" | "project_lesson" | "agent_note" | "knowledge";
export type RecordScopeKind = "space" | "project" | "topic" | "limited";
export interface RecordRef {
  id: string;
  name: string;
}
interface RecordPlace {
  kind: string;
  id: string;
  name?: string;
}
export interface MemoryRecord {
  id: string;
  kind: RecordKind;
  status: RecordStatus;
  title: string;
  text: string;
  description?: string;
  category?: string;
  updated_at?: string;
  scope: {
    space: string;
    kind: RecordScopeKind;
    projects?: RecordRef[];
    topic?: RecordRef;
    machines?: string[];
    executor?: string;
    personal?: boolean;
    always?: boolean;
    repos?: string[];
    dirs?: string[];
    where?: { mode: string; places?: RecordPlace[]; excluded?: RecordPlace[]; reincluded?: RecordPlace[] };
    who?: { mode: string; executors?: string[] };
    when?: { mode: string; start?: string; end?: { date?: string; label?: string; event?: string } };
  };
  source: {
    kind: RecordSource;
    name?: string;
    location?: string;
    quote?: string;
    kb_kind?: string;
    kb_id?: string;
    machine?: string;
    session?: string;
    message?: string;
    todo_ids?: string[];
  };
  actions: {
    correct: "none" | "edit" | "mark_wrong";
    forget: "none" | "delete_file" | "retire";
    max_characters?: number;
  };
  revision?: string;
  truncated?: boolean;
}
export interface MemoryRecordsResponse {
  records: MemoryRecord[];
  spaces: RecordRef[];
  projects: RecordRef[];
  unavailable?: RecordSource[];
  next?: string;
}
export interface MemoryRecordAuth {
  token: string;
  tokenOwner: string;
  headers: Record<string, string>;
}
