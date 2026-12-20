// Pure presentation helpers for the task outcomes section. No React, no fetch: the components and tests share the
// same rules for unknown evidence, zero denominators, reconciliation and route matching. Missing stays missing:
// nothing here turns null into 0 or a catalog model into a served model.
import { t } from "../i18n";
import { formatNumber } from "../i18n";
import { projectTotal } from "./usage-projects";
import type { OutcomeTask, Rate, TaskOutcomesResponse } from "./dispatch-usage";

/** A rate with a sample count: the UI shows the value plus numerator/denominator; zero denominator is not computable. */
export function rateText(rate: Rate | null | undefined): string {
  if (!rate || rate.value === null || rate.denominator <= 0) return t("dispatch.tasks.rate_na");
  return formatNumber(rate.value, { style: "percent", maximumFractionDigits: 1 });
}

export function rateSample(rate: Rate | null | undefined): string {
  if (!rate) return "0 / 0";
  return `${rate.numerator} / ${rate.denominator}`;
}

/** Seconds → compact minutes/hours, e.g. 18m / 1h 5m. Null stays unknown. */
export function durationText(seconds: number | null | undefined): string {
  if (seconds === null || seconds === undefined) return t("dispatch.tasks.unknown");
  if (seconds < 60) return `${Math.round(seconds)}s`;
  const minutes = Math.round(seconds / 60);
  if (minutes < 60) return `${minutes}m`;
  const h = Math.floor(minutes / 60);
  const m = minutes % 60;
  return m ? `${h}h ${m}m` : `${h}h`;
}

/** Token totals reuse the page's four-kind sum (cache reads included). */
export function taskTokens(task: OutcomeTask): number {
  return projectTotal(task.tokens);
}

/**
 * Net-new tokens a task added: fresh input + cache writes + output. Cache reads are excluded because they are
 * cheap reuse (roughly a tenth of fresh input) and otherwise swamp the real cost — a 97% cache-read share must
 * not read as "the task burned 57B". The four-kind total stays available via {@link taskTokens} / tooltips.
 */
export function taskNetTokens(task: OutcomeTask): number {
  const t = task.tokens;
  return (t.in ?? 0) + (t.cache_write ?? 0) + (t.out ?? 0);
}

/** Cache-read tokens of a task (the cheap reused share), for the auxiliary total hint. */
export function taskCacheReadTokens(task: OutcomeTask): number {
  return task.tokens.cache_read ?? 0;
}

/**
 * Short human-readable model label for dense rows: strip provider/relay prefixes (`relay/model_api/`, `codex/`,
 * `ade/`, `relay/ark/`), a trailing YYYYMMDD date stamp and the trailing `-test` environment tag. The full wire
 * id is retained in the row's `title` tooltip and the detail dialog. Examples:
 * `relay/model_api/seed-serving-dev-test-20261128` → `seed-serving-dev`; `codex/gpt-6.3-astra` → `gpt-6.3-astra`.
 */
export function shortModelName(model: string): string {
  const last = model.split("/").pop() ?? model;
  return last
    .replace(/[-_]?\d{8}(?:-\d+)?$/i, "")
    .replace(/[-_](?:test|testing)$/i, "")
    .trim() || last;
}

/** Compact short labels for every distinct route in a task, preserving first-seen order. */
export function shortRouteLabels(task: OutcomeTask): string[] {
  const seen: string[] = [];
  for (const m of task.models) {
    const label = m.requestedModel || m.reportedModel;
    if (label) {
      const short = shortModelName(label);
      if (!seen.includes(short)) seen.push(short);
    }
  }
  return seen;
}

/** Cache hit rate for a task: cache_read / (in + cache_write + cache_read); undefined without a denominator. */
export function taskCacheHit(task: OutcomeTask): number | undefined {
  const prompt = (task.tokens.in ?? 0) + (task.tokens.cache_write ?? 0) + (task.tokens.cache_read ?? 0);
  return prompt > 0 ? (task.tokens.cache_read ?? 0) / prompt : undefined;
}

export function cacheHitText(task: OutcomeTask): string {
  const hit = taskCacheHit(task);
  return hit === undefined ? t("dispatch.tasks.unknown") : formatNumber(hit, { style: "percent", maximumFractionDigits: 0 });
}

export type EvidenceState = "verified" | "upgraded" | "downgraded" | "unknown";

/**
 * Compare the requested route with served evidence for one model group. The contract separates requested and
 * served; when served evidence is absent the state is unknown (never inferred from the catalog). Downgrade is a
 * string match on the model family plus effort tier; exact comparisons stay in the adapter.
 */
export function evidenceState(m: {
  requestedModel: string | null;
  requestedEffort: string | null;
  servedModel: string | null;
  servedEffort: string | null;
  evidence: string | null;
}): EvidenceState {
  if (!m.servedModel || m.evidence === "none" || m.evidence === "missing") return "unknown";
  if (m.requestedModel && servedMatchesRequest(m.requestedModel, m.servedModel)) {
    if (m.requestedEffort && m.servedEffort && !effortMatches(m.requestedEffort, m.servedEffort)) return "downgraded";
    return "verified";
  }
  if (m.requestedModel && m.servedModel) return "downgraded";
  return "unknown";
}

/** Compare bare model keys after the same folding the hub uses for model keys (lowercase, provider prefixes). */
export function bareModel(key: string): string {
  return key.toLowerCase().split("/").pop()?.replace(/^.*?:/, "") ?? key.toLowerCase();
}

function servedMatchesRequest(requested: string, served: string): boolean {
  const a = bareModel(requested);
  const b = bareModel(served);
  if (a === b) return true;
  // The hub folds date suffixes and a served provider may carry a variant suffix.
  const stem = (s: string) => s.replace(/[-_]?\d{8}(-\d+)?$/, "").replace(/[-_]?(latest|preview|experimental)$/, "");
  return stem(a) === stem(b);
}

function effortMatches(requested: string, served: string): boolean {
  const norm = (s: string) => s.toLowerCase().replace(/[-_\s]/g, "");
  return norm(requested) === norm(served);
}

/** Overall row evidence. A mismatch is an upgrade when the task has a recorded upgrade/handoff; otherwise it is a
 *  downgrade. Without served evidence the state stays unknown. */
export function taskEvidenceState(task: OutcomeTask): EvidenceState {
  if (!task.models.length) return "unknown";
  let sawEvidence = false;
  const upgraded = (task.outcome?.upgrades ?? 0) > 0 || (task.outcome?.handoffs ?? 0) > 0;
  for (const m of task.models) {
    const s = evidenceState(m);
    if (s === "downgraded") return upgraded ? "upgraded" : "downgraded";
    if (s === "verified") sawEvidence = true;
  }
  return sawEvidence ? "verified" : "unknown";
}

/** Route chain label for a task: first requested → the last distinct requested route, preserving first dispatch. */
export function routeChain(task: OutcomeTask): string[] {
  const seen: string[] = [];
  for (const m of task.models) {
    const label = m.requestedModel;
    if (label && !seen.includes(label)) seen.push(label);
  }
  return seen;
}

/** Reconciliation health: a row diff of zero is reconciled; missing rows mean the hub gave no verdict. */
export function reconciliationState(data: TaskOutcomesResponse | null): {
  ok: boolean;
  known: boolean;
  diffTokens: number;
} {
  const r = data?.reconciliation;
  if (!r) return { ok: false, known: false, diffTokens: 0 };
  const diffTokens = r.byTokenType.reduce((sum, row) => sum + Math.abs(row.diff), 0);
  return { ok: r.reconciled && diffTokens === 0, known: true, diffTokens };
}

/** The four token kinds' totals from a reconciliation row set, for the one-line balance strip. */
export function reconciliationTotals(data: TaskOutcomesResponse): { source: number; attributed: number; unattributed: number } {
  const rows = data.reconciliation?.byTokenType ?? [];
  return {
    source: rows.reduce((s, r) => s + r.sourceTotal, 0),
    attributed: rows.reduce((s, r) => s + r.attributed, 0),
    unattributed: rows.reduce((s, r) => s + r.unattributed, 0),
  };
}

/**
 * Net-new consumption (fresh input + cache write + output) and the cache-read share, aggregated across the
 * reconciliation rows. Cache reads are the cheap reused portion; this is the cost-nearest primary figure while
 * {@link reconciliationTotals} keeps the four-kind total (cache reads included) that the balance equation must
 * conserve.
 */
export function reconciliationCostSplit(data: TaskOutcomesResponse): { net: number; cacheRead: number; total: number } {
  const rows = data.reconciliation?.byTokenType ?? [];
  const kind = (tokenType: string, field: "sourceTotal") =>
    rows.filter((r) => r.tokenType === tokenType).reduce((s, r) => s + r[field], 0);
  const input = kind("in", "sourceTotal");
  const cacheWrite = kind("cache_write", "sourceTotal");
  const output = kind("out", "sourceTotal");
  const cacheRead = kind("cache_read", "sourceTotal");
  return { net: input + cacheWrite + output, cacheRead, total: input + cacheWrite + output + cacheRead };
}

/** Task type → localized label. Unknown wire values render the stable key verbatim (never a guessed Chinese name). */
export function taskTypeLabel(type: string): string {
  const key = `dispatch.task_type.${type}`;
  const label = t(key);
  return label === key ? type : label;
}

export function natureLabel(nature: string): string {
  if (nature === "drill") return t("dispatch.nature.drill");
  if (nature === "real") return t("dispatch.nature.real");
  return t("dispatch.nature.unknown");
}

/** Filter chips for the task list. */
export type TaskFilter = "all" | "upgraded" | "unknown" | "open" | "shadow";

export function matchesTaskFilter(task: OutcomeTask, filter: TaskFilter): boolean {
  switch (filter) {
    case "all":
      return true;
    case "upgraded":
      return (task.outcome?.upgrades ?? 0) > 0 || task.models.some((m) => evidenceState(m) === "downgraded");
    case "unknown":
      return taskEvidenceState(task) === "unknown";
    case "open":
      return task.status === "open";
    case "shadow":
      // Shadow differences are not in v1 list data; the filter stays but matches nothing until the hub publishes them.
      return false;
  }
}

/** Cost text: null/unknown never prints 0 or a guessed price. */
export function costText(task: OutcomeTask): string {
  if (task.estimatedCost === null || task.estimatedCost === undefined) return t("dispatch.tasks.cost_unknown");
  const currency = task.costCurrency ?? "USD";
  try {
    return formatNumber(task.estimatedCost, { style: "currency", currency, maximumFractionDigits: 4 });
  } catch {
    return `${task.estimatedCost} ${currency}`;
  }
}
