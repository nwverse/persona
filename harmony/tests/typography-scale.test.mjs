import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

const tokensSrc = readFileSync(new URL('../entry/src/main/ets/design/Tokens.ets', import.meta.url), 'utf8');
const Tokens = new Function(
  'return ' + stripTypeScriptTypes(tokensSrc.slice(tokensSrc.indexOf('export class Tokens')).replace('export class ', 'class '))
)();

const ROLES = [
  'largeTitle',
  'display',
  'pageTitle',
  'navTitle',
  'cardTitle',
  'bodyUi',
  'bodyReading',
  'secondary',
  'sectionHeader',
  'caption',
  'label',
  'badge',
  'codeBlock',
  'inlineCode',
  'buttonPrimary',
  'buttonSecondary',
  'metricHero',
  'metricCompact'
];

const SCALES = [0.85, 1, 1.15, 1.3, 1.45, 1.75, 2, 3.2];
const READING_ROLES = new Set(['bodyReading', 'inlineCode']);

test('Tokens exposes 18 PersonaTypeRole entries with monotonic scaling across 0.85x to 3.2x for standard and compact', () => {
  assert.equal(ROLES.length, 18);
  assert.equal(Tokens.tabularNumerals, '"tnum" 1');
  assert.equal(Tokens.proportionalNumerals, '"pnum" 1');
  assert.equal(Tokens.typeLargeTitle, 32);
  assert.equal(Tokens.compactBreakpointVp, 380);
  assert.equal(Tokens.isCompactWidth(0), false);
  assert.equal(Tokens.isCompactWidth(380), true);
  assert.equal(Tokens.isCompactWidth(381), false);

  for (const compact of [false, true]) {
    for (const role of ROLES) {
      const base = Tokens.typeSize(role, compact);
      assert.ok(base > 0, `${role} compact=${compact} base > 0`);
      let prev = 0;
      for (const scale of SCALES) {
        const eff = Tokens.effectiveFontVp(role, scale, compact);
        assert.ok(eff >= prev, `${role} compact=${compact} scale=${scale} monotonic (${eff} >= ${prev})`);
        prev = eff;

        const capped = Tokens.cappedFontVp(role, scale, compact);
        assert.match(capped, /^\d+(\.\d+)?vp$/);

        const lhStr = Tokens.typeLineHeightVp(role, scale, compact);
        assert.match(lhStr, /^\d+(\.\d+)?vp$/);
        const lh = Number.parseFloat(lhStr);
        assert.ok(lh + 0.05 >= 1.15 * eff, `${role} compact=${compact} scale=${scale} lineHeight ${lh} >= 1.15 * ${eff}`);
      }

      const at175 = Tokens.effectiveFontVp(role, 1.75, compact);
      const at200 = Tokens.effectiveFontVp(role, 2.0, compact);
      const at320 = Tokens.effectiveFontVp(role, 3.2, compact);
      if (READING_ROLES.has(role)) {
        assert.ok(at200 > at175, `${role} scales above 1.75x`);
        assert.ok(at320 > at200, `${role} scales up to 3.0x`);
        assert.ok(Math.abs(at320 - base * 3.0) < 1e-9);
      } else {
        assert.equal(at175, at200, `${role} compact=${compact} plateaus between 1.75x and 2.0x`);
        assert.equal(at200, at320, `${role} compact=${compact} plateaus between 2.0x and 3.2x`);
      }
    }
  }
});

test('badge floor, typeMinScaleFor, and PhoneStyle.scaledMetric honor compact slab bounds', () => {
  assert.equal(Tokens.effectiveFontVp('badge', 0.85, false), 12);
  assert.equal(Tokens.effectiveFontVp('badge', 0.85, true), 11);
  assert.ok(Tokens.effectiveFontVp('badge', 0.85, true) >= 11);

  assert.equal(Tokens.typeMinScaleFor(11), 0.96);
  assert.equal(Tokens.typeMinScaleFor(12), 0.96);
  assert.equal(Tokens.typeMinScaleFor(13), 0.92);
  assert.equal(Tokens.typeMinScaleFor(14), 0.90);
  assert.equal(Tokens.typeMinScaleFor(15), 0.90);
  assert.equal(Tokens.typeMinScaleFor(16), 0.88);
  assert.equal(Tokens.typeMinScaleFor(17), 0.88);
  assert.equal(Tokens.typeMinScaleFor(22), 0.85);

  const phoneStyleSrc = readFileSync(new URL('../entry/src/main/ets/design/PhoneStyle.ets', import.meta.url), 'utf8');
  const styleClass = phoneStyleSrc.slice(phoneStyleSrc.indexOf('export class PhoneStyle'), phoneStyleSrc.indexOf('export type NavigationMark')).replace('export class ', 'class ');
  const PhoneStyle = new Function('Tokens', 'Colors', '$r', 'return ' + stripTypeScriptTypes(styleClass))(Tokens, {}, () => ({}));
  assert.ok(Math.abs(PhoneStyle.scaledMetric(44, 58, 0.85) - 44 * 0.88) < 1e-9);
  assert.ok(Math.abs(PhoneStyle.scaledMetric(44, 58, 0.9) - 44 * 0.9) < 1e-9);
  assert.equal(PhoneStyle.scaledMetric(44, 58, 1), PhoneStyle.formSize(44, 58, 1));
  assert.equal(PhoneStyle.scaledMetric(44, 58, 1.5), PhoneStyle.formSize(44, 58, 1.5));
});
