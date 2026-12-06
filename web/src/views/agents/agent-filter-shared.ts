import { DEFAULT_DIMENSION_FILTERS, type AgentDimensionFilters } from "../../lib/agent-chatlist-filter";

export type FilterPage = "root" | "scope" | "harnesses" | "projects" | "models" | "machines";
export type FacetKey = Exclude<FilterPage, "root" | "scope">;

export const FACET_PAGES: { key: FacetKey; labelKey: string }[] = [
  { key: "harnesses", labelKey: "lib-agent-filter.filter_harness" },
  { key: "projects", labelKey: "lib-agent-filter.filter_project" },
  { key: "models", labelKey: "lib-agent-filter.filter_model" },
  { key: "machines", labelKey: "lib-agent-filter.filter_machine" },
];

/** Reset: every filter off, the query too; Search as Code is a mode, its plan bar has its own ×. */
export const resetOf = (f: AgentDimensionFilters): AgentDimensionFilters => ({ ...DEFAULT_DIMENSION_FILTERS, searchAsCode: f.searchAsCode, customPlanCode: f.customPlanCode });
