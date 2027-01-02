import { BackgroundProjection, projectionText, projectionTimestamp } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { TranscriptItem } from './Domain.ts';
import type { ActivePendingSignals, UnifiedBackgroundCategory } from './UnifiedBackgroundFold.ts';

const rounds = new BackgroundProjection(4);

export function bindBackgroundFoldCore(worker: ProjectionWorker | undefined): void { rounds.bind(worker); }
export function clearBackgroundFoldCore(): void { rounds.clear(); }

// Only a settled, sourced raw round fits the replay. In particular it cannot represent active
// requests, a server placeholder, clipped input, a page boundary or the local tool ID alias.
function snapshot(items: readonly TranscriptItem[]): string {
  if (!items.length || items.length > 64 || items[0].role !== 'user' || items[0].kind !== 'text') return '';
  const origin = items[0].source;
  if (!origin || typeof origin.kind !== 'string' || origin.owner_quoted || origin.owner_subscribed ||
    !['supervision', 'conversation', 'patrol', 'followup', 'scheduled_task'].includes(origin.kind)) return '';
  const source: Record<string, string> = { 'kind': origin.kind };
  if (origin.kind === 'followup') {
    if (!projectionText(origin.title, 512) || !origin.title.trim()) return '';
    source['title'] = origin.title;
  }
  const rows: Record<string, Object>[] = [];
  const ids = new Set<string>();
  const calls = new Set<string>();
  const pending = new Set<string>();
  let seq = 0;
  let budget = 24576;
  for (const item of items) {
    const timestamp = item.ts;
    if ((!rows.length || timestamp != null) && !projectionTimestamp(timestamp)) return '';
    if (!projectionText(item.id, 256) || !item.id.trim() || ids.has(item.id) ||
      !Number.isSafeInteger(item.seq) || item.seq <= 0 || item.seq < seq || item.wake || item.queued ||
      item.fold || item.task !== undefined || item.toolUseId !== undefined || item.supervision_user ||
      item.injected != null || item.model_refusal != null || item.full_size || item.stored != null ||
      (rows.length && item.source) ||
      (item.role !== 'user' && item.role !== 'assistant' && item.role !== 'system') ||
      !['text', 'thinking', 'notice', 'tool_use', 'tool_result', 'turn_duration'].includes(item.kind) ||
      (rows.length && item.role === 'user' && item.kind === 'text')) return '';
    ids.add(item.id);
    seq = item.seq;
    const row: Record<string, Object> = { 'id': item.id, 'role': item.role, 'kind': item.kind, 'seq': item.seq };
    if (!rows.length) row['source'] = source;
    if (timestamp != null) row['ts'] = timestamp;
    for (const key of ['client_msg_id', 'from', 'text']) {
      const value = item[key];
      if (value == null) continue;
      if (!projectionText(value, budget)) return '';
      budget -= value.length;
      row[key] = value;
    }
    for (const key of ['narration', 'is_error', 'codex_heartbeat_quiet']) {
      const flag = item[key];
      if (flag == null) continue;
      if (typeof flag !== 'boolean') return '';
      row[key] = flag;
    }
    if (item.kind === 'tool_use' || item.kind === 'tool_result') {
      const id = item.tool_use_id;
      if (!projectionText(id, 256) || !id.trim()) return '';
      row['tool_use_id'] = id;
      if (item.kind === 'tool_use') {
        if (calls.has(id) || !projectionText(item.tool_name, 256) || !item.tool_name.trim() ||
          /(?:^|_)(?:persona_call|persona_tool_call)$/.test(item.tool_name.trim())) return '';
        calls.add(id);
        pending.add(id);
        row['tool_name'] = item.tool_name;
        // Only direct scalar arguments are replayable here. Leave nested dispatch envelopes,
        // arbitrary tool arguments and truncation markers on the existing local path.
        const args = item.tool_input;
        if (args != null) {
          if (typeof args !== 'object' || Array.isArray(args)) return '';
          const fields: Record<string, Object> = {};
          const keys = Object.keys(args);
          if (keys.length > 5) return '';
          for (const key of keys) {
            if (!['visibility', 'push_level', 'verdict', 'user_check', 'owner_quote'].includes(key)) return '';
            const value = (args as Record<string, Object>)[key];
            if (value === 'zz_persona_clipped' || (typeof value !== 'boolean' && !projectionText(value, 128))) return '';
            fields[key] = value;
          }
          row['tool_input'] = fields;
        }
      } else if (!pending.delete(id)) return '';
    } else if (item.tool_use_id !== undefined) return '';
    rows.push(row);
  }
  if (pending.size) return '';
  const input: Record<string, Object> = { 'items': rows };
  return JSON.stringify(input);
}

// The native result is eligibility, not a category. Reuse it only for a round that the cold
// reader filed under its own source. A settled approval has a different category and stays local.
export function projectedBackgroundCategory(items: readonly TranscriptItem[], active: ActivePendingSignals | undefined,
  source: UnifiedBackgroundCategory | undefined, pureTS: () => UnifiedBackgroundCategory | undefined): UnifiedBackgroundCategory | undefined {
  if (!rounds.enabled || !source || active?.activeToolUseIds?.size || active?.activeInteractionIds?.size ||
    active?.activePlanIds?.size) return pureTS();
  const input = snapshot(items);
  if (!input || input.length > 65536) return pureTS();
  const eligible = '{"folds":true}';
  if (rounds.cached(input) === eligible) return source;
  const category = pureTS();
  if (rounds.canSubmit && category === source) rounds.read(input, eligible);
  return category;
}
