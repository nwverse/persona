import { CapsuleSegmentButtonV2, LengthMetrics, SegmentButtonV2Items, SymbolGlyphModifier } from '@kit.ArkUI';
import { conversationGroupOf, sidebarGroups, groupTagChoices, GROUPS_MAX } from '../core/ConversationGroups';
import type { ConversationGroup, GroupColor, GroupTagChoice, SidebarGroup } from '../core/ConversationGroups';
import { Colors } from '../design/Colors';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { ChatActionTarget, ConversationGroupActions, GroupEditorTarget, GroupOwner } from '../models/AllChatActions';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { ResourceRow, Wire } from '../models/Wire';
import { toastCenter } from '../models/ToastCenter';
import { allAssistantChatGroups, assistantSidebarChats, assistantChatSource, assistantChatState, SidebarChats, ScheduledChatOrigins } from '../models/AssistantRecentChats';
import { ClientModel } from '../models/ClientModel';
import { moveRecentConversation, PhoneRecentChatMenu, recentSessionIds, resetRecentConversationOrder, stepRecentConversation } from './PhoneRecentChatMenu';

export function sidebarGroupColor(color: GroupColor): ResourceColor {
  switch (color) {
    case 'gray': return Colors.secondary;
    case 'blue': return Colors.chartBlue;
    case 'green': return Colors.positive;
    case 'amber': return Colors.v35OchreFormula;
    case 'orange': return Colors.workingMark;
    case 'pink': return Colors.healthRose;
    case 'purple': return Colors.v35Iris;
    case 'teal': return Colors.teal;
  }
}

async function showGroupResult(actions: ConversationGroupActions, owner: GroupOwner, request: Promise<string>): Promise<void> {
  const error = await request;
  if (error && actions.current(owner)) toastCenter.error(tr(error));
}

@ComponentV2
struct ConversationGroupRowMenu {
  @Require @Param actions: ConversationGroupActions;
  @Require @Param owner: GroupOwner;
  @Require @Param target: ChatActionTarget;
  @Require @Param bindings: BoundRow<ResourceRow>[];

  private currentGroup(): string {
    const row = this.actions.chatRow(this.owner, this.target);
    return row ? conversationGroupOf(this.actions.tags(row), this.actions.groups) : '';
  }

  private move(tag: string): void {
    void showGroupResult(this.actions, this.owner, this.actions.move(this.owner, this.target, tag));
  }

  private openNew(): void {
    if (this.actions.editable(this.owner) && this.actions.chatRow(this.owner, this.target) && !this.actions.busy)
      this.actions.editor = new GroupEditorTarget(this.owner, '', this.target);
  }

  private step(delta: -1 | 1): void {
    const row = this.actions.chatRow(this.owner, this.target);
    if (row) void stepRecentConversation(this.owner.client, this.bindings, row, delta);
  }

  @Builder newGroupItem() {
    MenuItem({ content: tr('conversation_groups_new_group') })
      .enabled(!this.actions.busy && this.actions.groups.length < GROUPS_MAX).onClick(() => this.openNew())
  }

  @Builder destinations() {
    Menu() {
      Repeat<ConversationGroup>(this.actions.groups).each((entry: RepeatItem<ConversationGroup>) => {
        MenuItem({ content: entry.item.tag,
          symbolStartIcon: new SymbolGlyphModifier($r('sys.symbol.circle_fill')).fontColor([sidebarGroupColor(entry.item.color)]) })
          .selectIcon(true).selected(this.currentGroup() === entry.item.tag).accessibilitySelected(this.currentGroup() === entry.item.tag)
          .onClick(() => this.move(entry.item.tag))
      }).key((group: ConversationGroup) => group.tag)
      this.newGroupItem()
    }
  }

  build() {
    Menu() {
      this.newGroupItem()
      if (this.actions.groups.length) MenuItem({ content: tr('conversation_groups_move_to_group'), builder: () => { this.destinations(); } })
        .enabled(!this.actions.busy)
      if (this.currentGroup()) MenuItem({ content: tr('conversation_groups_remove_from_group') })
        .enabled(!this.actions.busy).onClick(() => this.move(''))
      if (this.bindings.length > 1 || this.owner.client.conversationOrder.length) {
        MenuItem({ content: tr('conversation_order_move_up') }).enabled(recentSessionIds(this.bindings).indexOf(this.target.session) > 0)
          .onClick(() => this.step(-1)).id('conversation.group.order.move_up')
        MenuItem({ content: tr('conversation_order_move_down') }).enabled(recentSessionIds(this.bindings).indexOf(this.target.session) >= 0 &&
          recentSessionIds(this.bindings).indexOf(this.target.session) < this.bindings.length - 1)
          .onClick(() => this.step(1)).id('conversation.group.order.move_down')
      }
      if (this.owner.client.conversationOrder.length) MenuItem({ content: tr('conversation_order_reset') })
        .onClick(() => { if (this.actions.current(this.owner)) void resetRecentConversationOrder(this.owner.client); }).id('conversation.group.order.reset_order')
    }
  }
}

/** Group the entire ordered roster before applying the five-row Recent window. */
@ObservedV2
export class SidebarGroupList {
  @Trace sections: SidebarGroup<BoundRow<ResourceRow>>[] = [];
  @Trace choices: GroupTagChoice[] = [];
  private bindings: BoundRow<ResourceRow>[] = [];
  private owner?: ClientModel;
  private scope: string = '';

  private isContinuation(row: ResourceRow): boolean {
    const data = row.readData();
    if (Wire.text(data, 'continued_from')) return true;
    // Older servers identify continuations by their generated titles.
    return /^(接上旧主对话|旧主对话(?:\s*·|$))/.test(row.title.trim()); // i18n-ignore
  }

  project(model: ClientModel, rows: ResourceRow[], history: ScheduledChatOrigins, actions: ConversationGroupActions, filter: number): SidebarChats {
    const config = Wire.parse(model.sidebarConfig);
    const pinned = new Set(Wire.strings(config, 'leaders'));
    const background = Wire.text(config, 'background_supervisor');
    const filtered = filter < 0 ? rows : rows.filter(row => {
      const id = row.session || row.id;
      if (pinned.has(id) && id !== background) return true;
      const source = id === background ? 'task' : assistantChatSource(row, history);
      if (source === 'task') return filter === 2;
      if (this.isContinuation(row)) return filter === 1;
      return filter === 0 && !source;
    });
    if (filter === 2) config['recent_task_chats'] = true;
    const scope = model.scope() + '/' + model.connectionGeneration();
    const tagsOf = (binding: BoundRow<ResourceRow>): string[] => actions.tags(binding.value);
    const grouped = new Set<ResourceRow>();
    if (actions.groups.length || actions.editor) {
      const all = allAssistantChatGroups(rows, model.mainId, model.mainMachineId, model.profile.id, model.profile.manager,
        model.features.includes('conversation_origin'), history, model.conversationOrder)[0].rows.filter(row =>
          !pinned.has(row.session || row.id) && (row.session || row.id) !== background);
      this.bindings = reconcileBoundRows(this.bindings, all, row => row.key(), this.owner, model, this.scope, scope);
      const visible = new Set(filtered);
      this.sections = sidebarGroups(this.bindings.filter(binding => visible.has(binding.value) &&
        (Wire.bool(config, 'recent_task_chats') || assistantChatSource(binding.value, history) !== 'task')), actions.groups, tagsOf);
      for (const section of this.sections) for (const binding of section.rows) grouped.add(binding.value);
      const chat = actions.editor?.chat;
      this.choices = actions.editor && !actions.editor.tag ? groupTagChoices(this.bindings, actions.groups, tagsOf,
        binding => !!chat && chat.machine === binding.value.machine && chat.session === (binding.value.session || binding.value.id)) : [];
    } else {
      this.bindings = [];
      this.sections = [];
      this.choices = [];
    }
    this.owner = model;
    this.scope = scope;
    return assistantSidebarChats(filtered.filter(row => !grouped.has(row)), model.mainId, model.mainMachineId, config,
      history, model.profile.id, model.profile.manager, model.conversationOrder);
  }
}

@ComponentV2
export struct SidebarConversationGroups {
  @Require @Param actions: ConversationGroupActions;
  @Require @Param model: ClientModel;
  @Require @Param sections: SidebarGroup<BoundRow<ResourceRow>>[];
  @Require @Param recent: BoundRow<ResourceRow>[];
  @Param directions: BoundRow<ResourceRow>[] = [];
  @Param drawer: boolean = false;
  @Param expanded: boolean = true;
  @Param search: string = '';
  @Param selectedKey: string = '';
  @Param derived: boolean = false;
  @Param filter: number = 0;
  @Event onSelectFilter: (index: number) => void = () => {};
  @Event onToggle: () => void = () => {};
  @Event onOpen: (row: ResourceRow) => void = () => {};
  @Event onVisible: (row: ResourceRow, ratio: number) => void = () => {};
  @Require @Param label: (row: ResourceRow) => string;
  @Require @Param recentChatMenuAvailable: (row: BoundRow<ResourceRow>) => boolean;
  @BuilderParam tile: (binding: BoundRow<ResourceRow>) => void;
  @Local private folded: string[] = [];
  @Local private snap: number = 0;
  @Monitor('actions.owner') resetFolds(): void { this.folded = []; }

  private toggle(tag: string): void {
    this.folded = this.folded.includes(tag) ? this.folded.filter(name => name !== tag) : this.folded.concat([tag]);
  }

  private edit(owner: GroupOwner, group: ConversationGroup): void {
    if (this.actions.editable(owner) && !this.actions.busy && this.actions.groups.some(item => item.tag === group.tag))
      this.actions.editor = new GroupEditorTarget(owner, group.tag);
  }

  private async ungroup(owner: GroupOwner, group: ConversationGroup): Promise<void> {
    const index = this.actions.groups.findIndex(item => item.tag === group.tag);
    const error = await this.actions.ungroup(owner, group.tag);
    if (!this.actions.current(owner)) return;
    if (error) toastCenter.error(tr(error));
    else toastCenter.info(tr('conversation_groups_ungrouped_toast').replace('{name}', group.tag), tr('undo'),
      () => { void showGroupResult(this.actions, owner, this.actions.restore(owner, group, index)); });
  }

  @Builder menu(owner: GroupOwner, group: ConversationGroup, index: number) {
    Menu() {
      MenuItem({ content: tr('conversation_groups_edit_group') }).onClick(() => this.edit(owner, group))
      MenuItem({ content: tr('conversation_order_move_up') }).enabled(index > 0 && !this.actions.busy)
        .onClick(() => { void showGroupResult(this.actions, owner, this.actions.step(owner, group.tag, -1)); })
      MenuItem({ content: tr('conversation_order_move_down') }).enabled(index < this.actions.groups.length - 1 && !this.actions.busy)
        .onClick(() => { void showGroupResult(this.actions, owner, this.actions.step(owner, group.tag, 1)); })
      MenuItem({ content: tr('conversation_groups_ungroup') }).enabled(!this.actions.busy).onClick(() => { void this.ungroup(owner, group); })
    }
  }

  private foldedActivity(rows: BoundRow<ResourceRow>[]): string {
    const counts = new Map<string, number>();
    for (const row of rows) {
      const state = assistantChatState(row.value);
      counts.set(state, (counts.get(state) || 0) + 1);
    }
    const labels: string[] = [];
    for (const state of ['needs_you', 'working', 'unread']) {
      const count = counts.get(state);
      if (count) labels.push(String(count) + ' ' + tr(state === 'unread' ? 'phone_sidebar_unread' :
        state === 'working' ? 'phone_todo_section_working' : 'phone_todo_section_needs'));
    }
    return labels.join(' · ');
  }

  private heading(section: SidebarGroup<BoundRow<ResourceRow>>): string {
    return tr('conversation_groups_group_count').replace('{count}', String(section.rows.length)).replace('{name}', section.group.tag);
  }

  @Builder capsule(section: SidebarGroup<BoundRow<ResourceRow>>) {
    Stack() {
      Row().width('100%').height('100%').borderRadius(Tokens.radiusCapsule).backgroundColor(sidebarGroupColor(section.group.color)).opacity(0.18)
      Row({ space: Tokens.fine }) {
        SymbolGlyph(this.folded.includes(section.group.tag) ? Symbols.expand : Symbols.down).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
        Text(section.group.tag).fontSize(Tokens.typeSize('label')).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).layoutWeight(1)
        if (this.folded.includes(section.group.tag) && this.foldedActivity(section.rows)) Text(this.foldedActivity(section.rows))
          .fontSize(Tokens.typeSize('label')).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary).maxLines(2).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
        Text(String(section.rows.length)).fontSize(Tokens.typeSize('label')).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals).fontColor(Colors.ink)
      }.padding({ left: Tokens.inset, right: Tokens.inset }).width('100%')
    }.constraintSize({ minHeight: Tokens.touch }).layoutWeight(1).accessibilityGroup(true).accessibilityRole(AccessibilityRoleType.BUTTON)
      .accessibilityText([this.heading(section), tr(this.folded.includes(section.group.tag) ? 'agent_task_collapsed' : 'agent_task_expanded'),
        this.folded.includes(section.group.tag) ? this.foldedActivity(section.rows) : ''].filter(value => !!value).join(', '))
      .onClick(() => this.toggle(section.group.tag))
  }

  @Builder headingRow(section: SidebarGroup<BoundRow<ResourceRow>>, index: number, owner: GroupOwner) {
    Row({ space: Tokens.fine }) {
      if (this.actions.editable(owner)) {
        Row() { this.capsule(section) }.layoutWeight(1)
          .bindContextMenu(this.menu(owner, section.group, index), ResponseType.LongPress)
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.edit).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
        }.width(Tokens.touch).height(Tokens.touch).padding(0).backgroundColor(Colors.surfaceTransparent)
          .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .accessibilityText(tr('conversation_groups_edit_named').replace('{name}', section.group.tag)).enabled(!this.actions.busy)
          .onClick(() => this.edit(owner, section.group))
      } else this.capsule(section)
    }.width('100%')
  }

  @Builder recentChatMenu(owner: GroupOwner | undefined, target: ChatActionTarget, row: ResourceRow, siblings: BoundRow<ResourceRow>[]) {
    if (owner && this.actions.editable(owner) && this.actions.chatRow(owner, target)) {
      ConversationGroupRowMenu({ actions: this.actions, owner, target, bindings: siblings })
    } else PhoneRecentChatMenu({ model: this.model, row, bindings: siblings })
  }

  @Builder rowTile(binding: BoundRow<ResourceRow>, color: GroupColor | undefined) {
    Row() {
      if (color) Rect().width(2).alignSelf(ItemAlign.Stretch).fill(sidebarGroupColor(color)).accessibilityLevel('no')
      this.tile(binding)
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).borderRadius(Tokens.radiusControl)
  }

  @Builder chat(binding: BoundRow<ResourceRow>, siblings: BoundRow<ResourceRow>[], prefix: string, color?: GroupColor) {
    if (!this.search || binding.value.title.toLowerCase().includes(this.search.trim().toLowerCase())) {
      ListItem() {
        if (prefix !== 'spaces.direction.' && (this.recentChatMenuAvailable(binding) ||
          this.actions.editable(this.actions.owner) && this.actions.chatRow(this.actions.owner!, new ChatActionTarget(this.model, binding.value)))) {
          Row() { this.rowTile(binding, color) }
            .bindContextMenu(this.recentChatMenu(this.actions.owner, new ChatActionTarget(this.model, binding.value), binding.value, siblings), ResponseType.LongPress)
        } else this.rowTile(binding, color)
      }.borderRadius(Tokens.radiusControl)
        .backgroundColor(!this.drawer && this.selectedKey === this.model.target(binding.value) ? Colors.control : Colors.surfaceTransparent)
        .selectable(!this.drawer).selected(!this.drawer && this.selectedKey === this.model.target(binding.value))
        .accessibilityGroup(true).accessibilityText(this.label(binding.value)).onClick(() => this.onOpen(binding.value))
        .onVisibleAreaChange([0, 1], (visible: boolean, ratio: number) => { if (!this.drawer) this.onVisible(binding.value, visible ? ratio : 0); })
        .onDisAppear(() => { if (!this.drawer) this.onVisible(binding.value, -1); }).id(prefix + binding.value.id)
    }
  }

  private async moveRecent(from: number, to: number): Promise<void> {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    if (!await moveRecentConversation(owner, this.recent, from, to) && owner.owns(generation, scope)) this.snap++;
  }

  @Builder retry(owner: GroupOwner) {
    ListItem() {
      Button(tr('conversation_groups_retry')).fontSize(Tokens.typeSize('label')).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
        .constraintSize({ minHeight: Tokens.touch }).accessibilityText(tr('conversation_groups_retry')).onClick(() => { void this.actions.refresh(owner); })
    }
  }

  build() {
    ListItemGroup() {
      if (this.derived) ListItem() { SidebarConversationFilter({ selected: this.filter, onSelect: this.onSelectFilter }) }
      if (this.drawer && this.directions.length) ListItem() {
        Text(tr('phone_sidebar_directions')).fontSize(Tokens.typeSize('sectionHeader')).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontColor(Colors.secondary).fontWeight(FontWeight.Medium).padding(Tokens.inset).id('spaces.directions')
      }
      if (this.drawer) ForEach(this.directions, (row: BoundRow<ResourceRow>) => { this.chat(row, this.directions, 'spaces.direction.') }, (row: BoundRow<ResourceRow>) => row.key)
      if (this.actions.loadFailed && this.actions.owner) this.retry(this.actions.owner)
      Repeat<SidebarGroup<BoundRow<ResourceRow>>>(this.sections).each((entry: RepeatItem<SidebarGroup<BoundRow<ResourceRow>>>) => {
        ListItem() { if (this.actions.owner) this.headingRow(entry.item, entry.index, this.actions.owner) }
        if (!this.folded.includes(entry.item.group.tag)) {
          if (!entry.item.rows.length) ListItem() {
            Text(tr('conversation_groups_empty')).fontSize(Tokens.typeSize('secondary')).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).padding(Tokens.inset)
          }
          Repeat<BoundRow<ResourceRow>>(entry.item.rows).each((item: RepeatItem<BoundRow<ResourceRow>>) => {
            this.chat(item.item, entry.item.rows, 'spaces.group.chat.', entry.item.group.color)
          }).key((row: BoundRow<ResourceRow>) => row.key)
        }
      }).key((section: SidebarGroup<BoundRow<ResourceRow>>) => section.group.tag)
      if (this.drawer && this.recent.length) ListItem() {
        Row() {
          Text(tr('phone_drawer_recent')).fontSize(Tokens.typeSize('sectionHeader')).minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.secondary).layoutWeight(1)
          SymbolGlyph(this.expanded ? Symbols.down : Symbols.expand).fontSize(Tokens.symbolFont).fontColor([Colors.secondary])
        }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.inset, right: Tokens.inset })
          .accessibilityText(tr('phone_drawer_recent')).onClick(() => this.onToggle()).id('spaces.recent')
      }
      if (!this.drawer || this.expanded || this.search) ForEach(this.recent, (row: BoundRow<ResourceRow>) => {
        this.chat(row, this.recent, 'spaces.recent.')
      }, (row: BoundRow<ResourceRow>) => row.key + ':' + this.snap + ':' + this.recentChatMenuAvailable(row))
        .onMove(this.search ? undefined : (from: number, to: number): void => { void this.moveRecent(from, to); })
    }.backgroundColor(Colors.surfaceTransparent)
  }
}

@ComponentV2
struct SidebarConversationFilter {
  @Param selected: number = 0;
  @Event onSelect: (index: number) => void = () => {};
  build() {
    CapsuleSegmentButtonV2({
      items: new SegmentButtonV2Items([{ text: tr('phone_all_chats_mine') }, { text: tr('conversation_groups_continued') }, { text: tr('phone_drawer_schedules') }]),
      selectedIndex: this.selected, $selectedIndex: this.onSelect,
      itemFontSize: LengthMetrics.fp(Tokens.typeSize('label')), itemSelectedFontSize: LengthMetrics.fp(Tokens.typeSize('label')),
      itemMinHeight: LengthMetrics.vp(Tokens.touch), buttonPadding: LengthMetrics.vp(Tokens.fine)
    }).width('100%').accessibilityText(tr('conversation_groups_filter'))
  }
}
