import { Colors } from '../../design/Colors';
import { PhoneStyle } from '../../design/PhoneStyle';
import { Tokens } from '../../design/Tokens';
import { tr } from '../../design/Strings';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';

/**
 * Compact settings link card leading to the relocated Huawei Health Service Kit sync
 * settings page (#41710). Lives under `components/health/` so legacy `HealthWorkspacePage`
 * adds no raw interactive controls while preserving a one-tap jump to Device / Health Settings.
 */
@ComponentV2
export struct HealthSyncSettingsCard {
  @Param testId: string = 'health.kit.sync.settings';
  @Param compact: boolean = false;
  @Event onOpenHealthSettings: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private isCompact(): boolean {
    return this.compact || this.env.isCompactSlab;
  }

  build() {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.gap }) {
        SymbolGlyph($r('sys.symbol.heart'))
          .fontSize(Tokens.interfaceFontVp(17, this.env.fontScale))
          .fontColor([Colors.healthRose])
          .accessibilityLevel('no')
        Column({ space: Tokens.spaceXxs }) {
          Text(tr('health_kit_sync_title'))
            .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600)
            .fontColor(Colors.ink)
            .width('100%')
          Text(tr('health_kit_sync_manage_settings'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width('100%')
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)
        SymbolGlyph($r('sys.symbol.chevron_right'))
          .fontSize('14vp')
          .fontColor([Colors.secondary])
          .accessibilityLevel('no')
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.touch })
      .alignItems(VerticalAlign.Center)
    }
    .buttonStyle(ButtonStyleMode.TEXTUAL)
    .width('100%')
    .padding({ left: 20, right: 20, top: 14, bottom: 14 })
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusPanel)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusPanel })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .onClick(() => { Haptics.tap(); this.onOpenHealthSettings(); })
    .id(this.testId)
  }
}
