import { conversationHeaderRows } from '../core/ConversationPlacements';
import type { ConversationHeaderAction } from '../core/ConversationPlacements';
import type { UIPlacementChoice, UIPlacementFormFactor, UIPlacementRow } from '../core/UIPlacementProjection';
import type { UIPlacementEditorStatus } from '../core/UIPlacementReads';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct ConversationLayoutSettings {
  @Require @Param model: ClientModel;
  @Require @Param formFactor: UIPlacementFormFactor;
  @Require @Param active: boolean;
  @Local private environment: NativeEnvironment = nativeEnvironment;

  @Computed get headerRows(): UIPlacementRow[] {
    return conversationHeaderRows(this.model.publicPlacementRead, this.formFactor, this.model.publicPlacementEditorStatus);
  }

  @Computed get headerStatus(): UIPlacementEditorStatus {
    const status = this.model.publicPlacementEditorStatus;
    return status === 'ready' && this.headerRows.every((row: UIPlacementRow) => !row.canEdit) ? 'legacy' : status;
  }

  private noticeKey(status: UIPlacementEditorStatus): string {
    switch (status) {
      case 'loading': return 'conversation_layout_checking';
      case 'saving': return 'saving';
      case 'legacy': return 'conversation_layout_legacy';
      case 'offline':
      case 'unavailable': return 'conversation_layout_offline';
      case 'conflict': return 'conversation_layout_conflict';
      case 'failed': return 'conversation_layout_unconfirmed';
      case 'ready': return '';
    }
  }

  private choices(row: UIPlacementRow): UIPlacementChoice[] {
    return row.canRestore ? ['pinned', 'more', 'hidden', 'restore'] : ['pinned', 'more', 'hidden'];
  }

  private positionLabel(choice: UIPlacementChoice): string {
    switch (choice) {
      case 'pinned': return tr('conversation_layout_in_title');
      case 'more': return tr('conversation_layout_in_more');
      case 'hidden': return tr('conversation_layout_hidden');
      case 'restore': return tr('conversation_layout_restore');
    }
  }

  private editorKey(privateRevision: string = ''): string {
    return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.formFactor,
      this.model.publicPlacementRead?.layout.revision, privateRevision]);
  }

  private edit(row: UIPlacementRow, index: number, key: string): void {
    const choice = this.choices(row)[index];
    if (!this.active || key !== this.editorKey() || !choice || choice === row.visibility) return;
    const current = this.headerRows.find((entry: UIPlacementRow) => entry.id === row.id);
    if (current?.canEdit && (choice !== 'restore' || current.canRestore)) {
      void this.model.editConversationHeader(this.formFactor, row.id as ConversationHeaderAction, choice);
    }
  }

  @Builder detail(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary)
      .width('100%')
  }

  @Builder positionRow(row: UIPlacementRow, label: string, key: string) {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center }) {
      Text(label)
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontColor(Colors.ink)
        .constraintSize({ maxWidth: '100%' })
        .padding({ right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
      Select(this.choices(row).map((choice: UIPlacementChoice): SelectOption => ({ value: this.positionLabel(choice) })))
        .attributeModifier(SelectStyles.inline)
        .selected(this.choices(row).indexOf(row.visibility))
        .value(this.positionLabel(row.visibility))
        .enabled(this.active && row.canEdit)
        .accessibilityText(label + ' · ' + this.positionLabel(row.visibility))
        .onSelect((index: number) => this.edit(row, index, key))
        .id('settings.conversation-layout.' + row.id)
    }.width('100%').padding(Tokens.inset)
  }

  build() {
    Scroll() {
      Column({ space: Tokens.inset }) {
        this.detail(this.formFactor === 'compact' ? 'conversation_layout_scope_compact' : 'conversation_layout_scope_regular')
        Column() {
          ForEach(this.headerRows, (row: UIPlacementRow, index: number) => {
            if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
            this.positionRow(row, tr(row.label), this.editorKey())
          }, (row: UIPlacementRow) => JSON.stringify([this.editorKey(), row.id, row.visibility, row.canEdit, row.canRestore]))
        }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
        if (this.noticeKey(this.headerStatus)) this.detail(this.noticeKey(this.headerStatus))
        if (this.headerStatus === 'unavailable') {
          Button(tr('retry'))
            .attributeModifier(ButtonStyles.quiet)
            .enabled(this.active)
            .onClick(() => { if (this.active) void this.model.retryPublicPlacements(); })
            .id('settings.conversation-layout.retry')
        }
      }.width('100%').padding(Tokens.page).alignItems(HorizontalAlign.Start)
    }.width('100%').height('100%').align(Alignment.TopStart)
      .backgroundColor(Colors.sheetBackground)
      .id('settings.conversation-layout')
  }
}
