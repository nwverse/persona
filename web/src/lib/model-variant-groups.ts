
const AGY_EFFORT_LEVELS = new Set(["low", "medium", "high", "xhigh", "max"]);
const AGY_ORCHESTRATOR_RE = /^gemini-(?:pro-)?orchestrator(?:-[a-z0-9-]+)?$/i;

/** Splits a concrete Antigravity effort-variant model ID (preserving any trailing `[1m]` window marker) into its base,
 *  effort suffix, and window marker. Returns undefined for non-variant and Orchestrator IDs. */
export function splitAgyEffortVariant(id: string | undefined): { base: string; effort: string; window: string } | undefined {
  const trimmed = id?.trim();
  if (!trimmed || AGY_ORCHESTRATOR_RE.test(trimmed)) return undefined;
  const windowMatch = /\[1m\]$/i.exec(trimmed);
  const window = windowMatch ? windowMatch[0] : "";
  const core = window ? trimmed.slice(0, -window.length) : trimmed;
  const dash = core.lastIndexOf("-");
  if (dash <= 0) return undefined;
  const effort = core.slice(dash + 1).toLowerCase();
  if (!AGY_EFFORT_LEVELS.has(effort)) return undefined;
  return { base: core.slice(0, dash), effort, window };
}

/** Resolves an effort-suffixed Antigravity model ID (e.g. `gemini-4-neon-medium`) plus an explicit effort level
 *  (`xhigh`) to the concrete sibling variant ID (`gemini-4-neon-xhigh`), preserving any `[1m]` window marker. */
export function resolveAgyEffortVariant(model: string | undefined, effort: string | undefined): string | undefined {
  const eff = effort?.trim().toLowerCase();
  if (!eff || !AGY_EFFORT_LEVELS.has(eff)) return undefined;
  const parts = splitAgyEffortVariant(model);
  if (!parts) return undefined;
  return `${parts.base}-${eff}${parts.window}`;
}
