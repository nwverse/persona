import { FrameCallback, UIContext } from '@kit.ArkUI';
import { common } from '@kit.AbilityKit';
import { fileUri } from '@kit.CoreFileKit';
import { Colors } from '../../design/Colors';
import { Motion } from '../../design/Motion';
import { PhoneStyle } from '../../design/PhoneStyle';
import { tr } from '../../design/Strings';
import { Tokens } from '../../design/Tokens';
import { DeviceLook } from '../../models/DeviceLook';
import { toastCenter } from '../../models/ToastCenter';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';
import {
  captureWatermarkedScreenshot,
  saveWatermarkedScreenshot,
  shareWatermarkedScreenshot,
  type ScreenshotSaveOutcome,
  type WatermarkedScreenshotResult
} from '../../platform/NativeScreenshotWatermark';
import {
  SCREENSHOT_CAPTURE_DEBOUNCE_MS,
  SCREENSHOT_OVERLAY_AUTO_DISMISS_MS,
  SCREENSHOT_WATERMARK_REPOSITORY,
  shouldAcceptScreenshotEvent
} from '../../core/ScreenshotWatermark';

class ScreenshotCleanFrameCallback extends FrameCallback {
  private readonly action: () => void;
  constructor(action: () => void) {
    super();
    this.action = action;
  }
  onFrame(_time: number): void {
    this.action();
  }
}

/**
 * Leaf settings switch row for `ui.screenshotBanner` (Phone Appearance & classic SettingsPage).
 */
@ComponentV2
export struct ScreenshotBannerSettingRow {
  @Require @Param look: DeviceLook;
  @Param active: boolean = true;
  @Param classic: boolean = false;
  @Param identity: string = 'settings.appearance.screenshot_banner';
  @Local private environment: NativeEnvironment = nativeEnvironment;

  build() {
    if (this.classic) {
      Row({ space: Tokens.inset }) {
        Column({ space: Tokens.fine }) {
          Text(tr('phone_look_screenshot_banner'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontColor(Colors.ink).width('100%')
          Text(tr('phone_look_screenshot_banner_note'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.environment.isCompactSlab))
            .fontColor(Colors.secondary).width('100%')
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
        Toggle({ type: ToggleType.Switch, isOn: this.look.screenshotBannerEnabled })
          .constraintSize({ minWidth: Tokens.controlTouch, minHeight: Tokens.controlTouch })
          .selectedColor(Colors.positive)
          .enabled(this.active && this.look.ready)
          .accessibilityText(tr('phone_look_screenshot_banner'))
          .accessibilityDescription(tr('phone_look_screenshot_banner_note'))
          .id(this.identity)
          .onChange((value: boolean) => {
            if (this.active && value !== this.look.screenshotBannerEnabled) {
              Haptics.selection();
              void this.look.setScreenshotBannerEnabled(value).then((ok: boolean) => {
                if (!ok && this.look.error === 'device_look_storage_failed') toastCenter.error(tr(this.look.error));
              });
            }
          })
      }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.inset })
    } else {
      Column() {
        Row({ space: 12 }) {
          SymbolGlyph($r('sys.symbol.camera'))
            .fontSize('22vp').fontColor([Colors.iconAccent]).width(32).accessibilityLevel('no')
          Column({ space: 3 }) {
            Text(tr('phone_look_screenshot_banner'))
              .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink)
            Text(tr('phone_look_screenshot_banner_note'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.environment.isCompactSlab))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          Toggle({ type: ToggleType.Switch, isOn: this.look.screenshotBannerEnabled })
            .constraintSize({ minWidth: Tokens.controlTouch, minHeight: Tokens.controlTouch })
            .selectedColor(Colors.positive)
            .enabled(this.active && this.look.ready)
            .accessibilityText(tr('phone_look_screenshot_banner'))
            .accessibilityDescription(tr('phone_look_screenshot_banner_note'))
            .id(this.identity)
            .onChange((on: boolean) => {
              if (this.active && on !== this.look.screenshotBannerEnabled) {
                Haptics.selection();
                void this.look.setScreenshotBannerEnabled(on).then((ok: boolean) => {
                  if (!ok && this.look.error === 'device_look_storage_failed') toastCenter.error(tr(this.look.error));
                });
              }
            })
        }.padding({ left: 14, right: 16, top: 12, bottom: 12 }).width('100%')
          .constraintSize({ minHeight: PhoneStyle.formSize(68, 106.7, this.environment.fontScale) })
      }.width('100%')
    }
  }
}

/**
 * Whole-app mobile screenshot watermark host mounted inside `FloatingToastOverlay` (via `ShellOverlayHost`).
 *
 * When `ui.screenshotBanner` is enabled on a portrait phone, listens for `window.on('screenshot')` across
 * every page, captures a snapshot with the page's top bar untouched, composites the centered single-line
 * `GitHub mark + nwverse/persona` lockup into the safe status-bar center slot, and surfaces a lightweight
 * dismissible Share / Save banner.
 */
@ComponentV2
export struct ScreenshotWatermarkHost {
  @Require @Param look: DeviceLook;
  @Require @Param environment: NativeEnvironment;
  @Param isWide: boolean = false;
  @Param topOffset: number = 58;

  @Local private phase: 'hidden' | 'preparing' | 'ready' = 'hidden';
  @Local private readyFilePath: string = '';
  @Local private actionBusy: boolean = false;

  private unsubscribeScreenshot: (() => void) | undefined = undefined;
  private mounted: boolean = false;
  private captureSeq: number = 0;
  private lastCaptureAtMs: number = 0;
  private autoDismissTimer: number = -1;

  aboutToAppear(): void {
    this.mounted = true;
    this.syncListener();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.captureSeq++;
    this.stopListener();
    this.clearAutoDismiss();
    this.phase = 'hidden';
    this.readyFilePath = '';
    this.actionBusy = false;
  }

  @Monitor('look.screenshotBannerEnabled', 'isWide', 'environment.foreground', 'environment.statusBarHidden')
  private onGateChanged(): void {
    if (!this.look.screenshotBannerEnabled || this.isWide || !this.environment.foreground || this.environment.statusBarHidden) {
      this.dismiss();
    }
    this.syncListener();
  }

  private shouldObserve(): boolean {
    return this.mounted &&
      this.look.screenshotBannerEnabled &&
      !this.isWide &&
      this.environment.foreground &&
      !this.environment.statusBarHidden;
  }

  private syncListener(): void {
    if (this.shouldObserve()) {
      if (!this.unsubscribeScreenshot) {
        this.unsubscribeScreenshot = this.environment.subscribeScreenshot((): void => {
          this.handleSystemScreenshot();
        });
      }
    } else {
      this.stopListener();
    }
  }

  private stopListener(): void {
    const off = this.unsubscribeScreenshot;
    this.unsubscribeScreenshot = undefined;
    if (off) {
      try { off(); } catch (err) {
        console.warn('screenshot_watermark:unsub', err instanceof Error ? err.name : 'error');
      }
    }
  }

  private clearAutoDismiss(): void {
    if (this.autoDismissTimer !== -1) {
      clearTimeout(this.autoDismissTimer);
      this.autoDismissTimer = -1;
    }
  }

  private scheduleAutoDismiss(): void {
    this.clearAutoDismiss();
    if (!this.mounted || this.phase !== 'ready' || this.actionBusy) return;
    const seq = this.captureSeq;
    this.autoDismissTimer = setTimeout((): void => {
      this.autoDismissTimer = -1;
      if (this.mounted && this.captureSeq === seq && !this.actionBusy) {
        this.dismiss();
      }
    }, SCREENSHOT_OVERLAY_AUTO_DISMISS_MS);
  }

  private dismiss(): void {
    this.captureSeq++;
    this.clearAutoDismiss();
    this.phase = 'hidden';
    this.readyFilePath = '';
    this.actionBusy = false;
  }

  private waitForCleanFrame(uiContext: UIContext): Promise<void> {
    return new Promise<void>((resolve: () => void) => {
      try {
        // Wait two vsync frames after hiding the HUD so ArkUI commits and rasterizes the clean page
        // before `window.snapshot()` runs (prevents recapturing our own Share/Save banner).
        uiContext.postFrameCallback(new ScreenshotCleanFrameCallback((): void => {
          try {
            uiContext.postFrameCallback(new ScreenshotCleanFrameCallback((): void => resolve()));
          } catch (err) {
            console.warn('screenshot_watermark:frame2', err instanceof Error ? err.name : 'error');
            resolve();
          }
        }));
      } catch (err) {
        console.warn('screenshot_watermark:frame1', err instanceof Error ? err.name : 'error');
        resolve();
      }
    });
  }

  private handleSystemScreenshot(): void {
    if (!this.shouldObserve()) return;
    const now = Date.now();
    if (!shouldAcceptScreenshotEvent(now, this.lastCaptureAtMs, SCREENSHOT_CAPTURE_DEBOUNCE_MS)) return;
    this.lastCaptureAtMs = now;
    const wasVisible = this.phase !== 'hidden';
    const seq = ++this.captureSeq;
    this.clearAutoDismiss();
    // Keep the HUD hidden until after the raw window snapshot succeeds so repeated screenshots
    // never bake Persona's own Share/Save banner into the captured page.
    this.phase = 'hidden';
    this.readyFilePath = '';
    this.actionBusy = false;
    void this.runCapture(seq, wasVisible);
  }

  private async runCapture(seq: number, hadVisibleHud: boolean): Promise<void> {
    let result: WatermarkedScreenshotResult | undefined = undefined;
    try {
      const uiContext = this.getUIContext();
      const context = uiContext.getHostContext() as common.UIAbilityContext | undefined;
      if (!context) {
        if (this.mounted && this.captureSeq === seq) this.dismiss();
        return;
      }
      if (hadVisibleHud) {
        await this.waitForCleanFrame(uiContext);
        if (!this.mounted || this.captureSeq !== seq || !this.shouldObserve()) return;
      }
      result = await captureWatermarkedScreenshot({
        context,
        uiContext,
        hostWindow: this.environment.currentWindow(),
        windowWidthVp: this.environment.windowWidthVp,
        windowHeightVp: this.environment.windowHeightVp,
        safeTopVp: this.environment.safeTopVp,
        cutoutRectsVp: this.environment.cutoutRectsVp,
        isWide: this.isWide,
        statusBarHidden: this.environment.statusBarHidden,
        dark: this.environment.dark,
        onSnapshotCaptured: (): void => {
          if (this.mounted && this.captureSeq === seq && this.shouldObserve()) {
            this.phase = 'preparing';
          }
        }
      });
    } catch (_) {
      result = undefined;
    }
    if (!this.mounted || this.captureSeq !== seq || !this.shouldObserve()) return;
    if (!result || !result.filePath) {
      // No safe status-bar slot (e.g. center cutout or unsupported environment): degrade silently.
      this.phase = 'hidden';
      this.readyFilePath = '';
      return;
    }
    this.readyFilePath = result.filePath;
    this.phase = 'ready';
    this.scheduleAutoDismiss();
  }

  private async shareCurrent(): Promise<void> {
    if (!this.mounted || this.actionBusy || !this.readyFilePath) return;
    const seq = this.captureSeq;
    const path = this.readyFilePath;
    this.actionBusy = true;
    this.clearAutoDismiss();
    try {
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
      const ok = await shareWatermarkedScreenshot(context, path);
      if (!this.mounted || this.captureSeq !== seq) return;
      if (!ok) {
        toastCenter.error(tr('screenshot_watermark_share_failed'));
      } else {
        Haptics.success();
      }
    } catch (_) {
      if (this.mounted && this.captureSeq === seq) {
        toastCenter.error(tr('screenshot_watermark_share_failed'));
      }
    } finally {
      if (this.mounted && this.captureSeq === seq) {
        this.actionBusy = false;
        this.scheduleAutoDismiss();
      }
    }
  }

  private async saveCurrent(): Promise<void> {
    if (!this.mounted || this.actionBusy || !this.readyFilePath) return;
    const seq = this.captureSeq;
    const path = this.readyFilePath;
    this.actionBusy = true;
    this.clearAutoDismiss();
    try {
      const context = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
      const outcome: ScreenshotSaveOutcome = await saveWatermarkedScreenshot(context, path);
      if (!this.mounted || this.captureSeq !== seq) return;
      if (outcome === 'saved') {
        Haptics.success();
        toastCenter.success(tr('screenshot_watermark_saved'));
      } else if (outcome === 'failed') {
        toastCenter.error(tr('screenshot_watermark_save_failed'));
      }
    } catch (_) {
      if (this.mounted && this.captureSeq === seq) {
        toastCenter.error(tr('screenshot_watermark_save_failed'));
      }
    } finally {
      if (this.mounted && this.captureSeq === seq) {
        this.actionBusy = false;
        this.scheduleAutoDismiss();
      }
    }
  }

  private previewUri(): string {
    if (!this.readyFilePath) return '';
    try { return fileUri.getUriFromPath(this.readyFilePath); } catch (_) { return ''; }
  }

  build() {
    if (this.phase !== 'hidden') {
      Column() {
        Row({ space: Tokens.spaceM }) {
          Stack({ alignContent: Alignment.Center }) {
            if (this.phase === 'preparing') {
              LoadingProgress()
                .width(18)
                .height(18)
                .color(Colors.secondary)
            } else if (this.previewUri()) {
              Image(this.previewUri())
                .width('100%')
                .height('100%')
                .objectFit(ImageFit.Cover)
                .alt($r('app.media.reference_github'))
                .accessibilityLevel('no')
            } else {
              Image($r('app.media.reference_github'))
                .width(20)
                .height(20)
                .objectFit(ImageFit.Contain)
                .accessibilityLevel('no')
            }
          }
          .width(48)
          .height(48)
          .borderRadius(Tokens.radiusControl)
          .clip(true)
          .backgroundColor(Colors.control)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: PhoneStyle.cardBorder(this.environment.dark),
            radius: Tokens.radiusControl
          })

          Column({ space: Tokens.spaceXs }) {
            Row({ space: Tokens.spaceXs }) {
              Image($r('app.media.reference_github'))
                .width(12)
                .height(12)
                .objectFit(ImageFit.Contain)
                .accessibilityLevel('no')
              Text(this.phase === 'ready' ? tr('screenshot_watermark_ready') : tr('screenshot_watermark_preparing'))
                .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)

            Text(SCREENSHOT_WATERMARK_REPOSITORY)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })

            if (this.phase === 'ready') {
              Row({ space: Tokens.spaceS }) {
                Button(tr('screenshot_watermark_share'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.touch })
                  .padding({ left: 14, right: 14 })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Bold)
                  .fontColor(Colors.onAction)
                  .backgroundColor(Colors.action)
                  .enabled(!this.actionBusy)
                  .onClick(() => {
                    Haptics.tap();
                    void this.shareCurrent();
                  })
                  .id('screenshot.watermark.share')

                Button(tr('screenshot_watermark_save'), { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.TEXTUAL })
                  .constraintSize({ minHeight: Tokens.touch })
                  .padding({ left: 14, right: 14 })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.link)
                  .backgroundColor(Colors.selection)
                  .enabled(!this.actionBusy)
                  .onClick(() => {
                    Haptics.tap();
                    void this.saveCurrent();
                  })
                  .id('screenshot.watermark.save')
              }
              .padding({ top: 2 })
            }
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Button({ type: ButtonType.Circle, buttonStyle: ButtonStyleMode.TEXTUAL }) {
            SymbolGlyph($r('sys.symbol.xmark'))
              .fontSize('14vp')
              .fontColor([Colors.secondarySymbol(this.environment.dark)])
          }
          .width(Tokens.touch)
          .height(Tokens.touch)
          .backgroundColor(Color.Transparent)
          .accessibilityText(tr('dismiss'))
          .onClick(() => {
            Haptics.tap();
            this.dismiss();
          })
          .id('screenshot.watermark.dismiss')
        }
        .width('100%')
        .constraintSize({ maxWidth: 440 })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceS, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .backgroundColor(Colors.toastSurface)
        .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
        .borderRadius(Tokens.radiusSheetCard)
        .border({
          width: PhoneStyle.surfaceEdgeWidth(0.75),
          color: PhoneStyle.floatingBorder(this.environment.dark),
          radius: Tokens.radiusSheetCard
        })
        .shadow(PhoneStyle.heroElevation(this.environment.dark))
        .transition(Motion.slideFade(this.environment.reduceMotion, -14))
        .id('screenshot.watermark.banner')
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: this.topOffset })
      .alignItems(HorizontalAlign.Center)
      .hitTestBehavior(HitTestMode.Transparent)
    }
  }
}
