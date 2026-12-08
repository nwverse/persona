import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ApprovalCommandPreview, approvalCommandPreview } from '../core/ApprovalExplanation';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Haptics } from '../platform/Haptics';
import { ClientModel } from '../models/ClientModel';
import {
  agentPendingCards,
  interactionPermissionSubject,
  interactionPermissionTool,
  interactionRawData,
  interactionToolInput
} from '../models/InteractionDecision';
import { DecisionDrafts } from '../models/QuestionWorkspace';
import { Decision, Wire } from '../models/Wire';
import { CardDetailsSheet } from './CardDetailsSheet';
import { Disclosure } from './Disclosure';
import { InteractionDecisionForm } from './InteractionDecisionForm';

/**
 * Composer-slot pending agent cards for the active conversation (`inTray = false`).
 * Card actions follow `InteractionDecisionForm`'s non-tray contract (no task `later`/`dismiss` put-aside actions).
 */
@ComponentV2
export struct AgentPendingCards {
  @Require @Param model: ClientModel;
  @Require @Param room: number;
  @Param keyboard: boolean = false;
  @Event onCountHeight:(height:number)=>void = (_height:number):void => {};
  @Event admission: () => boolean = () => false;
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;
  @Event onViewTerminal: () => void = () => {};
  @Local contentHeight: number = 0;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private previewDetailsOpen: boolean = false;
  @Local private previewDetailsTitle: string = '';
  @Local private previewDetailsBody: string = '';
  @Local private previewDetailsReferences: string = '';
  @Local private previewDetailsRaw: string = '';
  @Local private previewDetailsKey: string = '';
  private list: Scroller = new Scroller();
  private drafts: DecisionDrafts = new DecisionDrafts();
  private previousIds: string[] = [];

  @Computed get cards(): Decision[] { return agentPendingCards(this.model.pendingDecisions, this.model.decision); }
  @Computed get owner(): string { return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.model.target()]); }
  @Computed get overRoom(): boolean { return this.keyboard || this.contentHeight > this.room + 1; }
  @Computed get showCount(): boolean { return this.cards.length > 1 && this.overRoom; }
  private stackHeight(): number | undefined {
    if (this.contentHeight<=0) return undefined;
    return Math.min(this.room,this.contentHeight+(this.overRoom ? 24 : 0));
  }

  aboutToAppear(): void { this.updateCards(); }
  @Monitor('cards', 'owner') updateCards(): void {
    const ids = this.cards.map((request: Decision) => request.id);
    this.drafts.bind(this.owner);
    this.drafts.retain(ids);
    if (this.previousIds.length && ids.some((id: string) => !this.previousIds.includes(id))) {
      try {
        this.list.scrollTo({
          xOffset: 0,
          yOffset: 0,
          animation: this.env.reduceMotion ? false : { duration: MotionTokens.stateMs, curve: Curve.EaseOut }
        });
      } catch (_) {
        this.list.scrollEdge(Edge.Top);
      }
    }
    this.previousIds = ids;
  }

  private ticket(request: Decision): () => boolean {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration(), target = owner.target();
    return (): boolean => this.admission() && this.model === owner && owner.connected && owner.owns(generation, scope) &&
      owner.target() === target && (owner.pendingDecisions.includes(request) || !owner.pendingDecisions.length && owner.decision === request);
  }

  private commandPreviewFor(request: Decision): ApprovalCommandPreview | undefined {
    if (request.kind !== 'permission') return undefined;
    const raw = interactionRawData(request);
    const tool = Wire.text(raw, 'tool_name');
    if (['secret_run', 'secret_handoff'].includes(tool) || Wire.bool(raw, 'secret')) return undefined;
    const preview = approvalCommandPreview(raw, 4, interactionPermissionSubject(request));
    if (!preview || (!preview.distinctFromSubject && !preview.showGatedReferences)) return undefined;
    return preview;
  }

  private openCommandPreviewDetails(request: Decision, preview: ApprovalCommandPreview): void {
    Haptics.selection();
    this.previewDetailsTitle = interactionPermissionTool(request) || tr('disclosure_details');
    this.previewDetailsBody = preview.commandText;
    this.previewDetailsReferences = preview.showGatedReferences ? preview.gatedReferences.join(' · ') : '';
    const input = interactionToolInput(request);
    this.previewDetailsRaw = Object.keys(input).length > 0 ? JSON.stringify(input, null, 2) : request.raw;
    this.previewDetailsKey = this.owner + '/' + request.id + '/' + request.raw;
    this.previewDetailsOpen = true;
  }

  @Builder commandPreviewCard(request: Decision, preview: ApprovalCommandPreview) {
    Column({ space: Tokens.spaceXs }) {
      if (preview.distinctFromSubject && preview.previewText) {
        Text(tr('w42b2_approval_command_preview'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .width('100%')
        Text(preview.previewText)
          .fontFamily('monospace')
          .fontSize(Tokens.typeSize('codeBlock', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('codeBlock'))
          .maxFontScale(Tokens.typeMaxScale('codeBlock'))
          .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.ink)
          .maxLines(4)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .padding(Tokens.spaceM)
          .backgroundColor(Colors.subtle)
          .borderRadius(Tokens.radiusControl)
          .id('agent.pending.command_preview.' + request.id)
      }
      if (preview.showGatedReferences) {
        Text(preview.gatedReferences.join(' · '))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .wordBreak(WordBreak.BREAK_WORD)
          .width('100%')
          .id('agent.pending.command_refs.' + request.id)
      }
      Disclosure({
        open: false,
        kind: 'details',
        label: tr('disclosure_details'),
        viewId: 'agent.pending.command_details.' + request.id,
        onToggle: () => this.openCommandPreviewDetails(request, preview)
      })
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceM)
    .backgroundColor(Colors.styleCard || Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: Tokens.radiusCard
    })
  }

  @Builder previewDetailsSheetBuilder() {
    CardDetailsSheet({
      title: this.previewDetailsTitle || tr('disclosure_details'),
      bodyText: this.previewDetailsBody,
      bodyFormat: 'code',
      referencesText: this.previewDetailsReferences,
      rawLabel: tr('disclosure_original'),
      rawText: this.previewDetailsRaw,
      requestKey: this.previewDetailsKey,
      onLink: (address: string) => this.onLink(address),
      onClose: () => { this.previewDetailsOpen = false; }
    })
  }

  build() {
    Column({ space: 8 }) {
      if (this.showCount) {
        Row({ space: 6 }) {
          Circle().width(7).height(7).fill(Colors.needsMark).accessibilityLevel('no')
          Text(tr('chat_pending_cards_count').replace('{count}', String(this.cards.length)))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(600).fontColor(Colors.ink)
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        }
          .padding({ left: 10, right: 10, top: 4, bottom: 4 })
          .backgroundColor(Colors.styleID === 'glass' ? Colors.glassSurface : Colors.surface)
          .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
          .borderRadius(12)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.floatingBorder(this.env.dark), radius: 12 })
          .shadow(PhoneStyle.floatingElevation(this.env.dark))
          .margin({ left: 2 })
          .id('chat.pending.count')
          .onAreaChange((_old:Area,area:Area) => {
            const h=Number(area.height); if (h>0) this.onCountHeight(h);
          })
      }
      Stack({ alignContent: Alignment.Top }) {
        Scroll(this.list) {
          Column() {
            Column({ space: 12 }) {
              ForEach(this.cards, (request: Decision) => {
                Column({ space: Tokens.spaceXs }) {
                  InteractionDecisionForm({ model: this.model, request: request, agentCard: true,
                    heightLimit: this.cards.length === 1 ? this.room : 0, draft: this.drafts.draft(request), draftSession: this.owner,
                    admission: this.ticket(request), onLink: this.onLink, onScopedLink: this.onScopedLink, onViewTerminal: this.onViewTerminal })
                  if (this.commandPreviewFor(request)) {
                    this.commandPreviewCard(request, this.commandPreviewFor(request)!)
                  }
                }.width('100%')
                  .transition(Motion.fadeScale(this.env.reduceMotion, 0.97))
                  .id('chat.pending.card.' + request.id)
              }, (request: Decision) => this.owner + '/' + request.id + '/' + request.raw)
            }.width('100%')
            .onAreaChange((_old: Area, area: Area) => {
              const height = Number(area.height);
              if (Number.isFinite(height) && Math.abs(height - this.contentHeight) > 0.5) this.contentHeight = height;
            })
          }.width('100%').padding({top:this.overRoom ? 16 : 2,bottom:this.overRoom ? 12 : 4})
        }.width('100%').height(this.stackHeight()).align(Alignment.TopStart).scrollBar(BarState.Auto)
          .constraintSize({ maxHeight: this.room }).id('chat.pending.cards')
        if (this.overRoom) {
          Row().width('100%').height(16)
            .linearGradient({ direction: GradientDirection.Bottom, colors: [[Colors.canvas, 0], [Color.Transparent, 1]] })
            .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
        }
      }.width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).padding({bottom:this.keyboard ? 0 : 2})
      .bindSheet($$this.previewDetailsOpen, this.previewDetailsSheetBuilder(), {
        height: SheetSize.MEDIUM,
        showClose: false,
        dragBar: true
      })
  }
}
