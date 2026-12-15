import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';

@ComponentV2
export struct FollowUpModeToggle {
  @Param @Require model: ClientModel;
  @Param compact: boolean = false;
  @Param compactSlab: boolean = false;
  @Param canSend: boolean = true;

  private toggleMode(): void {
    if (!this.canSend || this.model.interjectBackgroundSaving) return;
    Haptics.selection();
    const next = !this.model.interjectBackground;
    this.model.setInterjectBackground(next).then((ok: boolean) => {
      if (!ok && this.model.interjectBackgroundError) {
        toastCenter.error(this.model.interjectBackgroundError === 'follow_up_toggle_unconfirmed'
          ? tr('follow_up_toggle_unconfirmed')
          : tr('follow_up_toggle_failed').replace('{error}', this.model.interjectBackgroundError));
      }
    }).catch(() => undefined);
  }

  build() {
    Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.fine }) {
        SymbolGlyph(this.model.interjectBackground ? $r('sys.symbol.bolt') : $r('sys.symbol.clock'))
          .fontSize('12vp')
          .fontColor([this.model.interjectBackground ? Colors.link : Colors.secondary])
          .accessibilityLevel('no')
        if (!this.compact) {
          Text(tr(this.model.interjectBackground ? 'follow_up_steer_short' : 'follow_up_queue_short'))
            .fontSize(Tokens.typeSize('label', this.compactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(this.model.interjectBackground ? FontWeight.SemiBold : FontWeight.Medium)
            .fontColor(this.model.interjectBackground ? Colors.link : Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: 4, bottom: 4 })
      .alignItems(VerticalAlign.Center)
    }
    .constraintSize({ minHeight: 28 })
    .backgroundColor(this.model.interjectBackground ? Colors.selection : Colors.control)
    .borderRadius(Tokens.radiusCapsule)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.model.interjectBackground ? Colors.link : Colors.hairlineGlass,
      radius: Tokens.radiusCapsule
    })
    .opacity(this.model.interjectBackgroundSaving ? 0.6 : 1)
    .enabled(!this.model.interjectBackgroundSaving)
    .responseRegion(ButtonStyles.barTouchRegion(28))
    .accessibilityText(tr(this.model.interjectBackground ? 'follow_up_steer_tip' : 'follow_up_queue_tip'))
    .bindTips(tr(this.model.interjectBackground ? 'follow_up_steer_tip' : 'follow_up_queue_tip'))
    .onClick(() => this.toggleMode())
    .id('chat.follow_up_mode')
  }
}
