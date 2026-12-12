// Settings v2 › Interface Layout Workbench (#28869 Phase 10-5).
// Thin lazy-loaded composition shell backed by layout-workbench controller hooks, modular views,
// scene-lazy preview canvas, and modular stylesheets.
import { useCallback } from "react";
import { createPortal } from "react-dom";
import { useTheme } from "../theme";
import { ControlFloatBar } from "./layout-workbench/ControlFloatBar";
import { RegionQuickPopover } from "./layout-workbench/RegionQuickPopover";
import { useStageScale } from "./layout-workbench/useStageScale";
import { useWorkbenchController } from "./layout-workbench/useWorkbenchController";
import type { InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";
import { WorkbenchFeed } from "./layout-workbench/WorkbenchFeed";
import { WorkbenchInspector } from "./layout-workbench/WorkbenchInspector";
import { WorkbenchStage } from "./layout-workbench/WorkbenchStage";
import { WorkbenchStatusBanner } from "./layout-workbench/WorkbenchStatusBanner";
import { WorkbenchToolbar } from "./layout-workbench/WorkbenchToolbar";
import "./interface-layout.css";

export type { InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";

export function InterfaceLayoutPage({ onNavigate }: InterfaceLayoutPageProps) {
  const controller = useWorkbenchController({ onNavigate });
  const { navigation, layout, sidebar, status } = controller;
  const {
    formFactor,
    scene,
    fullscreen,
    inspectorOpen,
    showHidden,
    activeRegionId,
    focusedItemId,
    setFloatBar,
    setRegionPopover,
    workbenchRef,
    handleSelectZone,
    handleSelectItem,
  } = navigation;
  const { assistantName, readOnlyReason, regionsById, previewPinnedSavedPrompts } = layout;
  const { navArrangement } = sidebar;
  const { conflictNotice, dismissConflict } = status;

  const liveTheme = useTheme();
  const previewDark =
    liveTheme === "dark" ||
    (liveTheme === "system" &&
      typeof document !== "undefined" &&
      document.documentElement.classList.contains("dark"));

  const handleCanvasInteractStart = useCallback(() => {
    setFloatBar(null);
    setRegionPopover(null);
  }, [setFloatBar, setRegionPopover]);

  const {
    stageViewportRef,
    baseW,
    baseH,
    effectiveScale,
    pan,
    scaledW,
    scaledH,
    zoomPercent,
    isViewModified,
    stepZoom,
    zoomByFactor,
    setPan,
    applyPinchTransform,
    resetView,
  } = useStageScale({
    formFactor,
    fullscreen,
    inspectorOpen,
    scene,
    onInteractStart: handleCanvasInteractStart,
  });

  const statusBannerEl = (
    <WorkbenchStatusBanner
      readOnlyReason={readOnlyReason}
      conflictNotice={conflictNotice}
      onDismissConflict={dismissConflict}
    />
  );

  const topbarEl = (
    <WorkbenchToolbar
      controller={controller}
      previewDark={previewDark}
      effectiveScale={effectiveScale}
      zoomPercent={zoomPercent}
      isViewModified={isViewModified}
      onStepZoom={stepZoom}
      onResetView={resetView}
    />
  );

  const stageEl = (
    <WorkbenchStage
      stageViewportRef={stageViewportRef}
      previewDark={previewDark}
      baseW={baseW}
      baseH={baseH}
      effectiveScale={effectiveScale}
      pan={pan}
      scaledW={scaledW}
      scaledH={scaledH}
      zoomPercent={zoomPercent}
      assistantName={assistantName}
      formFactor={formFactor}
      scene={scene}
      regionsById={regionsById}
      navArrangement={navArrangement}
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      showHidden={showHidden}
      pinnedSavedPrompts={previewPinnedSavedPrompts}
      onPanChange={setPan}
      onZoomByFactor={zoomByFactor}
      onPinchTransform={applyPinchTransform}
      onInteractStart={handleCanvasInteractStart}
      onSelectZone={handleSelectZone}
      onSelectItem={handleSelectItem}
    />
  );

  const workbenchContent = (
    <div
      ref={workbenchRef}
      className="uil-root"
      data-interface-layout-page=""
      data-uil-fullscreen={fullscreen ? "true" : undefined}
      data-testid="interface-layout-page"
    >
      {fullscreen ? (
        <div className="uil-fs-shell">
          {topbarEl}
          {statusBannerEl}
          <div className="uil-fs-body">
            <div className="uil-fs-stage-col">{stageEl}</div>
            {inspectorOpen && (
              <aside className="uil-fs-inspector-col">
                <WorkbenchInspector controller={controller} />
              </aside>
            )}
          </div>
        </div>
      ) : (
        <>
          {statusBannerEl}
          <div className="uil-workbench">
            {topbarEl}
            {stageEl}
          </div>
          <WorkbenchFeed controller={controller} />
        </>
      )}
    </div>
  );

  const overlays = (
    <>
      <ControlFloatBar controller={controller} effectiveScale={effectiveScale} />
      <RegionQuickPopover controller={controller} effectiveScale={effectiveScale} />
    </>
  );

  if (fullscreen && typeof document !== "undefined") {
    return (
      <>
        {createPortal(workbenchContent, document.body)}
        {overlays}
      </>
    );
  }
  return (
    <>
      {workbenchContent}
      {overlays}
    </>
  );
}
