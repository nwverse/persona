import { ColorMetrics } from '@kit.ArkUI';
import { Colors } from '../design/Colors';
import {
  computeHorizontalEdgeFade,
  smoothstepScrimStops
} from '../core/VisualCraft';
import type { HorizontalEdgeFadeMetrics, SmoothstepStop } from '../core/VisualCraft';

/**
 * Resolves a semantic ResourceColor into an 8-stop smoothstep gradient array (`[ResourceColor, number][]`)
 * matching iOS `EasedFade` (FooterFog.swift) with zero hardcoded hex literals.
 */
export function smoothstepLinearColors(
  baseColor: ResourceColor,
  opaqueToClear: boolean = true,
  solidFraction: number = 0,
  steps: number = 8
): Array<[ResourceColor, number]> {
  const stops: SmoothstepStop[] = smoothstepScrimStops(solidFraction, steps, opaqueToClear);
  let r = 255;
  let g = 255;
  let b = 255;
  let resolved = false;
  try {
    const metrics = ColorMetrics.resourceColor(baseColor);
    r = Math.max(0, Math.min(255, Math.round(metrics.red)));
    g = Math.max(0, Math.min(255, Math.round(metrics.green)));
    b = Math.max(0, Math.min(255, Math.round(metrics.blue)));
    resolved = true;
  } catch (_) {
    resolved = false;
  }
  if (!resolved) {
    return opaqueToClear
      ? [[baseColor, 0], [Color.Transparent, 1]]
      : [[Color.Transparent, 0], [baseColor, 1]];
  }
  const out: Array<[ResourceColor, number]> = [];
  for (let i = 0; i < stops.length; i++) {
    const stop = stops[i];
    const alpha = Math.max(0, Math.min(1, stop.alpha));
    const colorStr = 'rgba(' + String(r) + ',' + String(g) + ',' + String(b) + ',' + alpha.toFixed(3) + ')';
    out.push([colorStr, stop.location]);
  }
  return out;
}

/**
 * Reusable vertical 8-stop smoothstep edge scrim (top or bottom).
 */
@ComponentV2
export struct SmoothstepScrim {
  @Param edge: 'top' | 'bottom' = 'top';
  @Param color: ResourceColor = Colors.canvas;
  @Param scrimHeight: number = 28;
  @Param solidFraction: number = 0;
  @Param identity: string = 'persona.smoothstep_scrim';

  build() {
    Row()
      .width('100%')
      .height(this.scrimHeight)
      .linearGradient({
        direction: this.edge === 'top' ? GradientDirection.Bottom : GradientDirection.Top,
        colors: smoothstepLinearColors(this.color, true, this.solidFraction, 8)
      })
      .hitTestBehavior(HitTestMode.None)
      .accessibilityLevel('no')
      .id(this.identity)
  }
}

/**
 * Dynamic horizontal 8-stop smoothstep edge-fade overlay for chip/filter bars.
 * Shows fade caps only on edges where more horizontal content can be scrolled.
 */
@ComponentV2
export struct HorizontalEdgeFadeOverlay {
  @Param showLeading: boolean = false;
  @Param showTrailing: boolean = false;
  @Param leadingOpacity: number = 1;
  @Param trailingOpacity: number = 1;
  @Param fadeColor: ResourceColor = Colors.grouped;
  @Param fadeWidth: number = 24;
  @Param identity: string = 'persona.edge_fade';

  build() {
    Row() {
      if (this.showLeading && this.fadeWidth > 0) {
        Row()
          .width(this.fadeWidth)
          .height('100%')
          .linearGradient({
            direction: GradientDirection.Right,
            colors: smoothstepLinearColors(this.fadeColor, true, 0, 8)
          })
          .opacity(this.leadingOpacity)
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
          .id(this.identity + '.leading')
      }
      Blank().layoutWeight(1)
      if (this.showTrailing && this.fadeWidth > 0) {
        Row()
          .width(this.fadeWidth)
          .height('100%')
          .linearGradient({
            direction: GradientDirection.Left,
            colors: smoothstepLinearColors(this.fadeColor, true, 0, 8)
          })
          .opacity(this.trailingOpacity)
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
          .id(this.identity + '.trailing')
      }
    }
    .width('100%')
    .height('100%')
    .hitTestBehavior(HitTestMode.None)
    .accessibilityLevel('no')
  }
}

/**
 * Convenience horizontal chip scroller with automatic scroll-driven 8-stop smoothstep EdgeFade.
 */
@ComponentV2
export struct EdgeFadeScroller {
  @Param fadeColor: ResourceColor = Colors.grouped;
  @Param fadeEdgeVp: number = 24;
  @Param identity: string = 'persona.edge_fade_scroller';
  @BuilderParam content: () => void;
  @Local private scrollOffsetX: number = 0;
  @Local private viewportWidth: number = 0;
  @Local private contentWidth: number = 0;
  private scroller: Scroller = new Scroller();

  @Computed get edgeMetrics(): HorizontalEdgeFadeMetrics {
    return computeHorizontalEdgeFade(this.scrollOffsetX, this.contentWidth, this.viewportWidth, this.fadeEdgeVp);
  }

  private syncOffset(): void {
    try {
      const current = this.scroller.currentOffset();
      if (current && Number.isFinite(current.xOffset)) {
        const nextX = Math.max(0, current.xOffset);
        if (Math.abs(nextX - this.scrollOffsetX) > 0.5) {
          this.scrollOffsetX = nextX;
        }
      }
    } catch (_) {}
  }

  build() {
    Stack({ alignContent: Alignment.Center }) {
      Scroll(this.scroller) {
        Row() {
          this.content()
        }
        .onAreaChange((_old: Area, area: Area) => {
          const w = Number(area.width);
          if (Number.isFinite(w) && w > 0 && Math.abs(w - this.contentWidth) > 0.5) {
            this.contentWidth = w;
            this.syncOffset();
          }
        })
      }
      .scrollable(ScrollDirection.Horizontal)
      .scrollBar(BarState.Off)
      .align(Alignment.Start)
      .width('100%')
      .onAreaChange((_old: Area, area: Area) => {
        const w = Number(area.width);
        if (Number.isFinite(w) && w > 0 && Math.abs(w - this.viewportWidth) > 0.5) {
          this.viewportWidth = w;
          this.syncOffset();
        }
      })
      .onDidScroll(() => { this.syncOffset(); })
      .onScrollStop(() => { this.syncOffset(); })
      .id(this.identity)

      if (this.edgeMetrics.active) {
        HorizontalEdgeFadeOverlay({
          showLeading: this.edgeMetrics.showLeading,
          showTrailing: this.edgeMetrics.showTrailing,
          leadingOpacity: this.edgeMetrics.leadingOpacity,
          trailingOpacity: this.edgeMetrics.trailingOpacity,
          fadeColor: this.fadeColor,
          fadeWidth: this.edgeMetrics.fadeWidthVp,
          identity: this.identity + '.fade'
        })
      }
    }
    .width('100%')
  }
}
