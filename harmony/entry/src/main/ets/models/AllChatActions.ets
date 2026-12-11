import type { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import type { HubRepository } from './HubRepository';
import { GROUP_COLORS, GROUPS_MAX, groupNameError, makeConversationGroup, movedConversationTags, readConversationGroups } from '../core/ConversationGroups.ts';
import type { ConversationGroup, GroupColor } from '../core/ConversationGroups.ts';

export class ChatActionTarget {
  client: ClientModel;
  generation: number;
  scope: string;
  machine: string;
  session: string;
  key: string;
  constructor(client: ClientModel,row: ResourceRow) {
    this.client=client; this.generation=client.connectionGeneration(); this.scope=client.scope();
    this.machine=row.machine; this.session=row.session || row.id;
    this.key=JSON.stringify([this.scope,this.generation,this.machine,this.session]);
  }
}

export class ChatDirection {
  id: string;
  name: string;
  constructor(id: string,name: string) { this.id=id; this.name=name; }
}

class FilingUndo {
  target: ChatActionTarget;
  previous: string | null;
  constructor(target: ChatActionTarget,previous: string | null) {this.target=target; this.previous=previous;}
}

// The Hub owns each write. A held gesture or late response cannot act on another manager's rows.
@ObservedV2
export class AllChatActions {
  @Trace directions: ChatDirection[] = [];
  @Trace hidden: string[] = [];
  @Trace pending: string[] = [];
  @Trace notice: string = '';
  @Trace detail: string = '';
  @Trace failure: boolean = false;
  @Trace undo: FilingUndo | undefined = undefined;
  private client: ClientModel | undefined = undefined;
  private scope: string = '';
  private generation: number = -1;
  private treeInput: string = '';
  private missingRoutes: boolean = false;
  private readRevision: number = 0;

  bind(client: ClientModel): void {
    if (this.client!==client || this.scope!==client.scope() || this.generation!==client.connectionGeneration()) {
      this.close(); this.client=client; this.scope=client.scope(); this.generation=client.connectionGeneration();
    }
    const input=JSON.stringify([client.connected,client.features.includes('direction_sessions'),Wire.strings(Wire.parse(client.sidebarConfig),'leaders')]);
    if (input!==this.treeInput) { this.treeInput=input; this.readDirections().catch(() => {}); }
  }

  close(): void {
    this.client=undefined; this.readRevision++; this.treeInput=''; this.missingRoutes=false; this.treeLoaded=false;
    this.directions=[]; this.hidden=[]; this.pending=[]; this.clearNotice();
  }
  clearNotice(): void { this.notice=''; this.detail=''; this.failure=false; this.undo=undefined; }

  private current(target: ChatActionTarget): boolean {
    return this.client===target.client && this.scope===target.scope && this.generation===target.generation &&
      target.client.connected && !target.client.demo && target.client.owns(target.generation,target.scope);
  }

  private same(target: ChatActionTarget,row: ResourceRow): boolean {
    return (row.session || row.id)===target.session && row.machine===target.machine &&
      (!row.group || row.group===target.client.profile.id) && (!row.manager || row.manager===target.client.profile.manager);
  }

  row(target: ChatActionTarget): ResourceRow | undefined {
    if (!this.current(target) || !target.session) return undefined;
    const client=target.client, config=Wire.parse(client.sidebarConfig);
    if (target.session===Wire.text(config,'background_supervisor') ||
        target.session===client.mainId && (!client.mainMachineId || client.mainMachineId===target.machine)) return undefined;
    return client.conversations.find((row: ResourceRow) =>
      this.same(target, row) && (!Wire.bool(row.data(), 'archived') || this.hidden.includes(target.key))
    );
  }

  // Pin and archive are keyed only by session in this API. A duplicate on another computer is ambiguous.
  canChangeChat(target: ChatActionTarget): boolean {
    return !!this.row(target) && !target.client.conversations.some((row: ResourceRow) =>
      (row.session || row.id)===target.session && row.machine!==target.machine &&
      (!row.group || row.group===target.client.profile.id) && (!row.manager || row.manager===target.client.profile.manager));
  }
  pinned(target: ChatActionTarget): boolean {
    return Wire.strings(Wire.parse(target.client.sidebarConfig),'leaders').includes(target.session);
  }
  private permitted(target: ChatActionTarget,path: string): boolean {
    return this.current(target) && !this.pending.includes(target.key) && !target.client.operationBlocked(path);
  }

  hasFiling(): boolean { return !!this.client && this.client.features.includes('direction_sessions') && !this.missingRoutes && this.treeLoaded; }
  private treeLoaded: boolean = false;
  private async readDirections(): Promise<void> {
    const client=this.client, scope=this.scope, generation=this.generation, rev=++this.readRevision;
    if (!client || !client.connected || client.demo || this.missingRoutes || !client.features.includes('direction_sessions')) {
      this.directions=[]; this.treeLoaded=false; return;
    }
    const valid=(): boolean => this.client===client && this.readRevision===rev && client.owns(generation,scope);
    try {
      const tree=await client.repo().call('/api/v1/assistant/directions/tree');
      if (!valid()) return;
      this.treeLoaded=Array.isArray(tree['directions']);
      this.directions=Wire.rows(tree,'directions').filter((r:Record<string,Object>) =>
        !!Wire.text(r,'id') && !Wire.bool(r,'secretary')).map((r:Record<string,Object>) => {
          const id=Wire.text(r,'id'), chat=client.conversations.find((s:ResourceRow) => (s.session || s.id)===id);
          return new ChatDirection(id,Wire.text(r,'name') || chat?.title || '');
        });
    } catch (_) { if (valid()) { this.directions=[]; this.treeLoaded=false; } }
  }

  choices(target: ChatActionTarget,ownWrite: boolean=false): ChatDirection[] {
    const current=this.row(target), client=target.client;
    if (!current || !target.machine || !client.features.includes('direction_sessions') || this.missingRoutes ||
        (!ownWrite && this.pending.includes(target.key)) || this.pinned(target) || this.directions.some((d:ChatDirection) => d.id===target.session)) return [];
    const followers=new Set<string>();
    for (const todo of client.todos) {
      const data=todo.data();
      if (Wire.text(data,'done_at') || !Wire.text(Wire.object(data,'supervision'),'supervisor')) continue;
      for (const agent of Wire.rows(data,'agents')) {
        if (!Wire.text(agent,'released_at') && !Wire.text(agent,'dismissed_at')) followers.add(Wire.text(agent,'machine_id')+'/'+Wire.text(agent,'session_id'));
      }
    }
    let session=target.session;
    for (let depth=0;depth<8 && session;depth++) {
      if (followers.has(target.machine+'/'+session)) return [];
      const row=client.sessions.find((r:ResourceRow) => r.machine===target.machine && (r.session || r.id)===session);
      const parent=Wire.text(row ? row.data() : session===target.session ? current.data() : {},'parent_session_id') || (session.includes('@') ? session.split('@')[0] : '');
      if (!parent || parent===session) break;
      session=parent;
    }
    return this.directions;
  }

  private async write(target: ChatActionTarget,path: string,method: string,body: Record<string,Object>,admit: () => boolean,
    acknowledge: (response: Record<string,Object>) => void): Promise<void> {
    if (!this.permitted(target,path) || !admit()) return;
    this.pending=[...this.pending,target.key]; this.clearNotice();
    try {
      const result=await target.client.repo().call(path,method,body,'',() => this.current(target) && admit());
      if (this.current(target)) acknowledge(result);
      else if (target.client.connected && target.client.owns(target.generation,target.scope)) target.client.refresh().catch(() => {});
    } catch (problem) {
      if (this.current(target)) {
        const error=problem as Error, data=error as Object as Record<string,Object>;
        const code=typeof data['code']==='string' ? String(data['code']) : error.message;
        const status=typeof data['status']==='number' ? Number(data['status']) : 0;
        if (path.endsWith('/direction') && [404,405].includes(status) && !['session_not_found','machine_not_found','direction_not_found'].includes(code)) {
          this.missingRoutes=true; this.directions=[]; this.notice='phone_chat_direction_unavailable';
        } else if (path.endsWith('/direction') && typeof data['userMessage']==='string' && String(data['userMessage']).length) {
          this.detail=String(data['userMessage']);this.notice='from_hub';
        } else if (['full_access_required','forbidden'].includes(code) || status===403) this.notice='permission_denied';
        else if (code==='direction_full') this.notice='phone_chat_direction_full';
        else if (code==='direction_supervised_task') this.notice='phone_chat_direction_supervised';
        else if (data['resultUnknown']===true || data['resultPending']===true) this.notice='result_unknown';
        else this.notice=['offline','pending_action','request_updated'].includes(code) ? code : 'failed';
        this.failure=true;
      }
    } finally { if (this.current(target)) this.pending=this.pending.filter((key:string) => key!==target.key); }
  }

  async archive(target: ChatActionTarget): Promise<void> {
    const path='/api/v1/assistant/conversations/'+encodeURIComponent(target.session)+'/archive';
    if (!this.canChangeChat(target) || !this.permitted(target,path)) return;
    this.hidden=[...this.hidden,target.key];
    let archivedOk=false;
    target.client.setConversationArchived?.(target.machine,target.session,true);
    try {
      await this.write(target,path,'POST',{},() => this.canChangeChat(target),(_result:Record<string,Object>) => {
        archivedOk=true;
        target.client.conversations=target.client.conversations.filter((r:ResourceRow) => !this.same(target,r));
        this.notice='phone_chat_archived'; target.client.refresh().catch(() => {});
      });
      if (!archivedOk && this.current(target)) {
        target.client.setConversationArchived?.(target.machine,target.session,false);
      }
    } finally { if (this.current(target)) this.hidden=this.hidden.filter((key:string) => key!==target.key); }
  }

  async pin(target: ChatActionTarget,value: boolean): Promise<void> {
    const path='/api/v1/assistant/directions/'+encodeURIComponent(target.session)+(value ? '/make' : '/end');
    await this.write(target,path,'POST',{},() => this.canChangeChat(target) && this.pinned(target)!==value,(result:Record<string,Object>) => {
      const config=Wire.parse(target.client.sidebarConfig), leaders=Wire.strings(config,'leaders').filter((id:string) => id!==target.session);
      if (value) leaders.push(target.session);
      config['leaders']=leaders; target.client.sidebarConfig=JSON.stringify(config);
      this.notice=value ? 'phone_chat_pinned' : 'phone_chat_unpinned'; target.client.refresh().catch(() => {});
    });
  }

  async file(target: ChatActionTarget,choice: ChatDirection | undefined,undo: boolean=false): Promise<void> {
    const prior=this.undo, direction=undo && prior ? prior.previous : choice?.id || '';
    const path='/api/v1/assistant/sessions/'+encodeURIComponent(target.machine)+'/'+encodeURIComponent(target.session)+'/direction';
    // JSON null restores the absence of a filing. The empty string explicitly keeps a chat on its own.
    const body=direction===null ? Wire.parse('{"direction":null}') : Wire.payload(['direction'],[direction]);
    const choices=this.choices(target);
    if (!choices.length || (undo ? !prior || prior.target.key!==target.key : !!choice && !choices.some((c:ChatDirection) => c.id===choice.id))) return;
    await this.write(target,path,'PUT',body,() => this.choices(target,true).length>0 &&
      (undo || !choice || this.directions.some((c:ChatDirection) => c.id===choice.id)),(result:Record<string,Object>) => {
      if (undo) { this.notice='phone_chat_move_undone'; return; }
      const changed=Wire.bool(result,'changed');
      this.detail=choice?.name || '';
      this.notice=choice ? (changed ? 'phone_chat_moved' : 'phone_chat_already_moved') : (changed ? 'phone_chat_own_set' : 'phone_chat_own_already');
      if (changed && Wire.has(result,'previous')) this.undo=new FilingUndo(target,typeof result['previous']==='string' ? Wire.text(result,'previous') : null);
    });
  }

  async undoMove(): Promise<void> { const entry=this.undo; if (entry) await this.file(entry.target,undefined,true); }
}

/** Captured by each menu, sheet and Undo action. A reconnect creates a different owner. */
export class GroupOwner {
  readonly client: ClientModel;
  readonly generation: number;
  readonly scope: string;
  readonly manager: string;
  readonly repo: HubRepository;

  constructor(client: ClientModel) {
    this.client = client;
    this.generation = client.connectionGeneration();
    this.scope = client.scope();
    this.manager = client.profile.manager || client.rosterDefaultId;
    this.repo = client.repo();
  }

  active(): boolean {
    return this.client.connected && this.client.owns(this.generation, this.scope) &&
      this.client.repo() === this.repo && (this.client.profile.manager || this.client.rosterDefaultId) === this.manager;
  }

  request(path: string, method: string, body: Record<string, Object>, admit: () => boolean,
    acknowledged?: (result: Record<string, Object>) => boolean): Promise<Record<string, Object>> {
    const headers: Record<string, string> = {};
    if (this.manager) headers['X-Persona-Manager'] = this.manager;
    return this.repo.call(path, method, body, '', admit, false, acknowledged, false, undefined, headers);
  }
}

export class GroupEditorTarget {
  owner: GroupOwner;
  tag: string;
  chat?: ChatActionTarget;
  constructor(owner: GroupOwner, tag: string, chat?: ChatActionTarget) {
    this.owner = owner;
    this.tag = tag;
    this.chat = chat;
  }
}

const groupSettingsPath = '/api/v1/assistant';
const groupSettingsWritePath = '/api/v1/assistant/conversation-groups';
const groupRenamePath = '/api/v1/assistant/conversation-groups/rename';

@ObservedV2
export class ConversationGroupActions {
  @Trace owner?: GroupOwner;
  @Trace groups: ConversationGroup[] = [];
  @Trace supported: boolean = false;
  @Trace busy: boolean = false;
  @Trace loadFailed: boolean = false;
  @Trace editor?: GroupEditorTarget;
  @Trace private pendingTags: Map<string, string[]> = new Map();
  private readSequence: number = 0;
  private seenRevision: number = -1;
  private reloadPending: boolean = false;
  private indexedRows: readonly ResourceRow[] | undefined;
  private rowsBySession: Map<string, ResourceRow[]> = new Map();

  close(): void {
    this.readSequence++;
    this.owner = undefined;
    this.editor = undefined;
    this.groups = [];
    this.supported = false;
    this.busy = false;
    this.loadFailed = false;
    this.pendingTags = new Map();
    this.seenRevision = -1;
    this.reloadPending = false;
    this.indexedRows = undefined;
    this.rowsBySession = new Map();
  }

  /** Build the scoped session index once per immutable conversation snapshot for row-menu guards. */
  private indexRows(rows: readonly ResourceRow[]): void {
    if (rows === this.indexedRows) return;
    const bySession = new Map<string, ResourceRow[]>();
    for (const row of rows) {
      const id = row.session || row.id;
      if (!id || (row.group && row.group !== this.owner?.client.profile.id) ||
          (row.manager && row.manager !== this.owner?.client.profile.manager)) continue;
      const matches = bySession.get(id);
      if (matches) matches.push(row);
      else bySession.set(id, [row]);
    }
    this.indexedRows = rows;
    this.rowsBySession = bySession;
  }

  bind(client: ClientModel): void {
    if (!client.connected || client.demo) { if (this.owner) this.close(); return; }
    if (!this.owner || this.owner.client !== client || !this.owner.active()) {
      this.close();
      this.owner = new GroupOwner(client);
    }
    this.indexRows(client.conversations);
    if (this.seenRevision === client.assistantSettingsRevision) return;
    this.seenRevision = client.assistantSettingsRevision;
    void this.refresh(this.owner);
  }

  async refresh(owner: GroupOwner): Promise<boolean> {
    if (!this.current(owner)) return false;
    if (this.busy) { this.reloadPending = true; return false; }
    const seq = ++this.readSequence;
    const valid = (): boolean => this.current(owner) && seq === this.readSequence;
    try {
      const result = await owner.request(groupSettingsPath, 'GET', {}, valid);
      if (!valid()) return false;
      const snapshot = readConversationGroups(result);
      this.groups = snapshot.groups;
      this.supported = snapshot.supported;
      this.loadFailed = false;
      if (!snapshot.supported) this.editor = undefined;
      return true;
    } catch (_) {
      if (valid()) { this.loadFailed = true; this.supported = false; }
      return false;
    }
  }

  current(owner: GroupOwner | undefined): boolean { return !!owner && owner === this.owner && owner.active(); }

  editable(owner: GroupOwner | undefined): boolean {
    return this.current(owner) && this.supported && owner?.client.viewerRole === 'full';
  }

  chatRow(owner: GroupOwner, target: ChatActionTarget): ResourceRow | undefined {
    if (!this.current(owner) || owner.client !== target.client || owner.generation !== target.generation ||
        owner.scope !== target.scope || !target.session) return undefined;
    const client = owner.client, id = target.session, config = Wire.parse(client.sidebarConfig);
    if (id === client.mainId || id === Wire.text(config, 'background_supervisor') || Wire.strings(config, 'leaders').includes(id)) return undefined;
    this.indexRows(client.conversations);
    const matches = this.rowsBySession.get(id) || [];
    if (matches.length !== 1) return undefined;
    const row = matches[0], data = row.readData();
    return row.machine === target.machine && row.kind === 'conversation' && !Wire.bool(data, 'archived') &&
      !Wire.bool(data, 'deleted') && Wire.text(data, 'origin').trim() !== 'aside' ? row : undefined;
  }

  tags(row: ResourceRow): string[] { return this.pendingTags.get(row.key()) || Wire.strings(row.readData(), 'tags'); }

  private async write(owner: GroupOwner, path: string, method: string, body: Record<string, Object>,
    groups: ConversationGroup[], tags: Map<string, string[]>, admit: () => boolean): Promise<string> {
    if (!this.editable(owner) || this.busy || owner.client.operationBlocked(path) || !admit()) return 'request_updated';
    const previous = this.groups;
    const originalRows = new Map<string, string>();
    if (tags.size) for (const row of owner.client.conversations) {
      if (tags.has(row.key())) originalRows.set(row.key(), row.raw);
    }
    const requestSequence = ++this.readSequence;
    this.groups = groups;
    this.pendingTags = tags;
    this.busy = true;
    const valid = (): boolean => this.editable(owner) && this.readSequence === requestSequence && admit();
    try {
      const acknowledged = (result: Record<string, Object>): boolean => {
        if (path !== groupSettingsWritePath) return result['ok'] === true && typeof result['changed'] === 'boolean';
        return result['ok'] === true && typeof result['changed'] === 'boolean';
      };
      const requestBody = path === groupSettingsWritePath
        ? { 'conversation_groups': groups, 'expected_conversation_groups': previous }
        : body;
      const answer = await owner.request(path, method, requestBody, valid, acknowledged);
      if (!this.current(owner) || this.readSequence !== requestSequence) return 'request_updated';
      if (!acknowledged(answer)) throw new Error('result_unknown');
      if (path === groupSettingsWritePath) this.groups = groups;
      if (tags.size) {
        // Publish immutable rows so existing bindings also see the move. Preserve unrelated fields and newer tag edits.
        owner.client.conversations = owner.client.conversations.map(row => {
          const next = tags.get(row.key());
          if (!next || originalRows.get(row.key()) !== row.raw) return row;
          const copy = row.copy(), data = row.data();
          data['tags'] = next;
          copy.raw = JSON.stringify(data);
          return copy;
        });
      }
      return '';
    } catch (problem) {
      if (!this.current(owner) || this.readSequence !== requestSequence) return 'request_updated';
      this.groups = previous;
      const data = problem as Object as Record<string, Object>;
      const status = Wire.number(data, 'status');
      if (path === groupSettingsWritePath && status === 409) return 'request_updated';
      if (path === groupRenamePath && status === 409) return 'conversation_groups_name_taken';
      if (path === groupRenamePath && status === 404) return 'conversation_groups_missing';
      if (status === 403) return 'permission_denied';
      if ((problem as Error).message === 'request_updated') return 'request_updated';
      if ((problem as Error).message === 'result_unknown' || data['resultUnknown'] === true || data['resultPending'] === true) return 'result_unknown';
      return 'conversation_groups_save_failed';
    } finally {
      if (this.current(owner) && this.readSequence === requestSequence) {
        this.pendingTags = new Map();
        this.busy = false;
        // The Hub may have committed even when a receipt was lost. Reconcile group metadata and the chat roster.
        if (path !== groupSettingsPath || this.reloadPending || this.groups === previous) void this.refresh(owner);
        this.reloadPending = false;
        if (path !== groupSettingsPath) void owner.client.refresh().catch(() => {});
      }
    }
  }

  private save(owner: GroupOwner, groups: ConversationGroup[]): Promise<string> {
    return this.write(owner, groupSettingsWritePath, 'PUT', { 'conversation_groups': groups }, groups, new Map(), () => true);
  }

  async step(owner: GroupOwner, tag: string, delta: -1 | 1): Promise<string> {
    const index = this.groups.findIndex(group => group.tag === tag), to = index + delta;
    if (index < 0 || to < 0 || to >= this.groups.length) return 'request_updated';
    const next = this.groups.slice();
    next.splice(to, 0, next.splice(index, 1)[0]);
    return this.save(owner, next);
  }

  async ungroup(owner: GroupOwner, tag: string): Promise<string> {
    if (!this.groups.some(group => group.tag === tag)) return 'conversation_groups_missing';
    return this.save(owner, this.groups.filter(group => group.tag !== tag));
  }

  async restore(owner: GroupOwner, removed: ConversationGroup, index: number): Promise<string> {
    if (!this.editable(owner) || this.busy) return 'request_updated';
    if (!await this.refresh(owner)) return 'request_updated';
    if (!this.editable(owner) || this.busy || this.groups.length >= GROUPS_MAX || this.groups.some(group => group.tag === removed.tag)) return 'request_updated';
    const next = this.groups.slice();
    next.splice(index, 0, removed);
    return this.save(owner, next);
  }

  async recolor(owner: GroupOwner, tag: string, color: GroupColor): Promise<string> {
    if (!GROUP_COLORS.includes(color) || !this.groups.some(group => group.tag === tag)) return 'conversation_groups_missing';
    const next = this.groups.map((group): ConversationGroup => group.tag === tag ? makeConversationGroup(tag, color) : group);
    return this.save(owner, next);
  }

  async move(owner: GroupOwner, target: ChatActionTarget, raw: string, newColor?: GroupColor): Promise<string> {
    const row = this.chatRow(owner, target), tag = raw.trim();
    if (!row || !this.editable(owner)) return 'request_updated';
    const creating = newColor !== undefined;
    const exists = this.groups.some(group => group.tag === tag);
    if (creating && exists) return 'conversation_groups_name_taken';
    if (creating && this.groups.length >= GROUPS_MAX) return 'conversation_groups_full';
    if (creating && (!GROUP_COLORS.includes(newColor!) || groupNameError(tag))) return groupNameError(tag) || 'request_updated';
    if (!creating && tag && !exists) return 'conversation_groups_missing';
    const tags = movedConversationTags(this.tags(row), this.groups, tag);
    if (!tags) return 'conversation_groups_tags_full';
    const next = creating ? this.groups.concat([makeConversationGroup(tag, newColor!)]) : this.groups;
    const body = Wire.payload(['group'], [tag]);
    if (creating) body['color'] = newColor!;
    const pending = new Map<string, string[]>();
    pending.set(row.key(), tags);
    return this.write(owner, groupSettingsPath + '/conversations/' + encodeURIComponent(target.session) + '/group',
      'PUT', body, next, pending, () => !!this.chatRow(owner, target));
  }

  async rename(owner: GroupOwner, from: string, raw: string): Promise<string> {
    const to = raw.trim(), invalid = groupNameError(to);
    if (invalid) return invalid;
    if (!this.editable(owner) || !this.groups.some(group => group.tag === from)) return 'conversation_groups_missing';
    if (from === to) return '';
    if (this.groups.some(group => group.tag === to)) return 'conversation_groups_name_taken';
    const groups = this.groups.map((group): ConversationGroup => group.tag === from ? makeConversationGroup(to, group.color) : group);
    const pending = new Map<string, string[]>();
    for (const row of owner.client.conversations) {
      if (row.group && row.group !== owner.client.profile.id || row.manager && row.manager !== owner.manager) continue;
      const tags = this.tags(row);
      if (tags.includes(from)) pending.set(row.key(), Array.from(new Set(tags.map(tag => tag === from ? to : tag))));
    }
    return this.write(owner, groupRenamePath, 'POST', Wire.payload(['from', 'to'], [from, to]), groups, pending, () => true);
  }

  async create(owner: GroupOwner, raw: string, color: GroupColor): Promise<string> {
    const tag = raw.trim(), invalid = groupNameError(tag);
    if (invalid) return invalid;
    if (!GROUP_COLORS.includes(color)) return 'request_updated';
    if (this.groups.some(group => group.tag === tag)) return 'conversation_groups_name_taken';
    if (this.groups.length >= GROUPS_MAX) return 'conversation_groups_full';
    return this.save(owner, this.groups.concat([makeConversationGroup(tag, color)]));
  }
}
