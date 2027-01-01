import { memo, Suspense, type ComponentProps } from "react";
import type { PageSection } from "../lib/sidebar-pages";
import { onDemand } from "../lib/on-demand";
import type { NavPage } from "./SidebarParts";
import type * as SidebarPageListMod from "./SidebarPageList";

export const MORE_GROUP = "more";
export type PageArrangement = { top: NavPage[]; groups: PageSection<NavPage>[]; more: NavPage[]; ids: string[]; keys: string[] };

export function arrangePageList(sections: PageSection<NavPage>[], more: NavPage[], keys?: string[]): PageArrangement {
  return {
    top: sections.find((g) => !g.id)?.pages ?? [],
    groups: sections.filter((g) => g.id && (g.pages.length > 0 || g.id.startsWith("u:"))),
    more,
    ids: sections.map((g) => g.id),
    keys: keys ?? [...sections.flatMap((g) => g.pages), ...more].map((p) => p.k),
  };
}

export function pageGroupOpen(id: string): boolean {
  let stored: string | null = null;
  try { stored = localStorage.getItem(`fold:pages:${id}`); } catch { /* storage off: the default */ }
  return stored === null ? id !== MORE_GROUP : stored !== "1";
}

export function railPageRuns(list: PageArrangement): { runs: NavPage[][]; tucked: NavPage[] } {
  const runs: NavPage[][] = [list.top];
  const tucked: NavPage[] = [];
  for (const g of list.groups) {
    if (pageGroupOpen(g.id)) runs.push(g.pages);
    else tucked.push(...g.pages);
  }
  if (pageGroupOpen(MORE_GROUP)) runs.push(list.more);
  else tucked.push(...list.more);
  return { runs: runs.filter((r) => r.length > 0), tucked };
}

const pageListMod = onDemand(() => import("./SidebarPageList"));
export const preloadSidebarPageList = () => pageListMod.load();

export const SidebarPageList = memo(function SidebarPageList(
  props: ComponentProps<typeof SidebarPageListMod.SidebarPageList>,
) {
  const mod = pageListMod.useModule(true);
  return mod ? <Suspense fallback={null}><mod.SidebarPageList {...props} /></Suspense> : null;
});
