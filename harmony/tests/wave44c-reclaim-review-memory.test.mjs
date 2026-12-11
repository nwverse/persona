import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { parseWorkspaceInventory, parseWorkspaceRemoval } from '../entry/src/main/ets/core/AgentWorktree.ts';
import { resolveBlockedDecisionRound } from '../entry/src/main/ets/core/CardActions.ts';
import { isMeaningfulTime, parseTimeMs } from '../entry/src/main/ets/core/TimeRule.ts';
import { utf8ByteLength } from '../entry/src/main/ets/core/CountsView.ts';
import { activityFeedRound } from '../entry/src/main/ets/core/BackgroundActivity.ts';

const read = (path) => readFileSync(new URL('../entry/src/main/ets/' + path, import.meta.url), 'utf8');
const stubs = new Map([
  ['@kit.ArkTS', "export const util={TextDecoder:{create:(encoding, options)=>({decodeToString:bytes=>new TextDecoder(encoding,options).decode(bytes)})}}"],
  ['../platform/HubTransport', 'export class HttpFailure extends Error {constructor(status, code) {super(code); this.status=status; this.code=code}}'],
  ['./HubRepository', 'export const segment=encodeURIComponent;'],
  ['./ProjectCatalog', 'export class ProjectWorktree {}']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return {url: 'data:text/javascript,' + encodeURIComponent(stubs.get(specifier)), shortCircuit:true};
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+|@Computed\s+/g, '');
    return {source:stripTypeScriptTypes(source, {mode:'transform'}), format:'module', shortCircuit:true};
  }
});
const { ReviewCenterStore } = await import('../entry/src/main/ets/models/ReviewCenterStore.ets');
const { WorktreeActions } = await import('../entry/src/main/ets/models/WorktreeActions.ets');
const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { MAX_REVIEW_BODY_BYTES } = await import('../entry/src/main/ets/core/ReviewShares.ts');

test('signed preview and confirmation select exactly one workspace on the originating machine', async () => {
  const item = {resource_id:'workspace-a', resource_kind:'managed_worktree', path:'/projects/a', task_title:'Closed task', can_reclaim:true, preview_token:'signed'};
  const report = {machine_id:'computer/a', managed_worktrees:[item]};
  const receipt = {machine_id:'computer/a', items:[{resource_id:item.resource_id, resource_kind:item.resource_kind, removed:true}]};
  const calls = [];
  const model = {repo:()=>({requestDirect:async (path, method, body) => {
    calls.push({path,method,body});
    return body.confirm ? receipt : report;
  }})};
  const [target] = (await WorktreeActions.workspaceInventory(model, report.machine_id, true)).items;
  assert.equal(await WorktreeActions.confirmWorkspaceReclaim(model, report.machine_id, target), '');
  assert.deepEqual(calls, [
    {path:'/api/v1/machines/computer%2Fa/storage/reclaim',method:'POST',body:{dry_run:true}},
    {path:'/api/v1/machines/computer%2Fa/storage/reclaim',method:'POST',body:{confirm:true,selections:[{resource_id:item.resource_id,preview_token:'signed'}]}}
  ]);
  for (const overrides of [{skip_reason:'retention_pending'}, {can_reclaim:'true'}, {resource_kind:'unknown_worktree'}]) {
    const [blocked] = parseWorkspaceInventory({...report, managed_worktrees:[{...item, ...overrides}]}, report.machine_id).items;
    assert.equal(blocked.eligible, false);
    assert.equal(blocked.previewToken, '');
    await assert.rejects(WorktreeActions.confirmWorkspaceReclaim(model, report.machine_id, blocked), /tree_preview_changed/);
  }
  assert.equal(calls.length, 2);
  assert.throws(() => parseWorkspaceInventory({...report, managed_worktrees:[item,item]}, report.machine_id), /tree_preview_changed/);
  assert.throws(() => parseWorkspaceRemoval(receipt, 'another-computer', item.resource_id, item.resource_kind), /result_unknown/);
  assert.throws(() => parseWorkspaceRemoval(receipt, report.machine_id, 'another-workspace', item.resource_kind), /result_unknown/);
  assert.equal(parseWorkspaceRemoval({...receipt, items:[{...receipt.items[0],removed:false,skip_reason:'worktree_dirty'}]}, report.machine_id, item.resource_id, item.resource_kind), 'worktree_dirty');
});

function reviewClient(get) {
  let generation = 1;
  const writes = [];
  const repo = {
    transport:{requestBytes:get},
    async call(path, method='GET') {
      assert.equal(path, '/api/v1/review-shares');
      assert.equal(method, 'GET');
      return {reviews:[]};
    },
    async requestDirect(path) { writes.push(path); return {}; }
  };
  const model = {profile:{id:'hub',manager:'manager'}, demo:false, connected:true, repo:()=>repo,
    scope:()=>'hub/manager', connectionGeneration:()=>generation, owns:g=>g===generation,
    observeEvents:()=>()=>{}, retire:()=>{generation++}};
  return {model,writes};
}
const bytes = (value) => ({data:new TextEncoder().encode(JSON.stringify(value)).buffer});
test('openShare reads a 4 MiB Markdown snapshot and preserves its comments and events through the binary GET', async () => {
  const markdown = 'a'.repeat(4 * 1024 * 1024 - 4) + '🌿';
  const response = bytes({review:{id:'abc',markdown}, comments:[{id:'c',body:'é'}], events:[{id:'e',event_kind:'status_change'}]});
  assert.ok(response.data.byteLength > Wire.maxBytes);
  const client = reviewClient(async (path, method) => {
    assert.equal(path,'/api/v1/review-shares/abc'); assert.equal(method,'GET');
    return response;
  });
  const store = new ReviewCenterStore();
  const bundle = await store.openShare('abc',client.model);
  assert.equal(bundle?.review.markdown, markdown);
  assert.equal(bundle.comments[0].body, 'é');
  assert.equal(bundle.events[0].id, 'e');
});
test('openShare refuses oversized, malformed and wrong-share snapshots without marking them seen', async () => {
  for (const [response, expected] of [
    [{data:new ArrayBuffer(MAX_REVIEW_BODY_BYTES + 1)}, 'review_share_error_too_large'],
    [{data:new Uint8Array([0xff]).buffer}, 'review_share_error_generic'],
    [bytes({review:{id:'other',unread_comment_count:2}}), 'review_share_error_generic']
  ]) {
    const client = reviewClient(async () => response), store = new ReviewCenterStore();
    assert.equal(await store.openShare('abc', client.model), undefined);
    assert.equal(store.detailError, expected); assert.deepEqual(client.writes, []);
  }
});
test('leaving the Hub while a review is downloading discards the body and its seen mutation', async () => {
  const pending = Promise.withResolvers(), client = reviewClient(() => pending.promise), store = new ReviewCenterStore();
  const run = store.openShare('abc', client.model);
  client.model.retire();
  pending.resolve(bytes({review:{id:'abc',unread_comment_count:1}}));
  assert.equal(await run, undefined); assert.equal(store.detail, undefined); assert.deepEqual(client.writes, []);
});

function between(source, start, end) {
  const a = source.indexOf(start), b = source.indexOf(end, a+start.length);
  assert.ok(a >= 0 && b > a, 'Production method ' + start);
  return source.slice(a,b);
}
test('accepted lessons retain their server order and only eligible fresh lessons enter the bounded leader preview', () => {
  const source = read('components/MemoryDreamingCard.ets');
  const select = new Function('Wire','utf8ByteLength','return ' + stripTypeScriptTypes(between(source, 'function leaderLessonIds(', '@ComponentV2')))(Wire,utf8ByteLength);
  const row = (id, kind, text=id, opts={}) => ({id,kind,text,...opts});
  const lessons = [row('old','fact','outdated',{stale:true}),row('a','fact'),row('b','fact'),row('c','fact'),row('d','trap'),row('e','other')];
  assert.deepEqual([...select(lessons,true)], ['a','b','d','e']);
  assert.equal(select(lessons,false).size, 0);
  assert.equal(select([row('large','fact','界'.repeat(550)),row('small','trap')],true).size, 1);
  assert.match(source, /encodeURIComponent\(project\.id\) \+ '\/lessons'/);
  assert.match(read('components/KnowledgeWorkspacePage.ets'), /ProjectMemoryCard\(\{ model: this\.model, project: this\.row/);
});
test('mixed background records use the last activity of each round and put zero dates last', () => {
  const source = read('components/PhoneBackgroundActivity.ets');
  const method = between(source, 'get records()', '  private auditWhen');
  const Projection = new Function('Wire','isMeaningfulTime','parseTimeMs','activityFeedRound',
    'return ' + stripTypeScriptTypes('class Timeline {' + method + '}'))(Wire,isMeaningfulTime,parseTimeMs,activityFeedRound);
  const page = new Projection();
  const date = '2025-06-16T12:00:00Z', start=Date.parse(date);
  page.rounds=[{key:'round',value:{id:'r',start,until:start+10000,items:[{ts:start/1000+8}]}}];
  page.eventRows=[{key:'old',value:{kind:'message',at:'0001-01-01T00:00:00Z'}},
    {key:'new',value:{kind:'notice',at:new Date(start+9000).toISOString()}},
    {key:'mid',value:{kind:'plan',at:new Date(start+2000).toISOString()}}];
  assert.deepEqual(page.records.map(item=>item.key), ['new','round','mid','old']);
  const summary = new Function('Wire','return ' + stripTypeScriptTypes(between(source,'function auditSummary(', '@ComponentV2')))(Wire);
  assert.equal(summary({kind:'message',sent:{text:'delivered words'},body:{draft:'draft'}}), 'delivered words');
  assert.equal(summary({kind:'plan',plan:{tasks:[{title:'First'},{title:'Second'}]}}), 'First · Second');
});
test('a delayed revoke requires the same mounted owner and selected snapshot', () => {
  const source = read('components/ReviewCenterPage.ets');
  const ctor = new Function('tr','DialogAlignment','Colors','toastCenter','return ' +
    stripTypeScriptTypes('class Page {'+between(source,'  private confirmRevoke(', '  private async runDigest(')+'}'))(
      key=>key, {Center:1}, {danger:1}, {error(){}});
  for (const change of ['unmount','switch','retire','confirm','dialog-failed']) {
    const page = new ctor(), {model} = reviewClient(()=>{}), writes=[];
    let dialog;
    Object.assign(page,{alive:true,model,store:{selectedId:'a',revokeShare:id=>writes.push(id)},
      getUIContext:()=>({showAlertDialog:d=>{if(change==='dialog-failed')throw Error('closed'); dialog=d;}})});
    page.confirmRevoke({id:'a'});
    if(change==='unmount')page.alive=false;
    if(change==='switch')page.store.selectedId='b';
    if(change==='retire')model.retire();
    dialog?.secondaryButton.action();
    assert.deepEqual(writes,change==='confirm'?['a']:[]);
  }
});
test('resend keeps the authoritative option and primary native selectors stay unique', () => {
  assert.deepEqual(resolveBlockedDecisionRound('blocked','Keep',true,'Stale'), {blocked:true,chosen:'Keep'});
  const cards=read('components/AssistantCards.ets');
  assert.match(cards,/answerTodoDecision\(entry\.id, askedAt, kept\.chosen\)/);
  const form=read('components/InteractionDecisionForm.ets');
  const ids=[...form.matchAll(/\.id\('([^']+)'\)/g)].map(match=>match[1]);
  assert.equal(new Set(ids).size, ids.length);
  assert.match(between(form,'@Builder dockPanel()', 'private inlineSpace()'), /\.id\('interaction\.body'\)/);
  assert.equal(read('components/ConversationWork.ets').split(".id('chat.provider.retry')").length,2);
});
