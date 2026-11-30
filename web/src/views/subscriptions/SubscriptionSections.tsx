import { useState } from "react";
import { t } from "../../i18n";
import { ViewSections } from "../extensions/ViewBody";
import type { ExtensionSectionsProps } from "../settings/ExtensionView";
import { Disclosure } from "../settings/ProviderFields";

const ADVANCED_SECTIONS = new Set(["map"]);
const SETUP_SECTIONS = new Set(["args", "kind"]);

/** Keeps subscription setup's engineering mappings available without putting them in the everyday path. */
export function SubscriptionSections(props: ExtensionSectionsProps) {
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const { view } = props;
  const advanced = view.sections.filter((section) => ADVANCED_SECTIONS.has(section.key ?? ""));
  const setup = view.sections.some((section) => SETUP_SECTIONS.has(section.key ?? ""));
  if (!setup) return <ViewSections {...props} />;
  const notice = (
    <p data-initial-sync-scope="subscription" className="mx-1 rounded-control bg-inset px-3 py-2.5 text-meta leading-relaxed text-ink-2 shadow-hairline">
      {t("external-sources.initial_sync_subscription")}
    </p>
  );
  if (!advanced.length) return <>{notice}<ViewSections {...props} /></>;
  const configured = advanced.some((section) => section.items.some((item) =>
    item.type === "field" && item.name && (props.values[item.name] ?? item.value),
  ));
  return (
    <>
      {notice}
      {view.sections.map((section, index) => {
        const key = section.key ?? index;
        const sectionView = { ...view, sections: [section] };
        if (!ADVANCED_SECTIONS.has(section.key ?? "")) return <ViewSections key={key} {...props} view={sectionView} />;
        return (
          <div key={key} data-advanced-settings="mapping">
            <Disclosure title={t("external-sources.advanced")} open={advancedOpen} onToggle={() => setAdvancedOpen((open) => !open)}
              badge={configured ? t("external-sources.advanced_configured") : undefined}>
              <ViewSections {...props} view={sectionView} />
            </Disclosure>
          </div>
        );
      })}
    </>
  );
}
