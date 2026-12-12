// Proportional scaling hook for the 1:1 preview stage viewport (#28869 Phase 10-5).
import { useEffect, useMemo, useRef, useState } from "react";
import type { UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import { DESKTOP_BASE_H, DESKTOP_BASE_W, PHONE_BASE_H, PHONE_BASE_W } from "./preview/previewShared";

const EMBEDDED_DESKTOP_MAX_SCALE = 0.64;
const EMBEDDED_PHONE_MAX_HEIGHT = 430;
const FULLSCREEN_MAX_SCALE = 0.88;
export const MIN_SCALE = 0.34;
export const MAX_SCALE = 1.0;
export const ZOOM_STEP = 0.06;

export function useStageScale({
  formFactor,
  fullscreen,
  inspectorOpen,
}: {
  formFactor: UIPlacementFormFactor;
  fullscreen: boolean;
  inspectorOpen: boolean;
}) {
  const [customScale, setCustomScale] = useState<number | null>(null);
  const [stageBox, setStageBox] = useState<{ width: number; height: number }>({ width: 1080, height: 760 });
  const stageViewportRef = useRef<HTMLDivElement>(null);

  const baseW = formFactor === "regular" ? DESKTOP_BASE_W : PHONE_BASE_W;
  const baseH = formFactor === "regular" ? DESKTOP_BASE_H : PHONE_BASE_H;

  useEffect(() => {
    const el = stageViewportRef.current;
    if (!el) return;
    const measure = () => {
      const w = el.clientWidth;
      const h = el.clientHeight;
      if (w > 0) {
        setStageBox((prev) => (prev.width === w && prev.height === h ? prev : { width: w, height: h }));
      }
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [fullscreen, inspectorOpen, formFactor]);

  useEffect(() => {
    setCustomScale(null);
  }, [fullscreen, formFactor]);

  const autoScale = useMemo(() => {
    const availW = Math.max(280, stageBox.width - (fullscreen ? 40 : 32));
    if (fullscreen) {
      const availH = Math.max(280, stageBox.height - 32);
      return Math.max(MIN_SCALE, Math.min(availW / baseW, availH / baseH, FULLSCREEN_MAX_SCALE));
    }
    if (formFactor === "regular") {
      return Math.max(MIN_SCALE, Math.min(availW / baseW, EMBEDDED_DESKTOP_MAX_SCALE));
    }
    return Math.max(MIN_SCALE, Math.min(availW / baseW, EMBEDDED_PHONE_MAX_HEIGHT / baseH));
  }, [baseH, baseW, formFactor, fullscreen, stageBox.height, stageBox.width]);

  const effectiveScale = useMemo(() => {
    const raw = customScale ?? autoScale;
    return Math.max(MIN_SCALE, Math.min(MAX_SCALE, Math.round(raw * 100) / 100));
  }, [autoScale, customScale]);

  const scaledW = Math.round(baseW * effectiveScale);
  const scaledH = Math.round(baseH * effectiveScale);
  const zoomPercent = Math.round(effectiveScale * 100);

  return {
    stageViewportRef,
    baseW,
    baseH,
    effectiveScale,
    scaledW,
    scaledH,
    zoomPercent,
    setCustomScale,
  };
}
