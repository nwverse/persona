import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  computeScreenshotStatusBarSlot,
  CUTOUT_CLEARANCE_VP,
  MINIMUM_CENTER_WIDTH_VP,
  MINIMUM_SAFE_TOP_VP,
  MINIMUM_SIDE_RESERVE_VP,
  normalizeCutoutRectsPxToVp,
  parseScreenshotBannerPref,
  resolveScreenshotWatermarkPalette,
  scaleSlotToSnapshotPixels,
  SCREENSHOT_BANNER_DEFAULT_ENABLED,
  SCREENSHOT_BANNER_PREF_KEY,
  SCREENSHOT_CAPTURE_DEBOUNCE_MS,
  SCREENSHOT_GITHUB_MARK_SVG_PATH,
  SCREENSHOT_WATERMARK_REPOSITORY,
  serializeScreenshotBannerPref,
  shouldAcceptScreenshotEvent,
  SLOT_HEIGHT_VP
} from '../entry/src/main/ets/core/ScreenshotWatermark.ts';

const testDir = dirname(fileURLToPath(import.meta.url));
const mainRoot = resolve(testDir, '../entry/src/main');
const etsRoot = resolve(mainRoot, 'ets');
const resRoot = resolve(mainRoot, 'resources');

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

test('status-bar slot centers cleanly on portrait phones with tall status bar and no blocking cutout', () => {
  const slot = computeScreenshotStatusBarSlot({
    windowWidthVp: 393,
    windowHeightVp: 852,
    safeTopVp: 48,
    cutoutRectsVp: [],
    isWide: false,
    statusBarHidden: false
  });
  assert.ok(slot, 'expected centered slot on 393x852 portrait phone');
  assert.equal(slot.heightVp, SLOT_HEIGHT_VP);
  assert.ok(slot.widthVp >= MINIMUM_CENTER_WIDTH_VP, `slot width ${slot.widthVp} must fit lockup`);
  assert.ok(slot.yVp >= 4 && slot.yVp + slot.heightVp <= 48, 'slot must stay strictly inside top safe band');
  const centerDelta = Math.abs((slot.xVp + slot.widthVp / 2) - 393 / 2);
  assert.ok(centerDelta <= 1, `slot must be horizontally centered (delta=${centerDelta})`);
  assert.ok(slot.xVp >= MINIMUM_SIDE_RESERVE_VP - 1, 'slot must leave left clock reserve');
  assert.ok(393 - (slot.xVp + slot.widthVp) >= MINIMUM_SIDE_RESERVE_VP - 1, 'slot must leave right signal/battery reserve');
});

test('status-bar slot succeeds on HarmonyOS portrait phone with top capsule/notch above slot or corner offset cutout', () => {
  // Offset top-left corner punch-hole (x: 16..42) leaves center gap completely clear.
  const leftHole = computeScreenshotStatusBarSlot({
    windowWidthVp: 390,
    windowHeightVp: 844,
    safeTopVp: 44,
    cutoutRectsVp: [{ left: 16, top: 8, width: 26, height: 26 }]
  });
  assert.ok(leftHole, 'offset left punch-hole should not block centered status-bar slot');

  // Offset top-right corner punch-hole leaves center gap completely clear.
  const rightHole = computeScreenshotStatusBarSlot({
    windowWidthVp: 390,
    windowHeightVp: 844,
    safeTopVp: 44,
    cutoutRectsVp: [{ left: 344, top: 8, width: 26, height: 26 }]
  });
  assert.ok(rightHole, 'offset right punch-hole should not block centered status-bar slot');

  // Very shallow top-edge sensor strip well above the vertically centered slot (with clearance).
  const tallBand = computeScreenshotStatusBarSlot({
    windowWidthVp: 412,
    windowHeightVp: 915,
    safeTopVp: 64,
    cutoutRectsVp: [{ left: 160, top: 0, width: 92, height: 14 }]
  });
  assert.ok(tallBand, 'shallow sensor strip above slot with >=4vp clearance should leave room');
  assert.ok(tallBand.yVp >= 14 + CUTOUT_CLEARANCE_VP, 'slot must keep clearance below top sensor strip');
});

test('status-bar slot cleanly skips when a centered punch-hole or pill cutout overlaps the slot', () => {
  // Centered punch-hole camera occupying the status bar center (common on Mate/Pura phones).
  const centerPunch = computeScreenshotStatusBarSlot({
    windowWidthVp: 390,
    windowHeightVp: 844,
    safeTopVp: 42,
    cutoutRectsVp: [{ left: 183, top: 10, width: 24, height: 24 }]
  });
  assert.equal(centerPunch, null, 'centered punch-hole must return null to avoid occlusion');

  // Centered pill/triple-hole cutout occupying the status bar center.
  const centerPill = computeScreenshotStatusBarSlot({
    windowWidthVp: 412,
    windowHeightVp: 915,
    safeTopVp: 48,
    cutoutRectsVp: [{ left: 156, top: 10, width: 100, height: 26 }]
  });
  assert.equal(centerPill, null, 'centered pill cutout must return null to avoid occlusion');

  // Near-center cutout violating the 4vp safety clearance margin.
  const clear = computeScreenshotStatusBarSlot({
    windowWidthVp: 393,
    windowHeightVp: 852,
    safeTopVp: 48,
    cutoutRectsVp: []
  });
  assert.ok(clear);
  const grazingCutout = computeScreenshotStatusBarSlot({
    windowWidthVp: 393,
    windowHeightVp: 852,
    safeTopVp: 48,
    cutoutRectsVp: [{ left: clear.xVp - 22, top: clear.yVp, width: 20, height: 18 }]
  });
  assert.equal(grazingCutout, null, 'cutout within CUTOUT_CLEARANCE_VP of slot must skip cleanly');
});

test('status-bar slot skips on landscape, wide/tablet, unfolded foldable, hidden status bar, short status bar, and narrow phones', () => {
  // Landscape phone
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 852, windowHeightVp: 393, safeTopVp: 44 }),
    null
  );
  // Square window
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 500, windowHeightVp: 500, safeTopVp: 44 }),
    null
  );
  // Wide / tablet flag
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 393, windowHeightVp: 852, safeTopVp: 48, isWide: true }),
    null
  );
  // Wide portrait tablet / unfolded foldable >= 600vp
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 640, windowHeightVp: 960, safeTopVp: 48 }),
    null
  );
  // Status bar hidden (immersive / fullscreen)
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 393, windowHeightVp: 852, safeTopVp: 48, statusBarHidden: true }),
    null
  );
  // Short status bar (< MINIMUM_SAFE_TOP_VP)
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 393, windowHeightVp: 852, safeTopVp: MINIMUM_SAFE_TOP_VP - 1 }),
    null
  );
  // Extremely narrow phone (310vp -> 310 - 2*96 = 118 < 128)
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 310, windowHeightVp: 700, safeTopVp: 44 }),
    null
  );
  // Oversized requested lockup width
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: 390, windowHeightVp: 844, safeTopVp: 44, lockupWidthVp: 260 }),
    null
  );
  // Invalid / non-finite metrics
  assert.equal(
    computeScreenshotStatusBarSlot({ windowWidthVp: NaN, windowHeightVp: 844, safeTopVp: 44 }),
    null
  );
});

test('cutout normalization, snapshot pixel scaling, palette, pref parsing, and debounce helpers behave deterministically', () => {
  const normalized = normalizeCutoutRectsPxToVp(
    [
      null,
      undefined,
      { left: 0, top: 0, width: 0, height: 0 },
      { left: 600, top: 32, width: 96, height: 64 },
      { left: NaN, top: 0, width: 50, height: 50 }
    ],
    3.2
  );
  assert.equal(normalized.length, 1);
  assert.equal(normalized[0].left, 600 / 3.2);
  assert.equal(normalized[0].top, 10);
  assert.equal(normalized[0].width, 30);
  assert.equal(normalized[0].height, 20);
  assert.deepEqual(normalizeCutoutRectsPxToVp(normalized, 0), []);

  const slot = computeScreenshotStatusBarSlot({
    windowWidthVp: 393,
    windowHeightVp: 852,
    safeTopVp: 48
  });
  assert.ok(slot);
  const px = scaleSlotToSnapshotPixels(slot, 393, 852, 1179, 2556);
  assert.ok(px);
  assert.equal(px.heightPx, Math.round(slot.heightVp * 3));
  assert.ok(px.xPx >= 0 && px.xPx + px.widthPx <= 1179);
  assert.ok(px.yPx >= 0 && px.yPx + px.heightPx <= 2556);
  assert.equal(scaleSlotToSnapshotPixels(slot, 0, 852, 1179, 2556), null);

  assert.equal(SCREENSHOT_BANNER_PREF_KEY, 'ui.screenshotBanner');
  assert.equal(SCREENSHOT_BANNER_DEFAULT_ENABLED, true);
  assert.equal(SCREENSHOT_WATERMARK_REPOSITORY, 'nwverse/persona');
  assert.ok(SCREENSHOT_GITHUB_MARK_SVG_PATH.startsWith('M10.226'));

  assert.equal(parseScreenshotBannerPref(undefined), true);
  assert.equal(parseScreenshotBannerPref(''), true);
  assert.equal(parseScreenshotBannerPref('true'), true);
  assert.equal(parseScreenshotBannerPref('1'), true);
  assert.equal(parseScreenshotBannerPref('false'), false);
  assert.equal(parseScreenshotBannerPref('0'), false);
  assert.equal(parseScreenshotBannerPref('FALSE'), false);
  assert.equal(serializeScreenshotBannerPref(true), 'true');
  assert.equal(serializeScreenshotBannerPref(false), 'false');

  const lightPalette = resolveScreenshotWatermarkPalette(false);
  const darkPalette = resolveScreenshotWatermarkPalette(true);
  assert.notEqual(lightPalette.foreground, darkPalette.foreground);
  assert.notEqual(lightPalette.pillFill, darkPalette.pillFill);

  assert.equal(shouldAcceptScreenshotEvent(1000, 0), true);
  assert.equal(shouldAcceptScreenshotEvent(1000 + SCREENSHOT_CAPTURE_DEBOUNCE_MS - 1, 1000), false);
  assert.equal(shouldAcceptScreenshotEvent(1000 + SCREENSHOT_CAPTURE_DEBOUNCE_MS, 1000), true);
  assert.equal(shouldAcceptScreenshotEvent(NaN, 0), false);
});

test('HarmonyOS ArkTS wiring connects DeviceLook, PhoneAppearanceSettings, SettingsPage, ShellOverlayHost, FloatingToastOverlay, and Index', () => {
  const deviceLookSrc = readEts('models/DeviceLook.ets');
  assert.match(deviceLookSrc, /const SCREENSHOT_BANNER_KEY: string = 'ui\.screenshotBanner';/);
  assert.match(deviceLookSrc, /@Trace screenshotBannerEnabled: boolean = true;/);
  assert.match(deviceLookSrc, /setScreenshotBannerEnabled\(on: boolean\): Promise<boolean>/);

  const phoneAppearanceSrc = readEts('components/PhoneAppearanceSettings.ets');
  assert.match(phoneAppearanceSrc, /this\.screenshotBannerSwitch\(\)/);
  assert.match(phoneAppearanceSrc, /ScreenshotBannerSettingRow\(\{/);
  assert.match(phoneAppearanceSrc, /identity:\s*'settings\.appearance\.screenshot_banner'/);

  const settingsPageSrc = readEts('components/SettingsPage.ets');
  assert.match(settingsPageSrc, /ScreenshotBannerSettingRow\(\{/);
  assert.match(settingsPageSrc, /identity:\s*'appearance\.screenshot-banner'/);

  const envSrc = readEts('platform/NativeEnvironment.ets');
  assert.match(envSrc, /TYPE_CUTOUT/);
  assert.match(envSrc, /subscribeScreenshot\(/);
  assert.match(envSrc, /win\.on\('screenshot'/);
  assert.match(envSrc, /win\.off\('screenshot'/);

  const hostSrc = readEts('components/settings/ScreenshotWatermarkViews.ets');
  assert.match(hostSrc, /export struct ScreenshotBannerSettingRow/);
  assert.match(hostSrc, /setScreenshotBannerEnabled/);
  assert.match(hostSrc, /export struct ScreenshotWatermarkHost/);
  assert.match(hostSrc, /aboutToDisappear\(\): void/);
  assert.match(hostSrc, /this\.stopListener\(\)/);
  assert.match(hostSrc, /captureWatermarkedScreenshot\(/);
  assert.match(hostSrc, /shareWatermarkedScreenshot\(/);
  assert.match(hostSrc, /saveWatermarkedScreenshot\(/);
  assert.match(hostSrc, /\.id\('screenshot\.watermark\.banner'\)/);
  assert.match(hostSrc, /\.id\('screenshot\.watermark\.share'\)/);
  assert.match(hostSrc, /\.id\('screenshot\.watermark\.save'\)/);
  assert.match(hostSrc, /\.id\('screenshot\.watermark\.dismiss'\)/);
  assert.match(hostSrc, /waitForCleanFrame\(/);
  assert.match(hostSrc, /onSnapshotCaptured:/);
  assert.match(hostSrc, /outcome === 'saved'/);

  const platformSrc = readEts('platform/NativeScreenshotWatermark.ets');
  assert.match(platformSrc, /DocumentViewPicker/);
  assert.doesNotMatch(platformSrc, /context\.filesDir/);

  const toastSrc = readEts('components/FloatingToastOverlay.ets');
  assert.match(toastSrc, /ScreenshotWatermarkHost\(\{/);

  const overlaySrc = readEts('components/ShellOverlayHost.ets');
  assert.match(overlaySrc, /screenshotWatermarkLook:\s*this\.look/);
  assert.match(overlaySrc, /screenshotWatermarkIsWide:\s*this\.isWide/);

  const indexSrc = readEts('pages/Index.ets');
  assert.match(indexSrc, /ShellOverlayHost\(\{[\s\S]*?look:\s*this\.look,\s*environment:\s*this\.environment/);
});

test('HarmonyOS screenshot watermark strings exist across base, en_US, zh_CN, and ja_JP with 100% parity', () => {
  const requiredKeys = [
    'phone_look_screenshot_banner',
    'phone_look_screenshot_banner_note',
    'screenshot_watermark_preparing',
    'screenshot_watermark_ready',
    'screenshot_watermark_share',
    'screenshot_watermark_save',
    'screenshot_watermark_saved',
    'screenshot_watermark_save_failed',
    'screenshot_watermark_share_failed'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const raw = JSON.parse(readFileSync(resolve(resRoot, locale, 'element/phone_appearance_settings.json'), 'utf8'));
    const byName = new Map(raw.string.map((entry) => [entry.name, entry.value]));
    for (const key of requiredKeys) {
      assert.ok(byName.has(key), `${locale}/phone_appearance_settings.json missing ${key}`);
      assert.ok(typeof byName.get(key) === 'string' && byName.get(key).trim().length > 0, `${locale} ${key} must be non-empty`);
    }
    assert.ok(byName.get('phone_look_screenshot_banner_note').includes('nwverse/persona'), `${locale} note must mention nwverse/persona`);
  }
});
