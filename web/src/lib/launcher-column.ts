// The on-demand launcher column reuses the existing setup and family projection (#10249).
import { panelSections, sameSetup, type SectionsInput, type PanelSection, type PanelRow } from "./model-panel";
import { withAgyStacks } from "./agy-account-group";

/** Launcher-first projection. Preserve row setup and family rules without promoting models out of their launcher. */
export function launcherSections(
  input: Omit<SectionsInput, "view">,
): PanelSection[] {
  return input.providers.map((provider) => {
    const section = panelSections({
      ...input,
      view: { kind: "provider", provider: provider.id },
      query: "",
    }).find((s) => s.kind === "provider");
    return (
      section ?? {
        key: `provider:${provider.id}`,
        kind: "provider",
        provider,
        rows: [],
      }
    );
  });
}

/**
 * Distinct saved setups, favorites first, then recent.
 * All saved favorites are always kept so a 4th+ favorite is never silently dropped; recent setups deduplicated against
 * favorites fill the remaining quick-pick slots (up to `maxRecent` total when favorites are fewer, or up to `recentCap`
 * extra recent rows when `recentCap` is set for the dedicated "Recent and favorites" view).
 */
export function quickPicks(
  input: Omit<SectionsInput, "view">,
  options?: { recentCap?: number },
): PanelRow[] {
  const favorites = panelSections({
    ...input,
    query: "",
    view: { kind: "favorites" },
  }).flatMap((s) => s.rows);
  const recent = panelSections({
    ...input,
    query: "",
    view: { kind: "recent" },
  }).flatMap((s) => s.rows);
  const distinctFavs = favorites.filter(
    (row, i) => !favorites.slice(0, i).some((before) => sameSetup(before.setup, row.setup)),
  );
  const distinctRecent = recent.filter(
    (row, i) =>
      !distinctFavs.some((fav) => sameSetup(fav.setup, row.setup)) &&
      !recent.slice(0, i).some((before) => sameSetup(before.setup, row.setup)),
  );
  const recentLimit = options?.recentCap !== undefined ? options.recentCap : Math.max(0, 3 - distinctFavs.length);
  return [...distinctFavs, ...distinctRecent.slice(0, recentLimit)];
}

/** Search is one flat model list in provider order, with no family headings or recommended duplicates. */
export function launcherSearch(input: Omit<SectionsInput, "view">): PanelRow[] {
  return withAgyStacks(panelSections({
    ...input,
    promote: false,
    view: { kind: "all" },
    presets: [],
  }).filter((s) => s.kind !== "favorites").flatMap((s) => s.rows), input.query.trim());
}
