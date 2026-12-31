import { normalizeTree, type SpaceSupervisor } from "./direction-tree";
import type { SpaceSupervisorProjection } from "./supervisor-projection-wire";

/** Space rows keep their generated contract and never enter direction/sidebar helpers. */
export function normalizeSpaceSupervisors(raw: unknown): SpaceSupervisor[] {
  if (!Array.isArray(raw)) return [];
  return raw.filter((row): row is SpaceSupervisorProjection => Boolean(row) && row.scope === "space" && typeof row.id === "string" && Boolean(row.id) && typeof row.space_slug === "string" && Boolean(row.space_slug))
    .map((row) => {
      const normalized = normalizeTree({ directions: [row] }).directions[0];
      // Private rows carry only state signals. Never draw accidental details from a newer peer.
      return {
        id: row.id,
        scope: row.scope,
        space_slug: row.space_slug,
        ...(row.private === true ? { private: true } : {}),
        name: row.private ? "" : normalized.name,
        counts: normalized.counts,
        running: normalized.running,
        ...(typeof normalized.executing === "boolean" && { executing: normalized.executing }),
        tasks: row.private ? [] : normalized.tasks ?? [],
        ...(!row.private && row.progress ? { progress: row.progress } : {}),
      };
    });
}
