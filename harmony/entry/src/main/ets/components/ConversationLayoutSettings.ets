import { composerModelEditor, conversationPlacementReset, conversationPlacementRows } from '../core/ConversationPlacements';
import type { ComposerModelChoice, ComposerModelEditor, ConversationHeaderAction, ConversationPlacementSection } from '../core/ConversationPlacements';
import { savedPromptPlacementReset, savedPromptPlacementRows } from '../core/SavedPromptPlacements';
import { secondaryPlacementReset, secondaryPlacementRows, secondaryPlacementSections, secondarySectionLabel } from '../core/SecondaryPlacements';
import type { SecondaryPlacementGroup, SecondaryPlacementSection } from '../core/SecondaryPlacements';
import { placementEditorWritable, placementMovePatch } from '../core/UIPlacementProjection';
import type { UIPlacementChoice, UIPlacementFormFactor, UIPlacementRow } from '../core/UIPlacementProjection';
import type { UIPlacementEditorStatus } from '../core/UIPlacementReads';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { savedPromptsFor, SavedPromptsStore } from '../models/SavedPromptsStore';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { SidebarLayoutSettings } from './SidebarLayoutSettings';
import { LayoutMoveButtons } from './LayoutMoveButtons';

type LayoutSection = ConversationPlacementSection | SecondaryPlacementSection | 'prompts';
const secondaryGroups: SecondaryPlacementGroup[] = ['inbox', 'tasks', 'agents', 'terminal', 'files'];
const groupLabels: Record<SecondaryPlacementGroup, string> = {
  inbox: 'inbox', tasks: 'conversation_layout_tasks', agents: 'agents', terminal: 'terminal', files: 'files',
};

@ComponentV2
export struct ConversationLayoutSettings {
  @Require @Param model: ClientModel;
  @Require @Param formFactor: UIPlacementFormFactor;
  @Require @Param active: boolean;
  @Local private environment: NativeEnvironment = nativeEnvironment;
  @Local private expandedGroup: SecondaryPlacementGroup | undefined = undefined;
  private get promptStore(): SavedPromptsStore { return savedPromptsFor(this.model); }

  private rows(section: LayoutSection): UIPlacementRow[] {
    if (section === 'prompts') return this.promptRows;
    const read = this.model.publicPlacementRead, status = this.model.publicPlacementEditorStatus;
    if (section === 'header' || section === 'messages' || section === 'composer') {
      return conversationPlacementRows(read, this.formFactor, status, section);
    }
    return secondaryPlacementRows(read, this.formFactor, status, section);
  }

  @Computed get promptRows(): UIPlacementRow[] {
    return savedPromptPlacementRows(this.model.activePrivatePlacements(), this.formFactor,
      this.model.privatePlacementEditorStatus, this.promptStore.promptsFor(this.model));
  }

  aboutToAppear(): void { this.loadPrompts(); }

  @Monitor('active', 'model', 'model.profile', 'model.connected')
  loadPrompts(): void {
    if (this.active) this.promptStore.configure(this.model);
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

  private positionLabel(choice: UIPlacementChoice, section: LayoutSection): string {
    switch (choice) {
      case 'pinned':
        if (section === 'prompts') return tr('conversation_layout_above_draft');
        if (section === 'messages') return tr('conversation_layout_below_message');
        if (section === 'header') return tr('conversation_layout_in_title');
        return tr(section === 'composer' ? 'conversation_layout_in_composer' : 'conversation_layout_shown');
      case 'more':
        if (section === 'prompts') return tr('conversation_layout_in_quick_commands');
        if (section === 'messages') return tr('conversation_layout_in_message_menu');
        return tr(section === 'composer' ? 'conversation_layout_in_tool_menu' : 'conversation_layout_in_more');
      case 'hidden': return tr('conversation_layout_hidden');
      case 'restore': return tr('conversation_layout_restore');
    }
  }

  private editorKey(): string {
    return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.formFactor]);
  }

  @Computed get modelStyle(): ComposerModelEditor | undefined {
    return composerModelEditor(this.model.publicPlacementRead, this.formFactor);
  }

  private modelStyleLabel(choice: ComposerModelChoice): string {
    switch (choice) {
      case 'full': return tr('conversation_layout_model_full');
      case 'compact': return tr('conversation_layout_model_compact');
      case 'restore': return tr('conversation_layout_restore');
    }
  }

  private editModelStyle(editor: ComposerModelEditor, index: number, key: string): void {
    const choice = editor.choices[index];
    if (!this.active || key !== this.editorKey() || !placementEditorWritable(this.model.publicPlacementEditorStatus) ||
      !choice || choice === editor.variant || this.modelStyle?.variant !== editor.variant) return;
    void this.model.editComposerModelVariant(this.formFactor, choice);
  }

  private edit(row: UIPlacementRow, index: number, key: string, section: LayoutSection): void {
    const choice = this.choices(row)[index];
    if (!this.active || key !== this.editorKey() || !choice || choice === row.visibility) return;
    const current = this.rows(section).find((entry: UIPlacementRow) => entry.id === row.id);
    if (current?.canEdit && current.visibility === row.visibility && (choice !== 'restore' || current.canRestore)) {
      if (section === 'prompts') void this.model.editSavedPromptPlacement(this.formFactor, row.id, choice);
      else if (section === 'header') void this.model.editConversationHeader(this.formFactor, row.id as ConversationHeaderAction, choice);
      else if (section === 'messages' || section === 'composer') void this.model.editConversationActions(this.formFactor, section, row.id, choice);
      else void this.model.editSecondaryPlacement(this.formFactor, section, row.id, choice);
    }
  }

  private move(row: UIPlacementRow, delta: -1 | 1, key: string, section: LayoutSection): void {
    if (!this.active || key !== this.editorKey()) return;
    const read = section === 'prompts' ? this.model.activePrivatePlacements() : this.model.publicPlacementRead;
    const current = this.rows(section).find((entry: UIPlacementRow) => entry.id === row.id);
    if (!read || !current || current.visibility !== row.visibility ||
      current.moveUp !== row.moveUp || current.moveDown !== row.moveDown) return;
    const patch = placementMovePatch(read, this.formFactor, current, delta);
    if (patch) void this.model.movePlacement(patch);
  }

  private canReset(section: ConversationPlacementSection | 'prompts'): boolean {
    if (!this.active) return false;
    const rows = this.rows(section);
    if (!rows.some((row: UIPlacementRow) => row.canEdit)) return false;
    if (section === 'prompts') {
      const read = this.model.activePrivatePlacements();
      return read !== undefined && savedPromptPlacementReset(read, this.formFactor, rows.map((row: UIPlacementRow) => row.id)) !== undefined;
    }
    const read = this.model.publicPlacementRead;
    return read !== undefined && conversationPlacementReset(read, this.formFactor, section) !== undefined;
  }

  private reset(section: ConversationPlacementSection | 'prompts', key: string): void {
    if (key !== this.editorKey() || !this.canReset(section)) return;
    if (section === 'prompts') {
      void this.model.resetSavedPromptPlacements(this.formFactor, this.promptRows.map((row: UIPlacementRow) => row.id));
    } else {
      void this.model.resetConversationPlacements(this.formFactor, section);
    }
  }

  private groupEditable(group: SecondaryPlacementGroup): boolean {
    return secondaryPlacementSections(group).some((section: SecondaryPlacementSection) =>
      this.rows(section).some((row: UIPlacementRow) => row.canEdit));
  }

  private canResetGroup(group: SecondaryPlacementGroup): boolean {
    const read = this.model.publicPlacementRead;
    return this.active && read !== undefined && this.groupEditable(group) && secondaryPlacementReset(read, this.formFactor, group) !== undefined;
  }

  @Builder detail(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary)
      .width('100%')
  }

  @Builder rowTitle(label: string) {
    Text(label)
      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('cardTitle'))
      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
      .fontColor(Colors.ink)
      .constraintSize({ maxWidth: '100%' })
      .padding({ right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
  }

  @Builder modelStyleRow(editor: ComposerModelEditor, key: string) {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      this.rowTitle(tr('conversation_layout_model_style'))
      Select(editor.choices.map((choice: ComposerModelChoice): SelectOption => ({ value: this.modelStyleLabel(choice) })))
        .attributeModifier(SelectStyles.inline)
        .selected(editor.choices.indexOf(editor.variant))
        .value(this.modelStyleLabel(editor.variant))
        .enabled(this.active && placementEditorWritable(this.model.publicPlacementEditorStatus))
        .accessibilityText(tr('conversation_layout_model_style') + ' · ' + this.modelStyleLabel(editor.variant))
        .onSelect((index: number) => this.editModelStyle(editor, index, key))
        .id('settings.conversation-layout.model-style')
    }.width('100%').padding(Tokens.inset)
  }

  @Builder positionRow(row: UIPlacementRow, label: string, key: string, section: LayoutSection) {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.SpaceBetween, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      this.rowTitle(label)
      Select(this.choices(row).map((choice: UIPlacementChoice): SelectOption => ({ value: this.positionLabel(choice, section) })))
        .attributeModifier(SelectStyles.inline)
        .selected(this.choices(row).indexOf(row.visibility))
        .value(this.positionLabel(row.visibility, section))
        .enabled(this.active && row.canEdit)
        .accessibilityText(label + ' · ' + this.positionLabel(row.visibility, section))
        .accessibilityDescription(tr('conversation_layout_position_hint'))
        .onSelect((index: number) => this.edit(row, index, key, section))
        .id('settings.conversation-layout.' + row.id)
      if (row.moveUp || row.moveDown) {
        LayoutMoveButtons({ label: label + ' · ' + this.positionLabel(row.visibility, section),
          identity: 'settings.conversation-layout.' + row.id,
          canMoveUp: this.active && row.canEdit && !!row.moveUp, canMoveDown: this.active && row.canEdit && !!row.moveDown,
          onMove: (delta: -1 | 1) => this.move(row, delta, key, section) })
      }
    }.width('100%').padding(Tokens.inset)
  }

  @Builder placementRows(section: LayoutSection) {
    Column() {
      ForEach(this.rows(section), (row: UIPlacementRow, index: number) => {
        if (index > 0) Divider().strokeWidth(Tokens.divider).color(Colors.divider)
        this.positionRow(row, section === 'prompts' ? row.label : tr(row.label), this.editorKey(), section)
      }, (row: UIPlacementRow, index: number) => this.editorKey() + ':' + row.id + ':' +
        (section === 'prompts' ? row.label : tr(row.label)) + ':' + this.positionLabel(row.visibility, section) +
        ':' + String(row.canEdit) + ':' + String(row.canRestore) + ':' + String(index === 0) + ':' +
        JSON.stringify([row.moveUp, row.moveDown]))
      if (section === 'composer' && this.modelStyle) {
        Divider().strokeWidth(Tokens.divider).color(Colors.divider)
        this.modelStyleRow(this.modelStyle, this.editorKey())
      }
    }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
  }

  @Builder sectionHeading(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('cardTitle'))
      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
      .fontColor(Colors.ink)
      .accessibilityGroup(true)
  }

  @Builder restoreSection(section: ConversationPlacementSection | 'prompts', title: string, key: string) {
    Button(tr('conversation_layout_restore_section'))
      .attributeModifier(ButtonStyles.quiet)
      .enabled(this.canReset(section))
      .accessibilityText(tr(title) + ' · ' + tr('conversation_layout_restore_section'))
      .onClick(() => this.reset(section, key))
      .id('settings.conversation-layout.restore.' + section)
  }

  @Builder secondaryGroup(group: SecondaryPlacementGroup, key: string) {
    Column({ space: Tokens.gap }) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.gap }) {
          this.sectionHeading(groupLabels[group])
          Blank().layoutWeight(1)
          SymbolGlyph(this.expandedGroup === group ? Symbols.up : Symbols.down)
            .fontSize(Tokens.symbolFont).fontColor([Colors.secondary]).accessibilityLevel('no')
        }.width('100%').padding(Tokens.inset)
      }
      .attributeModifier(ButtonStyles.secondary)
      .width('100%').constraintSize({ minHeight: Tokens.touch })
      .accessibilityText(tr(groupLabels[group]))
      .accessibilityDescription(tr(this.expandedGroup === group ? 'agent_collapse' : 'agent_expand'))
      .onClick(() => { this.expandedGroup = this.expandedGroup === group ? undefined : group; })
      .id('settings.conversation-layout.group.' + group)
      if (this.expandedGroup === group) {
        ForEach(secondaryPlacementSections(group), (section: SecondaryPlacementSection) => {
          this.sectionHeading(secondarySectionLabel(section))
          this.placementRows(section)
        }, (section: SecondaryPlacementSection) => section)
        if (this.model.publicPlacementEditorStatus === 'ready' && !this.groupEditable(group)) this.detail('conversation_layout_legacy')
        Button(tr('conversation_layout_restore_group'))
          .attributeModifier(ButtonStyles.quiet)
          .enabled(this.canResetGroup(group))
          .accessibilityText(tr(groupLabels[group]) + ' · ' + tr('conversation_layout_restore_group'))
          .onClick(() => {
            if (this.editorKey() === key && this.canResetGroup(group)) void this.model.resetSecondaryPlacements(this.formFactor, group);
          })
          .id('settings.conversation-layout.restore-group.' + group)
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder publicSection(section: ConversationPlacementSection, title: string) {
    Column({ space: Tokens.gap }) {
      this.sectionHeading(title)
      this.placementRows(section)
      if (section === 'header') this.detail('conversation_layout_title_overflow')
      if (this.model.publicPlacementEditorStatus === 'ready' &&
        this.rows(section).every((row: UIPlacementRow) => !row.canEdit)) this.detail('conversation_layout_legacy')
      this.restoreSection(section, title, this.editorKey())
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder promptSection() {
    this.sectionHeading('conversation_layout_prompt_shortcuts')
    this.detail('conversation_layout_prompt_scope')
    if (this.promptRows.length > 0) {
      this.placementRows('prompts')
      this.restoreSection('prompts', 'conversation_layout_prompt_shortcuts', this.editorKey())
    } else if (this.promptStore.state === 'ready') {
      this.detail('conversation_layout_no_prompts')
    }
    if (this.noticeKey(this.model.privatePlacementEditorStatus)) {
      this.detail(this.noticeKey(this.model.privatePlacementEditorStatus))
    }
    if (this.promptStore.state === 'failed') {
      Text(this.promptStore.error)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
    }
    if (this.model.privatePlacementEditorStatus === 'unavailable' || this.promptStore.state === 'failed') {
      Button(tr('retry')).attributeModifier(ButtonStyles.quiet).enabled(this.active)
        .onClick(() => {
          if (!this.active) return;
          if (this.model.privatePlacementEditorStatus === 'unavailable') void this.model.retryPrivatePlacements();
          if (this.promptStore.state === 'failed') void this.promptStore.refresh(this.model);
        }).id('settings.conversation-layout.prompts.retry')
    }
  }

  build() {
    Scroll() {
      Column({ space: Tokens.inset }) {
        this.sectionHeading('conversation_layout_sidebar')
        SidebarLayoutSettings({ model: this.model, active: this.active, collapsible: true })
        this.sectionHeading('conversation_layout_chat')
        this.detail(this.formFactor === 'compact' ? 'conversation_layout_scope_compact' : 'conversation_layout_scope_regular')
        if (this.noticeKey(this.model.publicPlacementEditorStatus)) this.detail(this.noticeKey(this.model.publicPlacementEditorStatus))
        if (this.model.publicPlacementEditorStatus === 'unavailable') {
          Button(tr('retry'))
            .attributeModifier(ButtonStyles.quiet)
            .enabled(this.active)
            .onClick(() => { if (this.active) void this.model.retryPublicPlacements(); })
            .id('settings.conversation-layout.retry')
        }
        this.publicSection('header', 'conversation_layout_header')
        this.publicSection('messages', 'conversation_layout_messages')
        this.publicSection('composer', 'conversation_layout_composer')
        this.promptSection()
        this.sectionHeading('conversation_layout_other')
        ForEach(secondaryGroups, (group: SecondaryPlacementGroup) => {
          this.secondaryGroup(group, this.editorKey())
        }, (group: SecondaryPlacementGroup) => this.editorKey() + ':' + group)
      }.width('100%').padding(Tokens.page).alignItems(HorizontalAlign.Start)
    }.width('100%').height('100%').align(Alignment.TopStart)
      .backgroundColor(Colors.sheetBackground)
      .id('settings.conversation-layout')
  }
}
