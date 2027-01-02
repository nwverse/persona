/**
 * Pure TypeScript geometry & palette calculator for the HarmonyOS mobile centered top status-bar
 * screenshot watermark (`GitHub mark + nwverse/persona`), mirroring iOS `PhoneScreenshotStatusBarLayout`.
 *
 * Zero `@kit.*` or ArkUI imports so Node host unit tests import and exercise it directly.
 */

export const SCREENSHOT_BANNER_PREF_KEY: string = 'ui.screenshotBanner';
export const SCREENSHOT_BANNER_DEFAULT_ENABLED: boolean = true;
export const SCREENSHOT_WATERMARK_REPOSITORY: string = 'nwverse/persona';

/** Canonical 24x24 GitHub mark SVG path (matches `app.media.reference_github`). */
export const SCREENSHOT_GITHUB_MARK_SVG_PATH: string =
  'M10.226 17.284c-2.965-.36-5.054-2.493-5.054-5.256 0-1.123.404-2.336 1.078-3.144-.292-.741-.247-2.314.09-2.965.898-.112 2.111.36 2.83 1.01.853-.269 1.752-.404 2.853-.404 1.1 0 1.999.135 2.807.382.696-.629 1.932-1.1 2.83-.988.315.606.36 2.179.067 2.942.72.854 1.101 2 1.101 3.167 0 2.763-2.089 4.852-5.098 5.234.763.494 1.28 1.572 1.28 2.807v2.336c0 .674.561 1.056 1.235.786 4.066-1.55 7.255-5.615 7.255-10.646C23.5 6.188 18.334 1 11.978 1 5.62 1 .5 6.188.5 12.545c0 4.986 3.167 9.12 7.435 10.669.606.225 1.19-.18 1.19-.786V20.63a2.9 2.9 0 0 1-1.078.224c-1.483 0-2.359-.808-2.987-2.313-.247-.607-.517-.966-1.034-1.033-.27-.023-.359-.135-.359-.27 0-.27.45-.471.898-.471.652 0 1.213.404 1.797 1.235.45.651.921.943 1.483.943.561 0 .92-.202 1.437-.719.382-.381.674-.718.944-.943';

/**
 * Geometry thresholds aligned with iOS `PhoneScreenshotStatusBarLayout` (expressed in vp).
 * - `MINIMUM_SAFE_TOP_VP`: minimum portrait top status-bar avoid band height (32 vp on HarmonyOS
 *   phones, vs 44 pt on Face ID iPhones; classic/collapsed <32 vp bars have no safe room).
 * - `SLOT_HEIGHT_VP`: vertical thickness of the single-line mark slot inside the status bar.
 * - `MINIMUM_SIDE_RESERVE_VP`: minimum horizontal reserve on each side for the leading clock and
 *   trailing signal/Wi-Fi/battery cluster (matches iOS 114 pt scaled cleanly for HarmonyOS phones).
 * - `MINIMUM_CENTER_WIDTH_VP`: minimum centered lockup width for `GitHub mark + nwverse/persona`.
 */
export const MINIMUM_SAFE_TOP_VP: number = 32;
export const SLOT_HEIGHT_VP: number = 18;
export const MINIMUM_SIDE_RESERVE_VP: number = 96;
export const SIDE_RESERVE_RATIO: number = 0.25;
export const MINIMUM_CENTER_WIDTH_VP: number = 128;
export const CUTOUT_CLEARANCE_VP: number = 4;
export const WIDE_WINDOW_MIN_WIDTH_VP: number = 600;
export const SLOT_HORIZONTAL_PADDING_VP: number = 8;
export const SCREENSHOT_CAPTURE_DEBOUNCE_MS: number = 600;
export const SCREENSHOT_OVERLAY_AUTO_DISMISS_MS: number = 12000;

/** A display/window rectangle in either vp or px (unit defined by caller). */
export interface ScreenshotAvoidRect {
  readonly left: number;
  readonly top: number;
  readonly width: number;
  readonly height: number;
}

/** Input metrics (all in vp) for the pure status-bar centered watermark layout calculator. */
export interface ScreenshotStatusBarInput {
  readonly windowWidthVp: number;
  readonly windowHeightVp: number;
  /** Height of `AvoidAreaType.TYPE_SYSTEM` topRect in vp. */
  readonly safeTopVp: number;
  /** `AvoidAreaType.TYPE_CUTOUT` rectangles in window-local vp coordinates. */
  readonly cutoutRectsVp?: ReadonlyArray<ScreenshotAvoidRect>;
  /** Whether the active window is in a wide/tablet/unfolded layout. */
  readonly isWide?: boolean;
  /** Whether the system status bar is hidden (e.g. immersive / fullscreen video/desktop viewer). */
  readonly statusBarHidden?: boolean;
  /** Estimated lockup content width in vp (defaults to `MINIMUM_CENTER_WIDTH_VP`). */
  readonly lockupWidthVp?: number;
}

/** Computed centered status-bar slot in window-local vp coordinates. */
export interface ScreenshotStatusBarSlot {
  readonly xVp: number;
  readonly yVp: number;
  readonly widthVp: number;
  readonly heightVp: number;
  readonly iconSizeVp: number;
  readonly iconGapVp: number;
  readonly fontSizeVp: number;
}

/** Pixel-space slot scaled from a vp slot for direct canvas compositing. */
export interface ScreenshotStatusBarPixelSlot {
  readonly xPx: number;
  readonly yPx: number;
  readonly widthPx: number;
  readonly heightPx: number;
  readonly iconSizePx: number;
  readonly iconGapPx: number;
  readonly fontSizePx: number;
}

/** High-contrast light/dark adaptive colors for status-bar watermark compositing. */
export interface ScreenshotWatermarkPalette {
  readonly foreground: string;
  readonly pillFill: string;
  readonly pillStroke: string;
}

/** Parses persisted `ui.screenshotBanner` preference string; defaults to enabled unless explicitly `'false'` / `'0'`. */
export function parseScreenshotBannerPref(raw: string | undefined | null): boolean {
  if (raw === undefined || raw === null) return SCREENSHOT_BANNER_DEFAULT_ENABLED;
  const normalized = raw.trim().toLowerCase();
  if (normalized === 'false' || normalized === '0' || normalized === 'off') return false;
  if (normalized === 'true' || normalized === '1' || normalized === 'on') return true;
  return SCREENSHOT_BANNER_DEFAULT_ENABLED;
}

/** Serializes `ui.screenshotBanner` preference string. */
export function serializeScreenshotBannerPref(enabled: boolean): string {
  return enabled ? 'true' : 'false';
}

/** Converts raw `TYPE_CUTOUT` avoid-area rects (top/left/right/bottom) in px into normalized vp rects. */
export function normalizeCutoutRectsPxToVp(
  rectsPx: ReadonlyArray<ScreenshotAvoidRect | undefined | null> | undefined,
  density: number
): ScreenshotAvoidRect[] {
  if (!rectsPx || rectsPx.length === 0 || !Number.isFinite(density) || density <= 0) {
    return [];
  }
  const out: ScreenshotAvoidRect[] = [];
  for (let i = 0; i < rectsPx.length; i++) {
    const rect = rectsPx[i];
    if (!rect) continue;
    const left = rect.left;
    const top = rect.top;
    const width = rect.width;
    const height = rect.height;
    if (
      !Number.isFinite(left) ||
      !Number.isFinite(top) ||
      !Number.isFinite(width) ||
      !Number.isFinite(height) ||
      width <= 0 ||
      height <= 0
    ) {
      continue;
    }
    out.push({
      left: left / density,
      top: top / density,
      width: width / density,
      height: height / density
    });
  }
  return out;
}

function rectsOverlapWithClearance(
  aLeft: number,
  aTop: number,
  aRight: number,
  aBottom: number,
  b: ScreenshotAvoidRect,
  clearance: number
): boolean {
  if (
    !Number.isFinite(b.left) ||
    !Number.isFinite(b.top) ||
    !Number.isFinite(b.width) ||
    !Number.isFinite(b.height) ||
    b.width <= 0 ||
    b.height <= 0
  ) {
    return false;
  }
  const bLeft = b.left - clearance;
  const bTop = b.top - clearance;
  const bRight = b.left + b.width + clearance;
  const bBottom = b.top + b.height + clearance;
  return aLeft < bRight && aRight > bLeft && aTop < bBottom && aBottom > bTop;
}

/**
 * Computes the centered top status-bar watermark slot in window-local vp coordinates, or returns
 * `null` whenever there is no safe room (wide/tablet, landscape, hidden or short status bar,
 * narrow width, or overlap with any `TYPE_CUTOUT` camera/notch rect).
 *
 * When a centered slot overlaps a `TYPE_CUTOUT` rectangle (e.g. center punch-hole or centered pill
 * cutout that cannot safely be drawn over without occlusion), this function cleanly returns `null`
 * rather than colliding with the cutout or overlapping the left clock / right battery indicators.
 */
export function computeScreenshotStatusBarSlot(
  input: ScreenshotStatusBarInput
): ScreenshotStatusBarSlot | null {
  const width = input.windowWidthVp;
  const height = input.windowHeightVp;
  const safeTop = input.safeTopVp;

  if (input.statusBarHidden === true || input.isWide === true) return null;
  if (!Number.isFinite(width) || !Number.isFinite(height) || !Number.isFinite(safeTop)) return null;
  if (width <= 0 || height <= 0) return null;
  // Portrait mobile phone only: skip landscape and wide/tablet/unfolded widths.
  if (height <= width) return null;
  if (width >= WIDE_WINDOW_MIN_WIDTH_VP) return null;
  if (safeTop < MINIMUM_SAFE_TOP_VP) return null;

  const sideReserve = Math.max(MINIMUM_SIDE_RESERVE_VP, width * SIDE_RESERVE_RATIO);
  const availableCenterWidth = width - sideReserve * 2;
  const requestedWidth =
    typeof input.lockupWidthVp === 'number' && Number.isFinite(input.lockupWidthVp) && input.lockupWidthVp > 0
      ? input.lockupWidthVp
      : MINIMUM_CENTER_WIDTH_VP;
  const neededWidth = Math.max(MINIMUM_CENTER_WIDTH_VP, requestedWidth);
  if (availableCenterWidth < neededWidth) return null;

  const slotHeight = SLOT_HEIGHT_VP;
  // Vertically align with the status-bar clock/battery row (~52% of safeTop, clamped inside safeTop).
  const targetMidY = Math.round(safeTop * 0.52);
  const yVp = Math.max(4, Math.min(targetMidY - slotHeight / 2, safeTop - slotHeight - 2));
  if (yVp < 0 || yVp + slotHeight > safeTop) return null;

  const slotWidth = Math.min(availableCenterWidth, Math.ceil(neededWidth) + SLOT_HORIZONTAL_PADDING_VP);
  const xVp = Math.round((width - slotWidth) / 2);
  if (xVp < sideReserve - 1 || xVp + slotWidth > width - sideReserve + 1) return null;

  const cutouts = input.cutoutRectsVp;
  if (cutouts && cutouts.length > 0) {
    const slotRight = xVp + slotWidth;
    const slotBottom = yVp + slotHeight;
    for (let i = 0; i < cutouts.length; i++) {
      const cutout = cutouts[i];
      if (rectsOverlapWithClearance(xVp, yVp, slotRight, slotBottom, cutout, CUTOUT_CLEARANCE_VP)) {
        return null;
      }
    }
  }

  return {
    xVp,
    yVp,
    widthVp: slotWidth,
    heightVp: slotHeight,
    iconSizeVp: 12,
    iconGapVp: 4,
    fontSizeVp: 11.5
  };
}

/** Scales a vp status-bar slot into snapshot pixel coordinates, clamped inside image bounds. */
export function scaleSlotToSnapshotPixels(
  slot: ScreenshotStatusBarSlot,
  windowWidthVp: number,
  windowHeightVp: number,
  snapshotWidthPx: number,
  snapshotHeightPx: number
): ScreenshotStatusBarPixelSlot | null {
  if (
    !Number.isFinite(windowWidthVp) ||
    !Number.isFinite(windowHeightVp) ||
    !Number.isFinite(snapshotWidthPx) ||
    !Number.isFinite(snapshotHeightPx) ||
    windowWidthVp <= 0 ||
    windowHeightVp <= 0 ||
    snapshotWidthPx <= 0 ||
    snapshotHeightPx <= 0
  ) {
    return null;
  }
  const scaleX = snapshotWidthPx / windowWidthVp;
  const scaleY = snapshotHeightPx / windowHeightVp;
  const scale = Math.min(scaleX, scaleY);
  if (!Number.isFinite(scale) || scale <= 0) return null;

  const widthPx = Math.max(1, Math.round(slot.widthVp * scaleX));
  const heightPx = Math.max(1, Math.round(slot.heightVp * scaleY));
  const xPx = Math.max(0, Math.min(snapshotWidthPx - widthPx, Math.round(slot.xVp * scaleX)));
  const yPx = Math.max(0, Math.min(snapshotHeightPx - heightPx, Math.round(slot.yVp * scaleY)));
  return {
    xPx,
    yPx,
    widthPx,
    heightPx,
    iconSizePx: Math.max(8, Math.round(slot.iconSizeVp * scale)),
    iconGapPx: Math.max(2, Math.round(slot.iconGapVp * scale)),
    fontSizePx: Math.max(8, Math.round(slot.fontSizeVp * scale))
  };
}

/** Adaptive high-contrast colors for light and dark screenshots. */
export function resolveScreenshotWatermarkPalette(dark: boolean): ScreenshotWatermarkPalette {
  if (dark) {
    return {
      foreground: 'rgba(242, 242, 247, 0.92)',
      pillFill: 'rgba(20, 20, 24, 0.78)',
      pillStroke: 'rgba(255, 255, 255, 0.16)'
    };
  }
  return {
    foreground: 'rgba(28, 28, 30, 0.88)',
    pillFill: 'rgba(255, 255, 255, 0.84)',
    pillStroke: 'rgba(0, 0, 0, 0.08)'
  };
}

/** Debounce check so rapid system screenshot callbacks do not spawn overlapping captures. */
export function shouldAcceptScreenshotEvent(
  nowMs: number,
  lastCapturedAtMs: number,
  debounceMs: number = SCREENSHOT_CAPTURE_DEBOUNCE_MS
): boolean {
  if (!Number.isFinite(nowMs)) return false;
  if (lastCapturedAtMs <= 0 || !Number.isFinite(lastCapturedAtMs)) return true;
  return nowMs - lastCapturedAtMs >= Math.max(0, debounceMs);
}
