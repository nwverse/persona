import { BackgroundProjection, projectionText, projectionTimestamp } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';

// Triage is the to-do list SOP, not the session reminder switches or Inbox unread counts.
const related = new BackgroundProjection(32);

export function bindTriageCore(worker: ProjectionWorker | undefined): void { related.bind(worker); }
export function clearTriageCore(): void { related.clear(); }

interface RelatedKeys {
  keys: string[];
}

function request(todo: Object, includePlan: boolean): string {
  if (!todo || typeof todo !== 'object' || Array.isArray(todo)) return '';
  const row = todo as Record<string, Object>;
  const id = row['id'], title = row['title'], created = row['created_at'], updated = row['updated_at'];
  const pr = row['pr_url'], plan = includePlan ? row['plan_id'] : undefined;
  if (!projectionText(id, 512) || !id.trim() || !projectionText(title, 2048) ||
    !projectionTimestamp(created) || !projectionTimestamp(updated) ||
    (pr != null && !projectionText(pr, 2048)) || (plan != null && (!projectionText(plan, 512) || plan !== plan.trim()))) return '';
  // An open replacement cannot match on plan alone. Keep that field out of the work-only snapshot.
  const fields: Record<string, Object> = { 'id': id, 'title': title, 'created_at': created, 'updated_at': updated };
  if (pr != null) fields['pr_url'] = pr;
  if (plan != null) fields['plan_id'] = plan;
  const input: Record<string, Object> = { 'todo': fields };
  const query: Record<string, Object> = { 'operation': 'related', 'input': input };
  return JSON.stringify(query);
}

export function projectedTodoKeys(todo: Object, includePlan: boolean, pureTS: () => string[]): string[] {
  if (!related.enabled) return pureTS();
  const input = request(todo, includePlan);
  if (!input) return pureTS();
  const hit = related.cached(input);
  if (hit) {
    // Only the exact serialized cold answer can enter the cache. Return a fresh array for this union.
    const value = JSON.parse(hit) as RelatedKeys;
    return value.keys;
  }
  const keys = pureTS();
  if (related.canSubmit) {
    // Issue boundaries and Unicode normalization can differ; even key order must agree.
    const expected: RelatedKeys = { keys: keys };
    related.read(input, JSON.stringify(expected));
  }
  return keys;
}
