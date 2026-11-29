import { Colors } from '../design/Colors';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import {
  assistantSettingsPath,
  buildOwnerApprovalPhrasesPayload,
  buildOwnerApprovalSwitchPayload,
  OWNER_APPROVAL_MAX_PHRASES,
  OwnerApprovalConfig,
  parseApprovalPhrasesText,
  parseOwnerApprovalConfig,
  phrasesEqual,
  validateApprovalPhrases,
  verifyOwnerApprovalPhrasesResponse,
  verifyOwnerApprovalSwitchResponse
} from '../core/PushIntercepts';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct OwnerApprovalSheet {
  @Require @Param model: ClientModel;
  @Event onClose: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private config: OwnerApprovalConfig | undefined = undefined;
  @Local private supported: boolean = true;
  @Local private loading: boolean = true;
  @Local private saving: boolean = false;
  @Local private phraseText: string = '';
  @Local private failureMessage: string = '';

  private mounted: boolean = false;
  private revision: number = 0;

  aboutToAppear(): void {
    this.mounted = true;
    void this.loadSettings();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.revision++;
  }

  @Monitor('model', 'model.connected', 'model.profile')
  onModelChanged(): void {
    void this.loadSettings();
  }

  @Computed get parsedPhrases(): string[] {
    return parseApprovalPhrasesText(this.phraseText);
  }

  private phrasesValidationError(): string {
    const check = validateApprovalPhrases(this.parsedPhrases);
    return check.valid ? '' : tr(check.errorKey);
  }

  private isPhrasesChanged(): boolean {
    if (!this.config) return false;
    return !phrasesEqual(this.parsedPhrases, this.config.owner_reply_approval_phrases);
  }

  private async loadSettings(): Promise<void> {
    const owner = this.model;
    const rev = ++this.revision;
    if (!owner.connected && !owner.demo) {
      this.loading = false;
      this.failureMessage = tr('offline');
      return;
    }
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const current = (): boolean => this.mounted && rev === this.revision && owner === this.model && owner.owns(generation, scope);
    this.loading = true;
    this.failureMessage = '';
    try {
      const res = await owner.repo().call(assistantSettingsPath());
      if (!current()) return;
      const parsed = parseOwnerApprovalConfig(res);
      if (!parsed.supported) {
        this.supported = false;
        this.config = undefined;
        return;
      }
      this.supported = true;
      this.config = parsed;
      this.phraseText = parsed.owner_reply_approval_phrases.join('\n');
    } catch (err) {
      if (!current()) return;
      this.failureMessage = trError((err as Error).message || 'failed');
    } finally {
      if (current()) this.loading = false;
    }
  }

  private async saveSwitch(field: 'reply' | 'persistent', on: boolean): Promise<void> {
    const owner = this.model;
    const before = this.config;
    if (this.saving || !before || !before.supported) return;
    const currentValue = field === 'reply' ? before.owner_reply_approval : before.persistent_owner_action_cards;
    if (currentValue === on) return;

    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const admit = (): boolean => this.mounted && owner === this.model && owner.owns(generation, scope);
    this.saving = true;
    this.failureMessage = '';
    this.config = {
      supported: true,
      manager: before.manager,
      owner_reply_approval: field === 'reply' ? on : before.owner_reply_approval,
      persistent_owner_action_cards: field === 'persistent' ? on : before.persistent_owner_action_cards,
      owner_reply_approval_phrases: before.owner_reply_approval_phrases.slice()
    };

    try {
      const answeredRaw = await owner.repo().call(
        assistantSettingsPath(),
        'PUT',
        buildOwnerApprovalSwitchPayload(field, on),
        '',
        admit
      );
      if (!admit()) return;
      const answered = parseOwnerApprovalConfig(answeredRaw);
      if (!verifyOwnerApprovalSwitchResponse(answered, before.manager, field, on)) {
        throw new Error('owner_approval_not_confirmed');
      }
      const persistedRaw = await owner.repo().call(assistantSettingsPath());
      if (!admit()) return;
      const persisted = parseOwnerApprovalConfig(persistedRaw);
      if (!verifyOwnerApprovalSwitchResponse(persisted, before.manager, field, on)) {
        throw new Error('owner_approval_not_confirmed');
      }
      this.config = persisted;
      this.phraseText = persisted.owner_reply_approval_phrases.join('\n');
      Haptics.success();
    } catch (err) {
      if (!admit()) return;
      this.config = before;
      this.failureMessage = trError((err as Error).message || 'failed');
      Haptics.error();
      toastCenter.error(this.failureMessage);
    } finally {
      if (admit()) this.saving = false;
    }
  }

  private async savePhrases(): Promise<void> {
    const owner = this.model;
    const before = this.config;
    if (this.saving || !before || !before.supported) return;
    const wanted = this.parsedPhrases;
    const check = validateApprovalPhrases(wanted);
    if (!check.valid) {
      this.failureMessage = tr(check.errorKey);
      Haptics.error();
      return;
    }

    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const admit = (): boolean => this.mounted && owner === this.model && owner.owns(generation, scope);
    this.saving = true;
    this.failureMessage = '';

    try {
      const answeredRaw = await owner.repo().call(
        assistantSettingsPath(),
        'PUT',
        buildOwnerApprovalPhrasesPayload(check.phrases),
        '',
        admit
      );
      if (!admit()) return;
      const answered = parseOwnerApprovalConfig(answeredRaw);
      if (!verifyOwnerApprovalPhrasesResponse(answered, before.manager, check.phrases)) {
        throw new Error('owner_approval_phrases_not_confirmed');
      }
      const persistedRaw = await owner.repo().call(assistantSettingsPath());
      if (!admit()) return;
      const persisted = parseOwnerApprovalConfig(persistedRaw);
      if (!verifyOwnerApprovalPhrasesResponse(persisted, before.manager, check.phrases)) {
        throw new Error('owner_approval_phrases_not_confirmed');
      }
      this.config = persisted;
      this.phraseText = persisted.owner_reply_approval_phrases.join('\n');
      Haptics.success();
      toastCenter.success(tr('owner_approval_saved_toast'));
    } catch (err) {
      if (!admit()) return;
      this.config = before;
      this.failureMessage = trError((err as Error).message || 'failed');
      Haptics.error();
      toastCenter.error(this.failureMessage);
    } finally {
      if (admit()) this.saving = false;
    }
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('owner_approval_title'),
        closeIdentity: 'owner.approval.close',
        showDivider: true,
        onClose: () => this.onClose()
      })

      if (this.loading && !this.config) {
        Column() {
          LoadingProgress().width(32).height(32).color(Colors.link)
        }
        .width('100%')
        .layoutWeight(1)
        .justifyContent(FlexAlign.Center)
        .alignItems(HorizontalAlign.Center)
      } else if (!this.supported) {
        Column({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.checkmark_shield')).fontSize('26vp').fontColor([Colors.secondary])
          Text(tr('owner_approval_unsupported_title'))
            .fontSize(Tokens.typeHeading)
            .fontWeight(600)
            .fontColor(Colors.ink)
            .textAlign(TextAlign.Center)
          Text(tr('owner_approval_unsupported_message'))
            .fontSize(Tokens.typeSecondary)
            .fontColor(Colors.secondary)
            .textAlign(TextAlign.Center)
            .constraintSize({ maxWidth: 320 })
        }
        .width('100%')
        .layoutWeight(1)
        .padding(Tokens.spaceXl)
        .justifyContent(FlexAlign.Center)
        .alignItems(HorizontalAlign.Center)
        .id('owner.approval.unsupported')
      } else if (this.config) {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            Column() {
              Row({ space: Tokens.spaceM }) {
                Text(tr('owner_approval_reply_toggle'))
                  .fontSize(Tokens.typeBody)
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
                Toggle({ type: ToggleType.Switch, isOn: this.config.owner_reply_approval })
                  .selectedColor(Colors.action)
                  .enabled(!this.saving)
                  .onChange((val: boolean) => { void this.saveSwitch('reply', val); })
                  .id('owner.approval.reply_toggle')
              }
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlTouch })
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceS })

              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })

              Row({ space: Tokens.spaceM }) {
                Text(tr('owner_approval_persistent_toggle'))
                  .fontSize(Tokens.typeBody)
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
                Toggle({ type: ToggleType.Switch, isOn: this.config.persistent_owner_action_cards })
                  .selectedColor(Colors.action)
                  .enabled(!this.saving)
                  .onChange((val: boolean) => { void this.saveSwitch('persistent', val); })
                  .id('owner.approval.persistent_toggle')
              }
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlTouch })
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceS })
            }
            .width('100%')
            .backgroundColor(Colors.sheetCard)
            .borderRadius(PhoneStyle.cardRadius)
            .border({
              width: PhoneStyle.surfaceEdgeWidth(0.5),
              color: PhoneStyle.cardBorder(this.env.dark),
              radius: PhoneStyle.cardRadius
            })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
            .clip(true)

            Text(tr('owner_approval_toggle_footer'))
              .fontSize(Tokens.typeCaption)
              .fontColor(Colors.secondary)
              .width('100%')
              .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })

            Column({ space: Tokens.spaceXs }) {
              Row() {
                PersonaSectionLabel({ text: tr('owner_approval_phrases_header') }).layoutWeight(1)
                PersonaStatusPill({
                  tone: this.phrasesValidationError() ? 'danger' : 'neutral',
                  label: String(this.parsedPhrases.length) + ' / ' + String(OWNER_APPROVAL_MAX_PHRASES)
                })
              }
              .width('100%')
              .alignItems(VerticalAlign.Center)

              TextArea({
                text: this.phraseText,
                placeholder: tr('owner_approval_phrases_placeholder')
              })
                .width('100%')
                .constraintSize({ minHeight: 120 })
                .fontSize(Tokens.typeBody)
                .fontColor(Colors.ink)
                .backgroundColor(Colors.sheetCard)
                .borderRadius(PhoneStyle.cardRadius)
                .padding(Tokens.spaceM)
                .enabled(!this.saving)
                .onChange((val: string) => { this.phraseText = val; })
                .id('owner.approval.phrases')

              Text(tr('owner_approval_phrases_footer'))
                .fontSize(Tokens.typeCaption)
                .fontColor(Colors.secondary)
                .width('100%')
                .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
            }
            .width('100%')

            if (this.phrasesValidationError() || this.failureMessage) {
              Text(this.phrasesValidationError() || this.failureMessage)
                .fontSize(Tokens.typeCaption)
                .fontColor(Colors.danger)
                .width('100%')
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.dangerWash)
                .borderRadius(PhoneStyle.cardRadius)
                .id('owner.approval.error')
            }

            Button(tr('owner_approval_save_phrases'), { type: ButtonType.Capsule })
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .fontSize(Tokens.typeBody)
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.onAction)
              .backgroundColor(!this.saving && this.isPhrasesChanged() && !this.phrasesValidationError() ? Colors.action : Colors.control)
              .enabled(!this.saving && this.isPhrasesChanged() && !this.phrasesValidationError())
              .onClick(() => { void this.savePhrases(); })
              .id('owner.approval.save')
          }
          .width('100%')
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceXl })
        }
        .width('100%')
        .layoutWeight(1)
        .align(Alignment.TopStart)
      } else {
        Column({ space: Tokens.spaceS }) {
          Text(this.failureMessage || tr('failed'))
            .fontSize(Tokens.typeSecondary)
            .fontColor(Colors.danger)
          Button(tr('retry'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: 96, minHeight: Tokens.controlBar })
            .fontColor(Colors.link)
            .backgroundColor(Colors.needsWash)
            .onClick(() => { void this.loadSettings(); })
            .id('owner.approval.retry')
        }
        .width('100%')
        .layoutWeight(1)
        .justifyContent(FlexAlign.Center)
        .alignItems(HorizontalAlign.Center)
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('owner.approval.sheet')
  }
}
