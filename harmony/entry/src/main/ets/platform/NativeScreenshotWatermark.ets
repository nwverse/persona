import { LengthMetricsUnit, UIContext, window } from '@kit.ArkUI';
import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { uniformTypeDescriptor } from '@kit.ArkData';
import { fileIo, fileUri, picker } from '@kit.CoreFileKit';
import { image } from '@kit.ImageKit';
import { photoAccessHelper } from '@kit.MediaLibraryKit';
import { systemShare } from '@kit.ShareKit';
import {
  computeScreenshotStatusBarSlot,
  resolveScreenshotWatermarkPalette,
  scaleSlotToSnapshotPixels,
  SCREENSHOT_GITHUB_MARK_SVG_PATH,
  SCREENSHOT_WATERMARK_REPOSITORY,
  type ScreenshotAvoidRect,
  type ScreenshotStatusBarPixelSlot,
  type ScreenshotStatusBarSlot
} from '../core/ScreenshotWatermark';

export const SCREENSHOT_WATERMARK_CACHE_SUBDIR: string = 'screenshot-watermark';

const MAX_CACHE_FILES: number = 6;
const MAX_CAPTURE_EDGE_PX: number = 4096;

export type ScreenshotSaveOutcome = 'saved' | 'cancelled' | 'failed';

export interface WatermarkedScreenshotResult {
  readonly filePath: string;
  readonly widthPx: number;
  readonly heightPx: number;
  readonly slot: ScreenshotStatusBarSlot;
}

export interface ScreenshotCaptureParams {
  readonly context: common.UIAbilityContext;
  readonly uiContext: UIContext;
  readonly hostWindow: window.Window | undefined;
  readonly windowWidthVp: number;
  readonly windowHeightVp: number;
  readonly safeTopVp: number;
  readonly cutoutRectsVp: ReadonlyArray<ScreenshotAvoidRect>;
  readonly isWide: boolean;
  readonly statusBarHidden: boolean;
  readonly dark: boolean;
  /** Invoked immediately after the raw window snapshot succeeds so callers can reveal a preparing HUD only after capture. */
  readonly onSnapshotCaptured?: () => void;
}

function logCleanupFailure(tag: string, err: Object | undefined): void {
  const code = err ? (err as Record<string, Object>)['code'] : undefined;
  console.warn(tag, typeof code === 'number' ? code : 0);
}

async function ensureWatermarkCacheDir(context: common.UIAbilityContext): Promise<string> {
  const dir = context.cacheDir + '/' + SCREENSHOT_WATERMARK_CACHE_SUBDIR;
  let exists = false;
  try {
    exists = await fileIo.access(dir);
  } catch (err) {
    exists = false;
    logCleanupFailure('screenshot_watermark:access_dir', err as Object);
  }
  if (!exists) {
    await fileIo.mkdir(dir, true);
  }
  const st = await fileIo.lstat(dir);
  if (st.isSymbolicLink()) {
    throw new Error('screenshot_watermark_dir_invalid');
  }
  return dir;
}

async function pruneOldWatermarkFiles(dir: string, keepName: string): Promise<void> {
  try {
    const names = await fileIo.listFile(dir);
    const pngs: string[] = [];
    for (let i = 0; i < names.length; i++) {
      const name = names[i];
      if (name !== keepName && /^persona-shot-[a-zA-Z0-9-]+\.png$/.test(name)) {
        pngs.push(name);
      }
    }
    if (pngs.length < MAX_CACHE_FILES) return;
    const dated: Array<[string, number]> = [];
    for (let i = 0; i < pngs.length; i++) {
      const path = dir + '/' + pngs[i];
      try {
        const info = await fileIo.stat(path);
        dated.push([path, info.mtime]);
      } catch (err) {
        logCleanupFailure('screenshot_watermark:prune_stat', err as Object);
      }
    }
    dated.sort((a: [string, number], b: [string, number]) => a[1] - b[1]);
    const removeCount = Math.max(0, dated.length - (MAX_CACHE_FILES - 1));
    for (let i = 0; i < removeCount; i++) {
      try { await fileIo.unlink(dated[i][0]); } catch (err) {
        logCleanupFailure('screenshot_watermark:prune_unlink', err as Object);
      }
    }
  } catch (err) {
    logCleanupFailure('screenshot_watermark:prune_list', err as Object);
  }
}

async function captureRootPixelMap(
  hostWindow: window.Window | undefined,
  uiContext: UIContext
): Promise<image.PixelMap | undefined> {
  let targetWindow: window.Window | undefined = hostWindow;
  if (!targetWindow) {
    try {
      const name = uiContext.getWindowName();
      if (name) {
        targetWindow = window.findWindow(name);
      }
    } catch (err) {
      logCleanupFailure('screenshot_watermark:find_window', err as Object);
    }
  }
  if (!targetWindow) return undefined;
  try {
    return await targetWindow.snapshot();
  } catch (err) {
    logCleanupFailure('screenshot_watermark:window_snapshot', err as Object);
    return undefined;
  }
}

function drawRoundedPill(
  ctx: OffscreenCanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  radius: number
): void {
  const r = Math.min(radius, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + r, y);
  ctx.lineTo(x + w - r, y);
  ctx.arcTo(x + w, y, x + w, y + r, r);
  ctx.lineTo(x + w, y + h - r);
  ctx.arcTo(x + w, y + h, x + w - r, y + h, r);
  ctx.lineTo(x + r, y + h);
  ctx.arcTo(x, y + h, x, y + h - r, r);
  ctx.lineTo(x, y + r);
  ctx.arcTo(x, y, x + r, y, r);
  ctx.closePath();
}

function drawStatusBarWatermark(
  ctx: OffscreenCanvasRenderingContext2D,
  slot: ScreenshotStatusBarPixelSlot,
  dark: boolean
): void {
  const palette = resolveScreenshotWatermarkPalette(dark);
  const padX = Math.max(4, Math.round(slot.iconGapPx * 1.5));
  ctx.save();
  ctx.font = `600 ${slot.fontSizePx}px sans-serif`;
  const textWidth = Math.ceil(ctx.measureText(SCREENSHOT_WATERMARK_REPOSITORY).width);
  const lockupWidth = slot.iconSizePx + slot.iconGapPx + textWidth;
  const pillWidth = Math.min(slot.widthPx, lockupWidth + padX * 2);
  const pillX = slot.xPx + Math.round((slot.widthPx - pillWidth) / 2);
  const pillY = slot.yPx;
  const pillH = slot.heightPx;

  drawRoundedPill(ctx, pillX, pillY, pillWidth, pillH, Math.round(pillH / 2));
  ctx.fillStyle = palette.pillFill;
  ctx.fill();
  ctx.lineWidth = Math.max(1, Math.round(slot.heightPx / 18));
  ctx.strokeStyle = palette.pillStroke;
  ctx.stroke();

  const contentX = pillX + Math.round((pillWidth - lockupWidth) / 2);
  const iconY = pillY + Math.round((pillH - slot.iconSizePx) / 2);

  // Draw the 24x24 GitHub mark vector path scaled to iconSizePx.
  ctx.save();
  ctx.translate(contentX, iconY);
  const iconScale = slot.iconSizePx / 24;
  ctx.scale(iconScale, iconScale);
  ctx.fillStyle = palette.foreground;
  const markPath = new Path2D(SCREENSHOT_GITHUB_MARK_SVG_PATH);
  ctx.fill(markPath);
  ctx.restore();

  ctx.fillStyle = palette.foreground;
  ctx.textBaseline = 'middle';
  ctx.textAlign = 'left';
  ctx.fillText(
    SCREENSHOT_WATERMARK_REPOSITORY,
    contentX + slot.iconSizePx + slot.iconGapPx,
    pillY + Math.round(pillH / 2)
  );
  ctx.restore();
}

/**
 * Captures the current window/root page, leaves its top bar untouched, and composites the centered
 * single-line `GitHub mark + nwverse/persona` watermark strictly inside the safe top status-bar slot.
 * Returns `undefined` cleanly when no safe status-bar room exists or capture APIs are unavailable.
 */
export async function captureWatermarkedScreenshot(
  params: ScreenshotCaptureParams
): Promise<WatermarkedScreenshotResult | undefined> {
  if (!params.context || !params.context.cacheDir) return undefined;
  const slot = computeScreenshotStatusBarSlot({
    windowWidthVp: params.windowWidthVp,
    windowHeightVp: params.windowHeightVp,
    safeTopVp: params.safeTopVp,
    cutoutRectsVp: params.cutoutRectsVp,
    isWide: params.isWide,
    statusBarHidden: params.statusBarHidden
  });
  if (!slot) return undefined;

  let captured: image.PixelMap | undefined = undefined;
  let outputPixels: image.PixelMap | undefined = undefined;
  let packer: image.ImagePacker | undefined = undefined;
  try {
    captured = await captureRootPixelMap(params.hostWindow, params.uiContext);
    if (!captured) return undefined;
    if (params.onSnapshotCaptured) {
      params.onSnapshotCaptured();
    }
    const info = await captured.getImageInfo();
    const widthPx = info.size.width;
    const heightPx = info.size.height;
    if (widthPx <= 0 || heightPx <= 0 || widthPx > MAX_CAPTURE_EDGE_PX || heightPx > MAX_CAPTURE_EDGE_PX) {
      return undefined;
    }
    const pixelSlot = scaleSlotToSnapshotPixels(
      slot,
      params.windowWidthVp,
      params.windowHeightVp,
      widthPx,
      heightPx
    );
    if (!pixelSlot) return undefined;

    const canvas = new OffscreenCanvasRenderingContext2D(
      widthPx,
      heightPx,
      new RenderingContextSettings(true),
      LengthMetricsUnit.PX
    );
    canvas.drawImage(captured, 0, 0, widthPx, heightPx);
    drawStatusBarWatermark(canvas, pixelSlot, params.dark);

    outputPixels = canvas.getPixelMap(0, 0, widthPx, heightPx);
    packer = image.createImagePacker();
    const pngBytes = await packer.packToData(outputPixels, { format: 'image/png', quality: 100 });
    if (!pngBytes || pngBytes.byteLength <= 0) return undefined;

    const dir = await ensureWatermarkCacheDir(params.context);
    const fileName = 'persona-shot-' + util.generateRandomUUID() + '.png';
    const filePath = dir + '/' + fileName;
    const file = await fileIo.open(
      filePath,
      fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC | fileIo.OpenMode.NOFOLLOW
    );
    try {
      const written = await fileIo.write(file.fd, pngBytes);
      if (written !== pngBytes.byteLength) {
        throw new Error('screenshot_watermark_write_incomplete');
      }
    } finally {
      try { await fileIo.close(file); } catch (err) {
        logCleanupFailure('cleanup:screenshot_watermark_close', err as Object);
      }
    }
    await pruneOldWatermarkFiles(dir, fileName);
    return {
      filePath,
      widthPx,
      heightPx,
      slot
    };
  } catch (err) {
    logCleanupFailure('screenshot_watermark:capture', err as Object);
    return undefined;
  } finally {
    if (packer) {
      try { await packer.release(); } catch (err) {
        logCleanupFailure('cleanup:screenshot_watermark_packer', err as Object);
      }
    }
    if (outputPixels) {
      try { await outputPixels.release(); } catch (err) {
        logCleanupFailure('cleanup:screenshot_watermark_out_pixels', err as Object);
      }
    }
    if (captured) {
      try { await captured.release(); } catch (err) {
        logCleanupFailure('cleanup:screenshot_watermark_src_pixels', err as Object);
      }
    }
  }
}

/** Shares the watermarked screenshot PNG through HarmonyOS Share Kit. */
export async function shareWatermarkedScreenshot(
  context: common.UIAbilityContext | undefined,
  filePath: string
): Promise<boolean> {
  if (!context || !filePath) return false;
  try {
    if (
      !canIUse('SystemCapability.Collaboration.SystemShare') ||
      !canIUse('SystemCapability.DistributedDataManager.UDMF.Core')
    ) {
      return false;
    }
    const record: systemShare.SharedRecord = {
      utd: uniformTypeDescriptor.UniformDataType.PNG,
      uri: fileUri.getUriFromPath(filePath),
      title: SCREENSHOT_WATERMARK_REPOSITORY
    };
    await new systemShare.ShareController(new systemShare.SharedData(record)).show(context, {});
    return true;
  } catch (err) {
    logCleanupFailure('screenshot_watermark:share', err as Object);
    return false;
  }
}

/**
 * Exports the watermarked screenshot PNG to a user-visible destination:
 * 1. Tries authorized Photo Library write (`photoAccessHelper.createAsset`).
 * 2. When Photo Library write is not authorized, opens HarmonyOS system `DocumentViewPicker.save`
 *    so the user explicitly chooses a visible Files destination (returning `'cancelled'` if dismissed).
 * Never silently reports `'saved'` for an inaccessible app-private copy.
 */
export async function saveWatermarkedScreenshot(
  context: common.UIAbilityContext | undefined,
  filePath: string
): Promise<ScreenshotSaveOutcome> {
  if (!context || !filePath) return 'failed';
  let helper: photoAccessHelper.PhotoAccessHelper | undefined = undefined;
  try {
    const srcStat = await fileIo.stat(filePath);
    if (srcStat.size <= 0) return 'failed';
    const buffer = new ArrayBuffer(srcStat.size);
    const src = await fileIo.open(filePath, fileIo.OpenMode.READ_ONLY);
    try {
      await fileIo.read(src.fd, buffer);
    } finally {
      try { await fileIo.close(src); } catch (err) {
        logCleanupFailure('cleanup:screenshot_watermark_read_close', err as Object);
      }
    }

    try {
      helper = photoAccessHelper.getPhotoAccessHelper(context);
      const assetUri = await helper.createAsset(photoAccessHelper.PhotoType.IMAGE, 'png');
      if (assetUri) {
        const dst = await fileIo.open(assetUri, fileIo.OpenMode.READ_WRITE);
        try {
          const written = await fileIo.write(dst.fd, buffer);
          if (written === buffer.byteLength) return 'saved';
        } finally {
          try { await fileIo.close(dst); } catch (err) {
            logCleanupFailure('cleanup:screenshot_watermark_gallery_close', err as Object);
          }
        }
      }
    } catch (err) {
      // Gallery write requires explicit media authorization; fall back to user-visible DocumentViewPicker.save.
      logCleanupFailure('screenshot_watermark:gallery_fallback', err as Object);
    }

    const saveOptions = new picker.DocumentSaveOptions();
    saveOptions.newFileNames = ['Persona-screenshot.png'];
    const uris = await new picker.DocumentViewPicker(context).save(saveOptions);
    if (!uris || uris.length === 0 || !uris[0]) {
      return 'cancelled';
    }
    const dst = await fileIo.open(uris[0], fileIo.OpenMode.READ_WRITE | fileIo.OpenMode.CREATE);
    try {
      await fileIo.truncate(dst.fd, 0);
      const written = await fileIo.write(dst.fd, buffer);
      return written === buffer.byteLength ? 'saved' : 'failed';
    } finally {
      try { await fileIo.close(dst); } catch (err) {
        logCleanupFailure('cleanup:screenshot_watermark_picker_close', err as Object);
      }
    }
  } catch (err) {
    logCleanupFailure('screenshot_watermark:save', err as Object);
    return 'failed';
  } finally {
    if (helper) {
      try { await helper.release(); } catch (err) {
        logCleanupFailure('cleanup:screenshot_watermark_helper_release', err as Object);
      }
    }
  }
}
