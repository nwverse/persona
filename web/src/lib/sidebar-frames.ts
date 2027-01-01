// Frame-by-frame fallback and Web Animations sidebar transition runners: loaded lazily off the first screen on
// pointer/focus approach (preloadSidebarMotion) or the first sidebar fold, keeping bezier math, cross-morph styling,
// and macOS bay cutout framing out of app-first.
import { PANEL_GAP } from "./layout";
import { macHeaderInset, sidebarBayCutout } from "./mac-chrome";
import type { MacContourDriver, SidebarMode } from "./sidebar-transition";

// Standard ease-out curve cubic-bezier(0.22, 1, 0.36, 1) solved locally so sidebar-frames does not pull ui/motion.
function sidebarEase(x: number): number {
  if (x <= 0) return 0;
  if (x >= 1) return 1;
  const cx = 3 * 0.22, bx = 3 * (0.36 - 0.22) - cx, ax = 1 - cx - bx;
  const cy = 3 * 1, by = 3 * (1 - 1) - cy, ay = 1 - cy - by;
  let u = x;
  for (let i = 0; i < 6; i++) {
    const f = ((ax * u + bx) * u + cx) * u - x;
    const df = (3 * ax * u + 2 * bx) * u + cx;
    if (Math.abs(df) < 1e-6) break;
    u -= f / df;
  }
  return ((ay * u + by) * u + cy) * u;
}
const clamp01 = (v: number) => (v <= 0 ? 0 : v >= 1 ? 1 : v);

export function paintSidebarFrame(
  p: number,
  fromMode: SidebarMode,
  toMode: SidebarMode,
  fromW: number,
  toW: number,
  railW: number,
  macWindowed: boolean,
  shell: HTMLElement,
  column: HTMLElement,
  mainEl: HTMLElement | null,
  fullLayer: HTMLElement | null,
  railLayer: HTMLElement | null,
  contourDriver: MacContourDriver | null,
): number {
  const e = sidebarEase(p);
  const w = fromW + (toW - fromW) * e;
  column.style.width = `${w.toFixed(2)}px`;
  column.style.overflow = "hidden";
  if (fromMode === "hidden" || toMode === "hidden") {
    const gap = PANEL_GAP * (1 - clamp01(w / railW));
    shell.style.paddingLeft = `${gap.toFixed(2)}px`;
  } else {
    shell.style.removeProperty("padding-left");
  }

  const fx = (el: HTMLElement | null, o: number, x = 0, s = 1) => {
    if (!el) return;
    el.style.opacity = String(o);
    el.style.transform = s === 1 ? `translateX(${x.toFixed(2)}px)` : `translateX(${x.toFixed(2)}px) scale(${s.toFixed(4)})`;
  };

  // Track 2: cross-morph outgoing & incoming layers without text reflow.
  if (fromMode === "expanded" && toMode === "rail") {
    const k = clamp01(p / 0.45);
    const rk = clamp01((p - 0.25) / 0.7);
    fx(fullLayer, 1 - k, -10 * k);
    fx(railLayer, rk, -6 * (1 - rk), 0.96 + 0.04 * rk);
  } else if (fromMode === "rail" && toMode === "expanded") {
    const k = clamp01(p / 0.35);
    const fk = sidebarEase(clamp01((p - 0.18) / 0.82));
    fx(railLayer, 1 - k, 0, 1 - 0.04 * k);
    fx(fullLayer, fk, -12 * (1 - fk));
  } else if (toMode === "hidden") {
    const k = clamp01(p / 0.65);
    fx(fromMode === "expanded" ? fullLayer : railLayer, 1 - k, -10 * e);
  } else if (fromMode === "hidden") {
    const k = sidebarEase(clamp01((p - 0.12) / 0.88));
    fx(toMode === "expanded" ? fullLayer : railLayer, k, -12 * (1 - k));
  }

  // Track 3: dynamic macOS Apple G2 bay cutout & header clearance.
  if (macWindowed) {
    const bx = sidebarBayCutout(w);
    contourDriver?.draw(bx);
    mainEl?.style.setProperty("--mac-header-inset", `${macHeaderInset(bx)}px`);
  }
  return w;
}
