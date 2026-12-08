import type { JsonObject } from './Domain';

export const MAX_START_DEFAULTS_RULES = 16;
export const MAX_START_DEFAULTS_CANDIDATES = 16;
export const MAX_START_DEFAULTS_MATCHER_ITEMS = 16;
export const MAX_START_DEFAULTS_MATCHER_BYTES = 128;
export const START_DEFAULTS_ENDPOINT = '/api/v1/assistant/start-defaults';
export const START_DEFAULTS_PREVIEW_ENDPOINT = '/api/v1/assistant/start-defaults/preview';

export interface StartDefaultsMatch {
  supervisor: string[];
  role: string;
  readonly?: boolean;
  directions: string[];
  projects: string[];
}

export interface StartDefaultsCandidate {
  name: string;
  launcher: string;
  model: string;
  effort: string;
  machineId: string;
  workspace: string;
  priority: number;
  weight: number;
}

export interface StartDefaultsThen {
  candidates: StartDefaultsCandidate[];
  launcher: string;
  model: string;
  machineId: string;
  workspace: string;
  effort: string;
  agyMode: string;
  goal: string;
  planFirst?: boolean;
  ultracode?: boolean;
}

export interface StartDefaultsRule {
  appliesWhen: StartDefaultsMatch;
  then: StartDefaultsThen;
}

export interface StartDefaultsPolicy {
  rules: StartDefaultsRule[];
  expiresAt: string;
}

export interface StartFacts {
  supervisor: string;
  role: string;
  readonly: boolean;
  direction: string;
  project: string;
}

export type StartDefaultsMatchScope = 'direction_project' | 'direction' | 'project' | 'global' | 'none';

export interface ResolvedStartDefaults {
  matchedRuleIndex: number;
  scope: StartDefaultsMatchScope;
  rule?: StartDefaultsRule;
  candidate?: StartDefaultsCandidate;
  machineId: string;
  launcher: string;
  model: string;
  workspace: string;
  effort: string;
  agyMode: string;
  goal: string;
}

function asRecord(value: Object | undefined): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function asString(value: Object | undefined): string {
  return typeof value === 'string' ? value.trim() : '';
}

function asBool(value: Object | undefined): boolean | undefined {
  return typeof value === 'boolean' ? value : undefined;
}

function asInt(value: Object | undefined, fallback: number = 0): number {
  return typeof value === 'number' && Number.isFinite(value) ? Math.floor(value) : fallback;
}

function asStringList(value: Object | undefined): string[] {
  if (!Array.isArray(value)) return [];
  const out: string[] = [];
  const seen = new Set<string>();
  for (const item of value) {
    const clean = asString(item);
    if (clean && !seen.has(clean)) {
      seen.add(clean);
      out.push(clean);
    }
  }
  return out;
}

function utf8ByteLength(text: string): number {
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code <= 0x7f) {
      bytes += 1;
    } else if (code <= 0x7ff) {
      bytes += 2;
    } else if (code >= 0xd800 && code <= 0xdbff) {
      bytes += 4;
      i += 1;
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

/**
 * Validates one direction ID or KB project slug matcher identifier matching server `ValidMatcherID`:
 * 1..128 UTF-8 bytes using Unicode letters/numbers or `-`, `_`, `.`, `:`.
 */
export function validMatcherID(id: string): boolean {
  if (!id || utf8ByteLength(id) > MAX_START_DEFAULTS_MATCHER_BYTES) return false;
  return /^[\p{L}\p{N}\-_.:]+$/u.test(id);
}

/** Validates an array of direction or project matcher IDs, returning `''` when valid or an error tag. */
export function validateMatcherIDs(values: string[], maxItems: number = MAX_START_DEFAULTS_MATCHER_ITEMS): string {
  if (values.length > maxItems) return 'too_many_entries';
  const seen = new Set<string>();
  for (const val of values) {
    if (!validMatcherID(val)) return 'invalid_matcher_id';
    if (seen.has(val)) return 'duplicate_matcher_id';
    seen.add(val);
  }
  return '';
}

function parseCandidate(raw: Object | undefined): StartDefaultsCandidate | undefined {
  const rec = asRecord(raw);
  if (!rec) return undefined;
  const name = asString(rec['name']);
  const launcher = asString(rec['launcher']);
  const model = asString(rec['model']);
  const machineId = asString(rec['machine_id']) || asString(rec['machine']);
  const workspace = asString(rec['workspace']) || asString(rec['directory']) || asString(rec['cwd']);
  if (!name && !launcher && !model && !machineId && !workspace) return undefined;
  return {
    name,
    launcher,
    model,
    effort: asString(rec['effort']),
    machineId,
    workspace,
    priority: Math.max(0, asInt(rec['priority'], 0)),
    weight: Math.max(1, asInt(rec['weight'], 1))
  };
}

function parseMatch(raw: Record<string, Object> | undefined): StartDefaultsMatch {
  const rec = raw || {};
  return {
    supervisor: asStringList(rec['supervisor']),
    role: asString(rec['role']),
    readonly: asBool(rec['readonly']),
    directions: asStringList(rec['directions']).filter((id: string) => validMatcherID(id)),
    projects: asStringList(rec['projects']).filter((id: string) => validMatcherID(id))
  };
}

function parseThen(raw: Record<string, Object> | undefined): StartDefaultsThen {
  const rec = raw || {};
  const listRaw = Array.isArray(rec['candidates'])
    ? (rec['candidates'] as Object[])
    : Array.isArray(rec['presets'])
      ? (rec['presets'] as Object[])
      : [];
  const candidates: StartDefaultsCandidate[] = [];
  for (const entry of listRaw) {
    const parsed = parseCandidate(entry);
    if (parsed) candidates.push(parsed);
  }
  return {
    candidates,
    launcher: asString(rec['launcher']),
    model: asString(rec['model']),
    machineId: asString(rec['machine_id']) || asString(rec['machine']),
    workspace: asString(rec['workspace']) || asString(rec['directory']) || asString(rec['cwd']),
    effort: asString(rec['effort']),
    agyMode: asString(rec['agy_mode']),
    goal: asString(rec['goal']),
    planFirst: asBool(rec['plan_first']),
    ultracode: asBool(rec['ultracode'])
  };
}

/** Parses `GET /api/v1/assistant/start-defaults` payload supporting dual-name `applies_when` / `when`. */
export function parseStartDefaultsPolicy(raw: JsonObject | undefined): StartDefaultsPolicy {
  const root = (raw || {}) as Record<string, Object>;
  const policyObj = asRecord(root['policy']) || asRecord(root['start_defaults']) || root;
  const rulesRaw = Array.isArray(policyObj['rules']) ? (policyObj['rules'] as Object[]) : [];
  const rules: StartDefaultsRule[] = [];
  for (const item of rulesRaw) {
    const rec = asRecord(item);
    if (!rec) continue;
    const matchObj = asRecord(rec['applies_when']) || asRecord(rec['when']);
    const thenObj = asRecord(rec['then']);
    if (!thenObj) continue;
    rules.push({
      appliesWhen: parseMatch(matchObj),
      then: parseThen(thenObj)
    });
  }
  return {
    rules,
    expiresAt: asString(policyObj['expires_at'])
  };
}

/** Reports whether `rule.appliesWhen` fits `facts`; empty matchers match anything (`Matches` parity). */
export function matchesStartDefaultsRule(rule: StartDefaultsRule, facts: StartFacts): boolean {
  const m = rule.appliesWhen;
  if (m.supervisor.length > 0 && !m.supervisor.includes(facts.supervisor)) return false;
  if (m.role && m.role !== facts.role) return false;
  if (m.readonly !== undefined && m.readonly !== facts.readonly) return false;
  if (m.directions.length > 0 && (!facts.direction || !m.directions.includes(facts.direction))) return false;
  if (m.projects.length > 0 && (!facts.project || !m.projects.includes(facts.project))) return false;
  return true;
}

/** Scope specificity rank: direction+project (3) > direction (2) > project (1) > global (0). */
export function startDefaultsRuleScope(rule: StartDefaultsRule): StartDefaultsMatchScope {
  const hasDir = rule.appliesWhen.directions.length > 0;
  const hasProj = rule.appliesWhen.projects.length > 0;
  if (hasDir && hasProj) return 'direction_project';
  if (hasDir) return 'direction';
  if (hasProj) return 'project';
  return 'global';
}

function scopeRank(scope: StartDefaultsMatchScope): number {
  if (scope === 'direction_project') return 3;
  if (scope === 'direction') return 2;
  if (scope === 'project') return 1;
  return 0;
}

/** Picks the winning candidate from the highest `priority` group (`PickWeightedIndex` parity). */
export function pickTopPriorityCandidate(
  candidates: StartDefaultsCandidate[],
  roll?: (totalWeight: number) => number
): StartDefaultsCandidate | undefined {
  if (!candidates.length) return undefined;
  let topPriority = candidates[0].priority;
  for (let i = 1; i < candidates.length; i++) {
    if (candidates[i].priority > topPriority) topPriority = candidates[i].priority;
  }
  const topGroup = candidates.filter((c: StartDefaultsCandidate) => c.priority === topPriority);
  if (topGroup.length === 1) return topGroup[0];
  const firstWeight = topGroup[0].weight;
  const weightsDiffer = topGroup.some((c: StartDefaultsCandidate) => c.weight !== firstWeight);
  if (!weightsDiffer || !roll) return topGroup[0];
  let totalWeight = 0;
  for (const c of topGroup) totalWeight += c.weight;
  if (totalWeight <= 0) return topGroup[0];
  let left = Math.max(0, Math.min(totalWeight - 1, Math.floor(roll(totalWeight))));
  for (const c of topGroup) {
    if (left < c.weight) return c;
    left -= c.weight;
  }
  return topGroup[topGroup.length - 1];
}

/**
 * Resolves effective start defaults for direction/project/task facts, evaluating matching
 * direction+project, direction, and project rules ahead of global fallback rules.
 */
export function resolveStartDefaults(
  policy: StartDefaultsPolicy | undefined,
  facts: StartFacts,
  roll?: (totalWeight: number) => number
): ResolvedStartDefaults {
  const empty: ResolvedStartDefaults = {
    matchedRuleIndex: -1,
    scope: 'none',
    machineId: '',
    launcher: '',
    model: '',
    workspace: '',
    effort: '',
    agyMode: '',
    goal: ''
  };
  if (!policy || !policy.rules.length) return empty;

  let bestIndex = -1;
  let bestRank = -1;
  let bestRule: StartDefaultsRule | undefined = undefined;
  for (let i = 0; i < policy.rules.length; i++) {
    const rule = policy.rules[i];
    if (!matchesStartDefaultsRule(rule, facts)) continue;
    const rank = scopeRank(startDefaultsRuleScope(rule));
    if (rank > bestRank) {
      bestRank = rank;
      bestIndex = i;
      bestRule = rule;
      if (rank === 3) break;
    }
  }
  if (!bestRule) return empty;

  const candidate = pickTopPriorityCandidate(bestRule.then.candidates, roll);
  return {
    matchedRuleIndex: bestIndex,
    scope: startDefaultsRuleScope(bestRule),
    rule: bestRule,
    candidate,
    machineId: candidate?.machineId || bestRule.then.machineId || '',
    launcher: candidate?.launcher || bestRule.then.launcher || '',
    model: candidate?.model || bestRule.then.model || '',
    workspace: candidate?.workspace || bestRule.then.workspace || '',
    effort: candidate?.effort || bestRule.then.effort || '',
    agyMode: bestRule.then.agyMode || '',
    goal: bestRule.then.goal || ''
  };
}

/** Builds a `POST /api/v1/assistant/start-defaults/preview` payload with optional direction/project facts. */
export function buildStartDefaultsPreviewBody(facts: Partial<StartFacts>): Record<string, Object> {
  const task: Record<string, Object> = {
    role: (facts.role || '').trim() || 'worker'
  };
  if (facts.supervisor) task['supervisor'] = facts.supervisor.trim();
  if (facts.readonly !== undefined) task['readonly'] = facts.readonly;
  if (facts.direction && validMatcherID(facts.direction.trim())) task['direction'] = facts.direction.trim();
  if (facts.project && validMatcherID(facts.project.trim())) task['project'] = facts.project.trim();
  return { task };
}

/** Returns the resolved default value for a specific picker `kind` (`model`, `launcher`, `workspace`, `effort`). */
export function startDefaultValueForPickerKind(resolved: ResolvedStartDefaults, kind: string): string {
  if (kind === 'model') return resolved.model;
  if (kind === 'launcher') return resolved.launcher;
  if (kind === 'workspace' || kind === 'folder') return resolved.workspace;
  if (kind === 'effort') return resolved.effort;
  if (kind === 'machine') return resolved.machineId;
  return '';
}
