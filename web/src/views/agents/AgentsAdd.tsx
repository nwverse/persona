import { useMemo } from "react";
import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { IconButton } from "../../ui/atoms";
import { SectionAdd } from "../SectionAdd";
import { AGENTS_DIR_NEW_AGENT, projectAgentsDirectory } from "./agents-directory-placements";

/** The full-page staged composer owns + directly. `className`: the section's + (SectionAdd's), not the header's. */
export function AgentsAdd({ onNewAgent, header = false, className, placementId }: { onNewAgent: () => void; onNavigate?: () => void; header?: boolean; className?: string; placementId?: string }) {
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const showNewAgent = useMemo(() => {
    const directory = projectAgentsDirectory(publicPlacements, formFactor);
    return directory.addMenuOrder.includes(AGENTS_DIR_NEW_AGENT);
  }, [publicPlacements, formFactor]);

  if (!showNewAgent) return null;
  return header
    ? (
        /* trigger for projected core/agents.directory-new-agent */
        <IconButton icon="plus" label={t("sidebar.new_agent")} onClick={onNewAgent} />
      )
    : <SectionAdd label={t("sidebar.new_agent")} onClick={onNewAgent} className={className} placementId={placementId} />;
}
