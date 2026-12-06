/**
 * Pure diagnostics and navigation helpers for Chat Power-Reading (`#19529` / Wave 16):
 * - Session context usage & prompt cache hit-rate / expiry chip
 * - Per-reply token usage chip
 * - Unread message separator index
 * - Previous / Next user turn jump index
 */

import { TokenFormat } from './TokenFormat.ts';

export type ContextDiagnosticTier = 'ok' | 'warn' | 'danger';

export interface SessionContextDiagnostic {
  readonly contextTokens: number;
  readonly contextWindow: number;
  readonly usedPercent: number | null;
  readonly tier: ContextDiagnosticTier;
  readonly cacheHitPercent: number | null;
  readonly cacheExpired: boolean;
  readonly compactLabel: string;
}

export interface ModelListPrice {
  readonly input?: number;
  readonly output?: number;
  readonly cache_read?: number;
  readonly cache_write?: number;
  readonly cache_write_1h?: number;
}

export interface ReplyModelTokenBreakdown {
  readonly model: string;
  readonly rawModel: string;
  readonly fast: boolean;
  readonly input: number;
  readonly output: number;
  readonly cacheRead: number;
  readonly cacheWrite: number;
  readonly cacheWrite1h: number;
  readonly total: number;
  readonly costUsd: number | null;
}

export interface ReplyTokenUsage {
  readonly input: number;
  readonly output: number;
  readonly cacheRead: number;
  readonly cacheWrite: number;
  readonly total: number;
  readonly hitRatePercent: number | null;
  readonly compactLabel: string;
  readonly cacheWrite1h: number;
  readonly models: readonly ReplyModelTokenBreakdown[];
  readonly costUsd: number | null;
  readonly hasCache: boolean;
  readonly hitRateExact: number | null;
  readonly lowCache: boolean;
  readonly firstRound: boolean;
  readonly durationMs?: number;
}

export interface ReplyModelCostShare {
  readonly model: string;
  readonly displayName: string;
  readonly costUsd: number;
  readonly costLabel: string;
  readonly share: number;
}

export type ReplyTokenSegmentKind = 'cache_read' | 'cache_write' | 'input' | 'output';

export interface ReplyTokenSegment {
  readonly kind: ReplyTokenSegmentKind;
  readonly count: number;
  readonly formattedCount: string;
  readonly share: number;
  readonly labelKey: string;
}

export interface ReplyCostViewModel {
  readonly totalCostUsd: number | null;
  readonly totalCostLabel: string | null;
  readonly isEstimate: boolean;
  readonly modelCosts: readonly ReplyModelCostShare[];
  readonly showTokens: boolean;
  readonly totalTokens: number;
  readonly formattedTotalTokens: string;
  readonly inputTokens: number;
  readonly outputTokens: number;
  readonly cacheReadTokens: number;
  readonly cacheWriteTokens: number;
  readonly hitRatePercent: number | null;
  readonly hitRateLabel: string;
  readonly segments: readonly ReplyTokenSegment[];
  readonly durationLabel: string;
  readonly singleModelLabel: string;
  readonly modelCount: number;
  readonly lowCache: boolean;
}

export interface ReplyCostViewOptions {
  readonly isPersonaReply: boolean;
  readonly fallbackModel?: string;
  readonly durationMs?: number;
  readonly catalogPrices?: ReadonlyMap<string, ModelListPrice | null>;
}

const LOW_CACHE_MIN_INPUT = 50_000;
const LOW_CACHE_MAX_HIT = 0.2;

export function bareDiagnosticModelId(raw: string): string {
  const id = (raw || '').trim();
  const slash = id.lastIndexOf('/');
  const withoutProvider = slash >= 0 ? id.slice(slash + 1) : id;
  return withoutProvider.replace(/-\d{8}$/, '').replace(/\[1m\]$/i, '');
}

export function replyCostModelDisplayName(raw: string): string {
  const id = (raw || '').trim();
  if (!id || id === '<synthetic>') return '';
  const base = bareDiagnosticModelId(id);
  const claude = /^claude-([a-z]+)-(\d+)(?:-(\d+))?/i.exec(base);
  if (claude) {
    const family = claude[1].charAt(0).toUpperCase() + claude[1].slice(1).toLowerCase();
    const version = claude[3] ? claude[2] + '.' + claude[3] : claude[2];
    const suffix = /\[1m\]$/i.test(id) ? ' (1M)' : '';
    return family + ' ' + version + suffix;
  }
  if (/^gpt-/i.test(base)) {
    return 'GPT-' + base.slice(4);
  }
  const gemini = /^gemini-([0-9.]+)-([a-z0-9-]+)/i.exec(base);
  if (gemini) {
    const variant = gemini[2].split('-').map((p: string) => p.charAt(0).toUpperCase() + p.slice(1)).join(' ');
    return 'Gemini ' + gemini[1] + ' ' + variant;
  }
  return base;
}

export function formatReplyCostUsd(usd: number): string {
  if (!Number.isFinite(usd) || usd < 0) return '$0.00';
  if (usd === 0) return '$0.00';
  return usd >= 0.01 ? '$' + usd.toFixed(2) : '<$0.01';
}

export function formatReplyPercent(fraction: number | null): string | null {
  if (fraction === null || !Number.isFinite(fraction)) return null;
  const pct = Math.min(100, Math.max(0, fraction * 100));
  if (Math.abs(pct - Math.round(pct)) < 0.05) return String(Math.round(pct)) + '%';
  return pct.toFixed(1).replace(/\.0$/, '') + '%';
}

export function formatReplyDuration(ms: number | undefined): string {
  if (ms === undefined || !Number.isFinite(ms) || ms <= 0) return '';
  if (ms < 1000) return String(Math.round(ms)) + 'ms';
  const totalSeconds = Math.floor(ms / 1000);
  const days = Math.floor(totalSeconds / 86400);
  const hours = Math.floor((totalSeconds % 86400) / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  if (days > 0) return `${days}d ${hours}h ${minutes}m`;
  if (hours > 0) return `${hours}h ${minutes}m`;
  if (minutes > 0) return seconds > 0 ? `${minutes}m ${seconds}s` : `${minutes}m`;
  return `${seconds}s`;
}

export interface DiagnosticLineLike {
  readonly id: string;
  readonly role: string;
  readonly at: number;
  readonly seenAt?: number;
  readonly unread?: boolean;
}

function asObj(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function asNonNegInt(raw: Object | undefined): number {
  return typeof raw === 'number' && Number.isFinite(raw) && raw > 0 ? Math.trunc(raw) : 0;
}

export function extractSessionContextDiagnostic(
  sessionData: Object | null | undefined,
  nowMs: number = Date.now()
): SessionContextDiagnostic | null {
  const s = asObj(sessionData);
  if (!s) return null;
  const contextTokens = asNonNegInt(s['context_tokens']);
  const contextWindow = asNonNegInt(s['context_window']);
  const promptCache = asObj(s['prompt_cache']);
  const usageObj = asObj(s['usage']);

  let cacheRead = asNonNegInt(usageObj?.['cache_read']);
  let cacheWrite = asNonNegInt(usageObj?.['cache_write']);
  let inputTokens = asNonNegInt(usageObj?.['in']);
  if (promptCache) {
    if (!cacheRead) cacheRead = asNonNegInt(promptCache['cache_read']);
    if (!cacheWrite) cacheWrite = asNonNegInt(promptCache['cache_write'] ?? promptCache['tokens']);
    if (!inputTokens) inputTokens = asNonNegInt(promptCache['in']);
  }

  let cacheHitPercent: number | null = null;
  if (typeof promptCache?.['hit_rate'] === 'number' && Number.isFinite(promptCache['hit_rate'] as number)) {
    const rawRate = promptCache['hit_rate'] as number;
    cacheHitPercent = Math.round((rawRate <= 1 ? rawRate * 100 : rawRate));
  } else {
    const promptDenom = inputTokens + cacheWrite + cacheRead;
    if (promptDenom > 0 && cacheRead > 0) {
      cacheHitPercent = Math.round((cacheRead / promptDenom) * 100);
    }
  }

  let cacheExpired = false;
  if (typeof promptCache?.['expires_at'] === 'string') {
    const exp = Date.parse(promptCache['expires_at'] as string);
    if (Number.isFinite(exp) && nowMs >= exp) {
      cacheExpired = true;
    }
  }

  if (contextTokens <= 0 && cacheHitPercent === null && !cacheExpired) {
    return null;
  }

  let usedPercent: number | null = null;
  let tier: ContextDiagnosticTier = 'ok';
  if (contextTokens > 0 && contextWindow > 0) {
    usedPercent = Math.min(100, Math.max(0, Math.round((contextTokens / contextWindow) * 100)));
    if (usedPercent >= 90) tier = 'danger';
    else if (usedPercent >= 80) tier = 'warn';
  }

  const parts: string[] = [];
  if (contextTokens > 0 && usedPercent !== null) {
    parts.push(`${TokenFormat.count(contextTokens)} / ${TokenFormat.count(contextWindow)} (${usedPercent}%)`);
  } else if (contextTokens > 0) {
    parts.push(`${TokenFormat.count(contextTokens)} ctx`);
  }
  if (cacheHitPercent !== null) {
    parts.push(`${cacheHitPercent}% cache`);
  } else if (cacheExpired) {
    parts.push('cache expired');
  }

  return {
    contextTokens,
    contextWindow,
    usedPercent,
    tier,
    cacheHitPercent,
    cacheExpired,
    compactLabel: parts.join(' · ')
  };
}

function asNonNegFloat(raw: Object | undefined): number | null {
  return typeof raw === 'number' && Number.isFinite(raw) && raw >= 0 ? raw : null;
}

function asStr(raw: Object | undefined): string {
  return typeof raw === 'string' ? raw.trim() : '';
}

function parseModelPriceObject(raw: Object | undefined): ModelListPrice | null {
  const obj = asObj(raw);
  if (!obj) return null;
  const input = asNonNegFloat(obj['input'] ?? obj['in']);
  const output = asNonNegFloat(obj['output'] ?? obj['out']);
  const cacheRead = asNonNegFloat(obj['cache_read'] ?? obj['cacheRead']);
  const cacheWrite = asNonNegFloat(obj['cache_write'] ?? obj['cacheWrite']);
  const cacheWrite1h = asNonNegFloat(obj['cache_write_1h'] ?? obj['cacheWrite1h']);
  if (input === null && output === null && cacheRead === null && cacheWrite === null && cacheWrite1h === null) {
    return null;
  }
  return {
    input: input ?? undefined,
    output: output ?? undefined,
    cache_read: cacheRead ?? undefined,
    cache_write: cacheWrite ?? undefined,
    cache_write_1h: cacheWrite1h ?? undefined
  };
}

export function parseCatalogPricesResponse(raw: Object | null | undefined): Map<string, ModelListPrice | null> {
  const result = new Map<string, ModelListPrice | null>();
  const root = asObj(raw);
  const models = root && Array.isArray(root['models']) ? (root['models'] as Object[]) : [];
  for (let i = 0; i < models.length; i++) {
    const entry = asObj(models[i]);
    if (!entry) continue;
    const id = bareDiagnosticModelId(asStr(entry['id']));
    if (!id) continue;
    result.set(id, parseModelPriceObject(entry['price']));
  }
  return result;
}

function computeModelCostUsd(model: ReplyModelTokenBreakdown, price: ModelListPrice | null | undefined): number | null {
  if (!price || model.fast) return null;
  if (model.input > 0 && price.input === undefined) return null;
  if (model.output > 0 && price.output === undefined) return null;
  if (model.cacheRead > 0 && price.cache_read === undefined) return null;
  if (model.cacheWrite > 0 && price.cache_write === undefined) return null;
  const write1h = Math.min(model.cacheWrite1h, model.cacheWrite);
  const write1hPrice = price.cache_write_1h ?? price.cache_write ?? 0;
  return (
    model.input * (price.input ?? 0) +
    model.output * (price.output ?? 0) +
    model.cacheRead * (price.cache_read ?? 0) +
    (model.cacheWrite - write1h) * (price.cache_write ?? 0) +
    write1h * write1hPrice
  ) / 1_000_000;
}

export function parseReplyTokenUsage(rawUsage: Object | null | undefined): ReplyTokenUsage | null {
  if (!rawUsage) return null;
  const list: Record<string, Object>[] = [];
  let firstRound = false;
  let rootDurationMs: number | undefined = undefined;
  let rootExplicitCost: number | null = null;

  if (Array.isArray(rawUsage)) {
    for (const entry of rawUsage as Object[]) {
      const obj = asObj(entry);
      if (obj) list.push(obj);
    }
  } else {
    const obj = asObj(rawUsage);
    if (obj) {
      firstRound = obj['first'] === true;
      const dMs = asNonNegInt(obj['duration_ms'] ?? obj['durationMs'] ?? obj['ms']);
      if (dMs > 0) rootDurationMs = dMs;
      rootExplicitCost = asNonNegFloat(obj['cost_usd'] ?? obj['estimated_cost'] ?? obj['total_cost'] ?? obj['cost']);
      const nestedEntries = Array.isArray(obj['entries'])
        ? (obj['entries'] as Object[])
        : Array.isArray(obj['models'])
          ? (obj['models'] as Object[])
          : null;
      if (nestedEntries) {
        for (const entry of nestedEntries) {
          const itemObj = asObj(entry);
          if (itemObj) list.push(itemObj);
        }
      } else {
        list.push(obj);
      }
    }
  }
  if (list.length === 0) return null;

  interface MutableBreakdown {
    model: string;
    rawModel: string;
    fast: boolean;
    input: number;
    output: number;
    cacheRead: number;
    cacheWrite: number;
    cacheWrite1h: number;
    costUsd: number | null;
    hasExplicitCost: boolean;
  }

  const reportBuckets = new Map<string, MutableBreakdown>();
  const modelBuckets = new Map<string, MutableBreakdown>();

  const ensureBucket = (into: Map<string, MutableBreakdown>, key: string, rawModel: string, model: string, fast: boolean): MutableBreakdown => {
    let b = into.get(key);
    if (!b) {
      b = {
        model,
        rawModel,
        fast,
        input: 0,
        output: 0,
        cacheRead: 0,
        cacheWrite: 0,
        cacheWrite1h: 0,
        costUsd: null,
        hasExplicitCost: false
      };
      into.set(key, b);
    }
    return b;
  };

  for (const u of list) {
    const rawModel = asStr(u['model']);
    const model = rawModel ? bareDiagnosticModelId(rawModel) : '';
    const fast = u['fast'] === true;
    const modelKey = `${model}\n${fast ? 1 : 0}`;
    const uIn = asNonNegInt(u['in'] ?? u['input']);
    const uOut = asNonNegInt(u['out'] ?? u['output']);
    const uCR = asNonNegInt(u['cache_read'] ?? u['cacheRead']);
    const uCW = asNonNegInt(u['cache_write'] ?? u['cacheWrite']);
    const uCW1h = asNonNegInt(u['cache_write_1h'] ?? u['cacheWrite1h']);
    const uCost = asNonNegFloat(u['cost_usd'] ?? u['estimated_cost'] ?? u['cost']);
    if (rootDurationMs === undefined) {
      const entryMs = asNonNegInt(u['duration_ms'] ?? u['durationMs'] ?? u['ms']);
      if (entryMs > 0) rootDurationMs = entryMs;
    }

    ensureBucket(modelBuckets, modelKey, rawModel, model, fast);
    const reportId = asStr(u['id']);
    if (reportId) {
      const rep = ensureBucket(reportBuckets, `${reportId}\n${modelKey}`, rawModel, model, fast);
      rep.input = Math.max(rep.input, uIn);
      rep.output = Math.max(rep.output, uOut);
      rep.cacheRead = Math.max(rep.cacheRead, uCR);
      rep.cacheWrite = Math.max(rep.cacheWrite, uCW);
      rep.cacheWrite1h = Math.max(rep.cacheWrite1h, uCW1h);
      if (uCost !== null) {
        rep.costUsd = rep.costUsd === null ? uCost : Math.max(rep.costUsd, uCost);
        rep.hasExplicitCost = true;
      }
    } else {
      const target = modelBuckets.get(modelKey)!;
      target.input += uIn;
      target.output += uOut;
      target.cacheRead += uCR;
      target.cacheWrite += uCW;
      target.cacheWrite1h += uCW1h;
      if (uCost !== null) {
        target.costUsd = (target.costUsd ?? 0) + uCost;
        target.hasExplicitCost = true;
      }
    }
  }

  for (const [rKey, rep] of reportBuckets) {
    const modelKey = rKey.slice(rKey.indexOf('\n') + 1);
    const target = modelBuckets.get(modelKey);
    if (!target) continue;
    target.input += rep.input;
    target.output += rep.output;
    target.cacheRead += rep.cacheRead;
    target.cacheWrite += rep.cacheWrite;
    target.cacheWrite1h += rep.cacheWrite1h;
    if (rep.hasExplicitCost && rep.costUsd !== null) {
      target.costUsd = (target.costUsd ?? 0) + rep.costUsd;
      target.hasExplicitCost = true;
    }
  }

  const models: ReplyModelTokenBreakdown[] = [];
  let input = 0;
  let output = 0;
  let cacheRead = 0;
  let cacheWrite = 0;
  let cacheWrite1h = 0;
  let summedExplicitCost = 0;
  let allModelsHaveExplicitCost = true;

  for (const bucket of modelBuckets.values()) {
    const rowTotal = bucket.input + bucket.output + bucket.cacheRead + bucket.cacheWrite;
    if (rowTotal <= 0) continue;
    input += bucket.input;
    output += bucket.output;
    cacheRead += bucket.cacheRead;
    cacheWrite += bucket.cacheWrite;
    cacheWrite1h += bucket.cacheWrite1h;
    if (bucket.hasExplicitCost && bucket.costUsd !== null) {
      summedExplicitCost += bucket.costUsd;
    } else {
      allModelsHaveExplicitCost = false;
    }
    models.push({
      model: bucket.model,
      rawModel: bucket.rawModel,
      fast: bucket.fast,
      input: bucket.input,
      output: bucket.output,
      cacheRead: bucket.cacheRead,
      cacheWrite: bucket.cacheWrite,
      cacheWrite1h: bucket.cacheWrite1h,
      total: rowTotal,
      costUsd: bucket.hasExplicitCost ? bucket.costUsd : null
    });
  }

  const total = input + output + cacheRead + cacheWrite;
  if (total <= 0) return null;

  const prompt = input + cacheRead + cacheWrite;
  const hasCache = cacheRead > 0 || cacheWrite > 0;
  const hitRateExact = prompt > 0 && hasCache ? cacheRead / prompt : (prompt > 0 && cacheRead > 0 ? cacheRead / prompt : null);
  const hitRatePercent = prompt > 0 && cacheRead > 0 ? Math.round((cacheRead / prompt) * 100) : null;
  const lowCache = !firstRound && prompt >= LOW_CACHE_MIN_INPUT && hitRateExact !== null && hitRateExact < LOW_CACHE_MAX_HIT;

  let costUsd: number | null = null;
  if (models.length > 0 && allModelsHaveExplicitCost) {
    costUsd = summedExplicitCost;
  } else if (rootExplicitCost !== null) {
    costUsd = rootExplicitCost;
  }

  const parts: string[] = [`${TokenFormat.count(total)} tok`];
  if (output > 0) parts.push(`${TokenFormat.count(output)} out`);
  if (hitRatePercent !== null) parts.push(`${hitRatePercent}% cache`);

  return {
    input,
    output,
    cacheRead,
    cacheWrite,
    total,
    hitRatePercent,
    compactLabel: parts.join(' · '),
    cacheWrite1h,
    models,
    costUsd,
    hasCache,
    hitRateExact,
    lowCache,
    firstRound,
    durationMs: rootDurationMs
  };
}

export function collectReplyModelCatalogIds(usage: ReplyTokenUsage | null | undefined, fallbackModel?: string): string[] {
  if (!usage) return [];
  const ids: string[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < usage.models.length; i++) {
    const id = bareDiagnosticModelId(usage.models[i].model || fallbackModel || '');
    if (id && !seen.has(id)) {
      seen.add(id);
      ids.push(id);
    }
  }
  if (ids.length === 0 && fallbackModel) {
    const id = bareDiagnosticModelId(fallbackModel);
    if (id) ids.push(id);
  }
  return ids;
}

export function buildReplyCostViewModel(
  usage: ReplyTokenUsage,
  options: ReplyCostViewOptions
): ReplyCostViewModel {
  const prices = options.catalogPrices;
  const rawModelCosts: { model: string; cost: number }[] = [];
  let costComplete = usage.models.length > 0;
  for (let i = 0; i < usage.models.length; i++) {
    const m = usage.models[i];
    const effectiveModelId = bareDiagnosticModelId(m.model || options.fallbackModel || '');
    const explicit = m.costUsd;
    const fromCatalog = prices && effectiveModelId ? computeModelCostUsd(m, prices.get(effectiveModelId)) : null;
    const resolvedCost = explicit !== null ? explicit : fromCatalog;
    if (resolvedCost === null) {
      costComplete = false;
    } else if (resolvedCost > 0) {
      const key = effectiveModelId || m.model;
      const existing = rawModelCosts.find((item) => item.model === key);
      if (existing) existing.cost += resolvedCost;
      else rawModelCosts.push({ model: key, cost: resolvedCost });
    }
  }

  let totalCostUsd: number | null = null;
  if (costComplete) {
    let sum = 0;
    for (let i = 0; i < rawModelCosts.length; i++) sum += rawModelCosts[i].cost;
    totalCostUsd = sum > 0 ? sum : (usage.costUsd !== null && usage.costUsd > 0 ? usage.costUsd : null);
  } else if (usage.costUsd !== null && usage.costUsd > 0) {
    totalCostUsd = usage.costUsd;
  }

  const priced = totalCostUsd !== null && totalCostUsd > 0;
  const modelCosts: ReplyModelCostShare[] = [];
  if (priced && rawModelCosts.length >= 2) {
    for (let i = 0; i < rawModelCosts.length; i++) {
      const row = rawModelCosts[i];
      modelCosts.push({
        model: row.model,
        displayName: replyCostModelDisplayName(row.model) || row.model,
        costUsd: row.cost,
        costLabel: formatReplyCostUsd(row.cost),
        share: totalCostUsd! > 0 ? Math.min(1, Math.max(0, row.cost / totalCostUsd!)) : 0
      });
    }
  }

  const segmentDefs: { kind: ReplyTokenSegmentKind; count: number; labelKey: string }[] = [
    { kind: 'cache_read', count: usage.cacheRead, labelKey: 'reply_cost_cache_read' },
    { kind: 'cache_write', count: usage.cacheWrite, labelKey: 'reply_cost_cache_write' },
    { kind: 'input', count: usage.input, labelKey: 'reply_cost_input' },
    { kind: 'output', count: usage.output, labelKey: 'reply_cost_output' }
  ];
  const segments: ReplyTokenSegment[] = [];
  for (let i = 0; i < segmentDefs.length; i++) {
    const def = segmentDefs[i];
    if (def.count <= 0) continue;
    segments.push({
      kind: def.kind,
      count: def.count,
      formattedCount: TokenFormat.count(def.count),
      share: usage.total > 0 ? def.count / usage.total : 0,
      labelKey: def.labelKey
    });
  }

  const distinctNames: string[] = [];
  for (let i = 0; i < usage.models.length; i++) {
    const id = usage.models[i].model || options.fallbackModel || '';
    const display = replyCostModelDisplayName(id);
    if (display && !distinctNames.includes(display)) distinctNames.push(display);
  }
  if (distinctNames.length === 0 && options.fallbackModel) {
    const display = replyCostModelDisplayName(options.fallbackModel);
    if (display) distinctNames.push(display);
  }

  const prompt = usage.input + usage.cacheRead + usage.cacheWrite;
  const hitFraction = prompt > 0 && usage.hasCache ? usage.cacheRead / prompt : null;
  const hitLabel = formatReplyPercent(hitFraction) ?? (usage.hitRatePercent !== null ? String(usage.hitRatePercent) + '%' : '');

  const durationLabel = formatReplyDuration(options.durationMs ?? usage.durationMs);

  return {
    totalCostUsd: priced ? totalCostUsd : null,
    totalCostLabel: priced ? formatReplyCostUsd(totalCostUsd!) : null,
    isEstimate: options.isPersonaReply,
    modelCosts,
    showTokens: usage.total > 0,
    totalTokens: usage.total,
    formattedTotalTokens: TokenFormat.count(usage.total),
    inputTokens: usage.input,
    outputTokens: usage.output,
    cacheReadTokens: usage.cacheRead,
    cacheWriteTokens: usage.cacheWrite,
    hitRatePercent: hitFraction !== null ? Math.round(hitFraction * 100) : usage.hitRatePercent,
    hitRateLabel: hitLabel,
    segments,
    durationLabel,
    singleModelLabel: modelCosts.length < 2 && distinctNames.length === 1 ? distinctNames[0] : '',
    modelCount: distinctNames.length,
    lowCache: usage.lowCache
  };
}

export function replyUsageFooterLabel(
  usage: ReplyTokenUsage,
  isPersonaReply: boolean,
  t: (key: string) => string,
  catalogPrices?: ReadonlyMap<string, ModelListPrice | null>,
  fallbackModel?: string
): string {
  const vm = buildReplyCostViewModel(usage, { isPersonaReply, catalogPrices, fallbackModel });
  if (vm.totalCostLabel) {
    return (isPersonaReply ? t('reply_cost_approx_footer') : t('reply_cost_worth_footer'))
      .replace('{amount}', vm.totalCostLabel);
  }
  return usage.compactLabel;
}

export function findFirstUnreadLineIndex(
  lines: readonly DiagnosticLineLike[],
  seenAtMs: number
): number {
  let explicitIdx = -1;
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].unread === true) {
      explicitIdx = i;
      break;
    }
  }
  if (explicitIdx > 0) return explicitIdx;
  if (!Number.isFinite(seenAtMs) || seenAtMs <= 0) return -1;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (line.role !== 'user' && line.at > seenAtMs) {
      // Only show separator when there is at least one earlier message before it
      return i > 0 ? i : -1;
    }
  }
  return -1;
}

export function findAdjacentUserTurnIndex(
  lines: readonly DiagnosticLineLike[],
  currentFirstVisible: number,
  direction: -1 | 1
): number {
  const userIndices: number[] = [];
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].role === 'user') userIndices.push(i);
  }
  if (userIndices.length === 0) return -1;
  if (direction < 0) {
    for (let i = userIndices.length - 1; i >= 0; i--) {
      if (userIndices[i] < currentFirstVisible) return userIndices[i];
    }
    return userIndices[0];
  }
  for (let i = 0; i < userIndices.length; i++) {
    if (userIndices[i] > currentFirstVisible) return userIndices[i];
  }
  return userIndices[userIndices.length - 1];
}
