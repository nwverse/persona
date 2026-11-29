// Settings › Models: one page per layer of execution instead of one long scroll (models-pages.ts names them).
// The page control is the only thing shared; every page keeps the cards and the #settings-* anchors it had.
import { useEffect, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { hubHas, useStore } from "../../lib/store";
import { Segmented } from "../assistant/parts";
import { useExecutionCatalog } from "../execution/hooks";
import { ExecutionChannelsCard } from "./ExecutionChannelsCard";
import { ExecutionPoolsCard } from "./ExecutionPoolsCard";
import { ModelConfiguration } from "./ModelConfiguration";
import { availableModelsPages, shownModelsPage, type ModelsPage } from "./models-pages";
import { RuntimesCard } from "./RuntimesCard";
import { SettingsChapter } from "./SettingsToc";
import { TopologyZonesCard } from "./TopologyZonesCard";

/** The hub announces execution pools (the routes under /api/v1/execution/pools). */
const POOLS_FEATURE = "execution_pools";

const pageLabel = (p: ModelsPage): string =>
  p === "pools" ? t("execution.models_page_pools")
    : p === "connections" ? t("execution.models_page_connections")
      : p === "computers" ? t("execution.models_page_computers")
        : t("execution.models_page_uses");

const pageHint = (p: ModelsPage): string =>
  p === "pools" ? t("execution.models_page_pools_hint")
    : p === "connections" ? t("execution.models_page_connections_hint")
      : p === "computers" ? t("execution.models_page_computers_hint")
        : t("execution.models_page_uses_hint");

export interface ModelsSettingsProps {
  /** The page the address asks for (models-pages.ts requestedModelsPage); null: the hub's first. */
  requested: ModelsPage | null;
  onPage: (page: ModelsPage) => void;
  /** The assistant these pages configure: what a hub was found to lack is forgotten when it changes. */
  manager?: string;
  /** The model providers list, the Settings page's own. */
  providers: ReactNode;
  /** The use open in its dialog, and opening or closing one. */
  purpose: string | null;
  onPurpose: (id: string | null) => void;
  onProviders: () => void;
}

export function ModelsSettings({ requested, onPage, manager, providers, purpose, onPurpose, onProviders }: ModelsSettingsProps) {
  // Until the hub says it has pools the tab is as it was before them, opening on the providers: nothing changes for
  // a hub that never says so.
  const announced = useStore((s) => hubHas(s.features, POOLS_FEATURE));
  // A hub that announces pools while its manager is older answers 404: the card says so, and the page goes.
  const [poolsGone, setPoolsGone] = useState(false);
  useEffect(() => setPoolsGone(false), [manager]);
  const catalog = useExecutionCatalog(undefined, true);
  const pages = availableModelsPages({ pools: announced && !poolsGone, catalog: !catalog.missing });
  const page = shownModelsPage(requested, pages);

  return (
    <div data-models-page={page}>
      {pages.length > 1 && (
        <Segmented<ModelsPage>
          label={t("execution.models_pages_label")}
          value={page}
          compact
          wrap
          options={pages.map((p) => ({ v: p, label: pageLabel(p) }))}
          onChange={onPage}
        />
      )}
      {/* on the titles' margin, not a card's inset (SettingsHint is a card's) */}
      <p className="mt-2 mb-4 px-1 text-submeta leading-relaxed text-ink-3">{pageHint(page)}</p>

      {page === "pools" && (
        <SettingsChapter id="execution-pools" title={t("execution.pools_title")} showHeading={false}>
          <section id="settings-execution-pools" className="scroll-mt-4">
            <ExecutionPoolsCard onMissing={() => setPoolsGone(true)} onConnections={() => onPage("connections")} />
          </section>
        </SettingsChapter>
      )}

      {page === "connections" && <>
        <SettingsChapter id="providers" title={t("settings-nav.tab_providers")} showHeading={false}>
          <section id="settings-providers" className="scroll-mt-4">{providers}</section>
        </SettingsChapter>
        <SettingsChapter id="execution-channels" title={t("execution.channels_title")} showHeading={false}>
          <section id="settings-execution-channels" className="scroll-mt-4"><ExecutionChannelsCard /></section>
        </SettingsChapter>
      </>}

      {page === "computers" && <>
        {/* the four dimensions (docs/assistant/execution-spec.md): the engines each computer runs */}
        <SettingsChapter id="runtimes" title={t("execution.runtimes_title")} showHeading={false}>
          <section id="settings-runtimes" className="scroll-mt-4">
            {/* the catalog read above, once it is in: the card reads its own only while that one is on its way or failed */}
            <RuntimesCard catalog={catalog.loading || catalog.error ? undefined : catalog.catalog} />
          </section>
        </SettingsChapter>
        <SettingsChapter id="execution-zones" title={t("execution.zones_title")} showHeading={false}>
          <section id="settings-execution-zones" className="scroll-mt-4"><TopologyZonesCard /></section>
        </SettingsChapter>
      </>}

      {page === "uses" && (
        <SettingsChapter id="model-config" title={t("settings-nav.tab_model_config")} showHeading={false}>
          <section id="settings-model-config" className="scroll-mt-4">
            {/* no section: the row is on the page in view, which stays where it is (#4282) */}
            <ModelConfiguration open={purpose} onOpen={onPurpose} onProviders={onProviders} />
          </section>
        </SettingsChapter>
      )}
    </div>
  );
}
