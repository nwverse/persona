import { Colors } from '../../design/Colors';
import { PhoneStyle } from '../../design/PhoneStyle';
import { tr, trError } from '../../design/Strings';
import { Tokens } from '../../design/Tokens';
import { ClientModel } from '../../models/ClientModel';
import { ManagementModel } from '../../models/ManagementModel';
import { toastCenter } from '../../models/ToastCenter';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';

/** Show badge in navigation (#53043), on the settings page of an extension whose Hub knows the switch. */
@ComponentV2
export struct ExtensionNavBadgeSection {
  @Require @Param model: ClientModel;
  @Require @Param management: ManagementModel;
  /** Whether that page is still on screen. A save that fails later is told in a toast. */
  @Require @Param shown: () => boolean;
  @Local private env: NativeEnvironment = nativeEnvironment;

  build() {
    Row({ space: Tokens.spaceS }) {
      Column({ space: Tokens.spaceXxs }) {
        Text(tr('extension_nav_badge_title'))
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
        Text(tr('extension_nav_badge_detail'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.secondary)
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      Toggle({ type: ToggleType.Switch, isOn: this.management.extensionNavBadgeOn() })
        .selectedColor(Colors.positive)
        .enabled(!this.management.extensionNavBadgeSaving() && this.model.connected &&
          this.model.viewerRole !== 'answer_only' && this.model.viewerRole !== 'read_only')
        .accessibilityText(tr('extension_nav_badge_title'))
        .onChange((on: boolean) => {
          if (on === this.management.extensionNavBadgeOn()) return;
          void this.management.setExtensionNavBadge(this.model, on, this.shown,
            (error: string): void => toastCenter.error(trError(error)));
        })
        .id('extension.nav_badge')
    }
    .width('100%')
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .id('extension.nav_badge.card')
  }
}
