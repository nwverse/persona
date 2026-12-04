import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';

@Entry({ useSharedStorage: true })
@Component
struct LiveViewCardPage {
  @LocalStorageProp('mode') mode: string = 'fleet';
  @LocalStorageProp('phase') phase: string = 'working';
  @LocalStorageProp('title') title: string = 'Persona';
  @LocalStorageProp('subtitle') subtitle: string = '';
  @LocalStorageProp('needsYou') needsYou: string = '0';
  @LocalStorageProp('working') working: string = '0';
  @LocalStorageProp('unread') unread: string = '0';
  @LocalStorageProp('item0') item0: string = '';
  @LocalStorageProp('item1') item1: string = '';
  @LocalStorageProp('topic') topic: string = '';
  @LocalStorageProp('status') status: string = '';
  @LocalStorageProp('colorMode') colorMode: string = 'light';
  @LocalStorageProp('fontColor') fontColor: string = '';

  private primaryTextColor(): ResourceColor {
    if (this.fontColor && /^#[0-9A-Fa-f]{6,8}$/.test(this.fontColor)) return this.fontColor;
    return Colors.ink;
  }

  private recordingAccentColor(): ResourceColor {
    if (this.phase === 'paused') return Colors.working;
    if (this.phase === 'uploading') return Colors.action;
    return Colors.danger;
  }

  @Builder
  private countPill(label: string, count: string, accentText: ResourceColor, accentBg: ResourceColor) {
    Row({ space: Tokens.fine }) {
      Text(count)
        .fontSize(Tokens.typeSize('badge'))
        .minFontScale(Tokens.typeMinScale('badge'))
        .maxFontScale(Tokens.typeMaxScale('badge'))
        .fontWeight(FontWeight.Bold)
        .fontColor(accentText)
      Text(label)
        .fontSize(Tokens.typeSize('label'))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .padding({ left: Tokens.gap, right: Tokens.gap, top: Tokens.fine, bottom: Tokens.fine })
    .borderRadius(Tokens.radiusControl)
    .backgroundColor(accentBg)
  }

  build() {
    Column({ space: Tokens.spaceXs }) {
      if (this.mode === 'recording') {
        Row({ space: Tokens.spaceXs }) {
          Circle({ width: Tokens.gap, height: Tokens.gap })
            .fill(this.recordingAccentColor())
          Text(this.topic || this.title || tr('live_view_recording_default_topic'))
            .fontSize(Tokens.typeSize('secondary'))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          Text(tr('live_view_card_recording_badge'))
            .fontSize(Tokens.typeSize('badge'))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.danger)
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.hairline, bottom: Tokens.hairline })
            .borderRadius(Tokens.radiusBadge)
            .backgroundColor(Colors.dangerWash)
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        if (this.status) {
          Text(this.status)
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }
      } else {
        Row({ space: Tokens.spaceXs }) {
          if (Number(this.needsYou) > 0) {
            this.countPill(tr('live_view_card_needs_badge'), this.needsYou, Colors.needs, Colors.needsWash)
          }
          if (Number(this.working) > 0) {
            this.countPill(tr('live_view_card_working_badge'), this.working, Colors.working, Colors.workingWash)
          }
          if (Number(this.unread) > 0) {
            this.countPill(tr('live_view_card_unread_badge'), this.unread, Colors.unread, Colors.unreadWash)
          }
        }
        .width('100%')

        if (this.item0) {
          Text(this.item0)
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        } else if (this.subtitle) {
          Text(this.subtitle)
            .fontSize(Tokens.typeSize('caption'))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(this.primaryTextColor())
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }

        if (this.item1) {
          Text(this.item1)
            .fontSize(Tokens.typeSize('label'))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }
      }
    }
    .width('100%')
    .padding({ top: Tokens.fine, bottom: Tokens.fine })
    .alignItems(HorizontalAlign.Start)
  }
}
