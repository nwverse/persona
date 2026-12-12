// Proportionally scaled 1:1 preview stage container for the Interface Layout workbench.
import type { RefObject } from "react";
import type { UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import type { PageArrangement } from "../../SidebarPageList";
import { InterfaceLayoutPreview } from "../InterfaceLayoutPreview";
import type { WorkbenchScene } from "../interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";

export interface WorkbenchStageProps {
  stageViewportRef: RefObject<HTMLDivElement | null>;
  previewDark: boolean;
  baseW: number;
  baseH: number;
  effectiveScale: number;
  scaledW: number;
  scaledH: number;
  zoomPercent: number;
  assistantName: string;
  formFactor: UIPlacementFormFactor;
  scene: WorkbenchScene;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  navArrangement: PageArrangement;
  activeRegionId: string;
  focusedItemId: string | null;
  showHidden: boolean;
  pinnedSavedPrompts: readonly { id: string; name: string }[];
  onSelectZone: (regionId: string, anchor: HTMLElement | null) => void;
  onSelectItem: (regionId: string, itemId: string, anchor: HTMLElement | null) => void;
}

export function WorkbenchStage({
  stageViewportRef,
  previewDark,
  baseW,
  baseH,
  effectiveScale,
  scaledW,
  scaledH,
  zoomPercent,
  assistantName,
  formFactor,
  scene,
  regionsById,
  navArrangement,
  activeRegionId,
  focusedItemId,
  showHidden,
  pinnedSavedPrompts,
  onSelectZone,
  onSelectItem,
}: WorkbenchStageProps) {
  return (
    <div
      ref={stageViewportRef}
      className={previewDark ? "uil-stage-viewport dark" : "uil-stage-viewport"}
      data-theme={previewDark ? "dark" : "light"}
      data-testid="uil-canvas"
      data-zoom={String(zoomPercent)}
    >
      <div
        className="uil-scale-box"
        data-testid="uil-scale-box"
        style={{ width: scaledW, height: scaledH }}
      >
        <div
          className="uil-scale-inner"
          style={{
            width: baseW,
            height: baseH,
            transform: `scale(${effectiveScale})`,
          }}
        >
          <InterfaceLayoutPreview
            assistantName={assistantName}
            formFactor={formFactor}
            scene={scene}
            regionsById={regionsById}
            navArrangement={navArrangement}
            activeRegionId={activeRegionId}
            focusedItemId={focusedItemId}
            showHidden={showHidden}
            pinnedSavedPrompts={pinnedSavedPrompts}
            onSelectZone={onSelectZone}
            onSelectItem={onSelectItem}
          />
        </div>
      </div>
    </div>
  );
}
