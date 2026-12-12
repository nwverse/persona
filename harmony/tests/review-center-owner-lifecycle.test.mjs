import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.ArkTS', `export const util = {TextDecoder: {create: (enc, opts) => ({
    decodeToString: bytes => new TextDecoder(enc, opts).decode(bytes)})}};`],
  ['../platform/HubTransport', 'export class HttpFailure extends Error {constructor(status, code) {super(code); Object.assign(this, {status, code});}}'],
  ['./HubRepository', 'export const segment = encodeURIComponent;']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return {url: 'data:text/javascript,' + encodeURIComponent(stubs.get(specifier)), shortCircuit: true};
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+|@Computed\s+/g, '');
    return {source: stripTypeScriptTypes(source, {mode: 'transform'}), format: 'module', shortCircuit: true};
  }
});
const { ReviewCenterStore } = await import('../entry/src/main/ets/models/ReviewCenterStore.ets');
const { HttpFailure } = await import('../platform/HubTransport');
const src = readFileSync(new URL('../entry/src/main/ets/components/ReviewCenterPage.ets', import.meta.url), 'utf8');
const methods = src.slice(src.indexOf('  @Local private nowMs:'), src.indexOf('  private copyPlainText(')) +
  src.slice(src.indexOf('  private async submitReply('), src.indexOf('  private async submitCreateInvite('));
const Page = new Function('Haptics', 'return ' + stripTypeScriptTypes('class Page {' +
  methods.replace(/@Local\s+|@Monitor\([^)]*\)\s*/g, '') + '}', {mode: 'transform'}))({success() {}});

const base = '/api/v1/review-shares';
const tick = () => new Promise(resolve => setImmediate(resolve));
const bytes = body => ({data: new TextEncoder().encode(JSON.stringify(body)).buffer});
const summary = (id, unread = 0) => ({id, title: id, comment_count: 3, unread_comment_count: unread});
const document = (id, unread = 0) => ({review: {...summary(id, unread), markdown: 'Full text: ' + id},
  comments: [{id: 'thread', visibility: 'internal', body: 'Owner only'}]});
function owner({get = id => bytes(document(id)), list = () => [], post} = {}) {
  const calls = [];
  const model = {profile: {id: 'hub', manager: 'owner'}, generation: 1, pairing: 0, demo: false, connected: true,
    scope() { return this.profile.id + '/' + this.profile.manager; },
    connectionGeneration() { return this.generation; }, pairingRevision() { return this.pairing; },
    owns(g, s) { return this.generation === g && this.scope() === s; }, observeEvents: () => () => {}};
  model.repo = () => ({
    transport: {async requestBytes(path, method, _body, _type, _op, _upload, responseLimit) {
      calls.push([method, path]); assert.equal(method, 'GET'); assert.ok(path.startsWith(base + '/'));
      return get(path.slice(base.length + 1), responseLimit);
    }},
    async call(path, method) {
      calls.push([method, path]); assert.equal(path, base); assert.equal(method, 'GET'); return {reviews: await list()};
    },
    async requestDirect(path, method, body) {
      calls.push([method, path]); return post?.(path, method, body);
    }
  });
  return {model, calls};
}
function show(model, store = new ReviewCenterStore()) {
  const page = Object.assign(new Page(), {model, store, initialSnapshotId: ''});
  page.aboutToAppear();
  return page;
}
const draft = {activeThreadId: 'thread', replyDraft: 'unsent reply', noteDraft: 'unsaved note', replyVisibility: 'internal', detailTab: 'all', sectionFilter: 'section'};
function assertDraft(page) { for (const [key, value] of Object.entries(draft)) assert.equal(page[key], value, key); }
function assertNoDraft(page) { for (const key of ['activeThreadId', 'replyDraft', 'noteDraft']) assert.equal(page[key], '', key); }

test('same owner and snapshot restore both editors, their thread and visibility after hiding, reconnecting and refreshing', async () => {
  const {model} = owner(), page = show(model);
  await page.openSnapshot('a'); Object.assign(page, draft);
  page.setPageVisible(false);
  assert.equal(page.store.detail, undefined);
  model.generation++;
  page.setPageVisible(true); await tick();
  assert.equal(page.store.detail.review.id, 'a'); assertDraft(page);
  await page.openSnapshot('a'); assertDraft(page);
  await page.openSnapshot('b'); assertNoDraft(page); assert.equal(page.replyVisibility, 'public');
  page.aboutToDisappear();
});

test('a hidden editor never follows a new owner model, manager or pairing, even for identical snapshot and thread IDs', async () => {
  for (const change of ['model', 'manager', 'pairing']) {
    const {model} = owner(), page = show(model);
    await page.openSnapshot('a'); Object.assign(page, draft); page.setPageVisible(false);
    if (change === 'model') page.model = owner().model;
    if (change === 'manager') model.profile.manager = 'another';
    if (change === 'pairing') model.pairing++;
    page.setPageVisible(true); await tick();
    assert.equal(page.store.selectedId, '', change); assertNoDraft(page);
    await page.openSnapshot('a'); assertNoDraft(page);
    page.aboutToDisappear();
  }
});

test('an identity change while visible retires the open editors; a hidden older page cannot rebind a replacement', async () => {
  const {model} = owner(), store = new ReviewCenterStore(), page = show(model, store);
  await page.openSnapshot('a'); Object.assign(page, draft);
  model.profile.manager = 'other'; page.syncReviewStore();
  assert.equal(store.selectedId, ''); assertNoDraft(page);
  await page.openSnapshot('a'); assertNoDraft(page); page.setPageVisible(false);
  const replacement = show(owner().model, store); await replacement.openSnapshot('b');
  page.syncReviewStore(); assert.equal(store.selectedId, 'b');
  assert.equal(store.detail.review.markdown, 'Full text: b'); page.aboutToDisappear(); replacement.aboutToDisappear();
});

test('confirmed submissions clear only the submitted reply or note, not newer text typed while the write was pending', async () => {
  for (const kind of ['reply', 'note']) {
    const result = Promise.withResolvers(), {model} = owner({post: () => result.promise});
    const page = show(model); await page.openSnapshot('a'); Object.assign(page, draft);
    const root = page.store.detail.comments[0];
    const sent = kind === 'reply' ? page.submitReply('a', root) : page.applyResolution('a', root, 'in_progress');
    const key = kind === 'reply' ? 'replyDraft' : 'noteDraft'; page[key] = 'new text';
    result.resolve({comment: {...root, id: kind === 'reply' ? 'reply' : root.id}});
    await sent; assert.equal(page[key], 'new text', kind); page.aboutToDisappear();
  }
});

test('a seen POST already in flight updates its owner list after closing or replacing the detail, never the replacement', async () => {
  for (const next of ['', 'b', 'a']) {
    const seen = Promise.withResolvers(); let reads = 0;
    const {model} = owner({list: () => [summary('a', 2), summary('b', 0)], post: () => seen.promise,
      get: id => bytes(document(id, ++reads === 1 ? 2 : 0))});
    const store = new ReviewCenterStore(), parent = store.attach(model), page = show(model, store);
    await page.openSnapshot('a'); await tick(); page.setPageVisible(false);
    let replacement;
    if (next) { replacement = show(model, store); await replacement.openSnapshot(next); }
    seen.resolve({review: {...summary('a'), owner_seen_at: '2026-12-12T09:00:00Z'}}); await tick();
    assert.equal(store.reviews.find(row => row.id === 'a').owner_seen_at, '2026-12-12T09:00:00Z', next);
    assert.equal(store.unreadTotal, 0);
    assert.equal(store.selectedId, next); assert.equal(store.detail?.review.owner_seen_at, next ? '' : undefined);
    replacement?.aboutToDisappear(); page.aboutToDisappear(); parent();
  }
});

test('a seen receipt cannot cross a retired owner or erase an already newer seen observation', async () => {
  for (const change of ['pairing', 'model', 'newer']) {
    const seen = Promise.withResolvers(); let current = summary('a', 2);
    const newer = {...summary('a', 1), owner_seen_at: '2026-12-12T09:00:00.123900Z'};
    const {model} = owner({get: id => bytes(document(id, 2)), list: () => [current], post: () => seen.promise});
    const store = new ReviewCenterStore(), parent = store.attach(model);
    await store.openShare('a', model); store.closeShare();
    if (change === 'model') store.configure(owner({list: () => [newer]}).model);
    else { current = newer; if (change === 'pairing') model.pairing++; await store.refreshList(model); }
    await tick(); seen.resolve({review: {...summary('a'), owner_seen_at: '2026-12-12T09:00:00.123400Z'}}); await tick();
    assert.equal(store.unreadTotal, 1, change); assert.equal(store.reviews[0].owner_seen_at, newer.owner_seen_at);
    assert.equal(store.detail, undefined); parent();
  }
});

test('a list GET begun before a seen receipt cannot restore stale unread counts when it returns later', async () => {
  const seenAt = '2026-12-12T09:00:00.123456Z'; let listRead = [summary('a', 2)];
  const seen = Promise.withResolvers(), list = Promise.withResolvers();
  const {model} = owner({get: id => bytes(document(id, 2)), list: () => listRead, post: () => seen.promise});
  const store = new ReviewCenterStore(), parent = store.attach(model);
  await tick(); await store.openShare('a', model); store.closeShare();
  listRead = list.promise; const refresh = store.refreshList(model);
  seen.resolve({review: {...summary('a'), owner_seen_at: seenAt}}); await tick();
  assert.equal(store.unreadTotal, 0);
  list.resolve([summary('a', 2), summary('b', 1)]); await refresh;
  assert.equal(store.reviews.find(row => row.id === 'a').owner_seen_at, seenAt);
  assert.equal(store.unreadTotal, 1, 'admit other rows without undoing the receipt');
  listRead = [{...summary('a', 1), comment_count: 4, owner_seen_at: seenAt}]; await store.refreshList(model);
  assert.equal(store.unreadTotal, 1, 'a new comment after the seen watermark really is unread'); parent();
});

test('a retired pairing drops an outstanding seen without waiting for an owner-change notification', async () => {
  const seen = Promise.withResolvers(), {model} = owner({list: () => [summary('a', 2)],
    get: id => bytes(document(id, 2)), post: () => seen.promise});
  const store = new ReviewCenterStore(); await store.openShare('a', model); store.closeShare();
  model.pairing++; seen.resolve({review: {...summary('a'), owner_seen_at: '2026-12-12T09:00:00Z'}}); await tick();
  assert.equal(store.unreadTotal, 2); assert.equal(store.reviews[0].owner_seen_at, '');
});

test('summary rows never own Markdown after open, owner reply, or close', async () => {
  const {model} = owner({post: (_path, _method, body) => ({comment: {id: 'reply', parent_id: 'thread', body: body.body}})});
  const store = new ReviewCenterStore(); const bundle = await store.openShare('a', model);
  assert.equal(bundle.review.markdown, 'Full text: a'); assert.equal(Object.hasOwn(store.reviews[0], 'markdown'), false);
  await store.replyToComment('a', bundle.comments[0], 'A reply', 'internal', model);
  assert.equal(store.detail.review.markdown, 'Full text: a'); assert.equal(store.detail.comments.length, 2);
  store.closeShare(); assert.equal(store.detail, undefined);
  assert.equal(Object.hasOwn(store.reviews[0], 'markdown'), false); assert.equal(store.reviews[0].comment_count, 4);
});

test('a legal Go-escaped 4 MiB document and internal discussion open together above the create-request limit', async () => {
  // Go encoding/json escapes each '&' as six ASCII bytes, even with no images in the owner GET.
  const length = 4 * 1024 * 1024, prefix = '{"review":{"id":"a","markdown":"';
  const suffix = '"},"comments":[{"id":"c","body":"last comment","visibility":"internal"}],"events":[{"id":"e"}]}';
  const wire = Buffer.alloc(prefix.length + 6 * length + suffix.length);
  wire.write(prefix); wire.fill('\\u0026', prefix.length, prefix.length + 6 * length); wire.write(suffix, prefix.length + 6 * length);
  const {model} = owner({get(_id, limit) {
    assert.ok(limit <= 32 * 1024 * 1024, 'must keep a native read ceiling');
    if (wire.length > limit) throw new HttpFailure(0, 'response_too_large');
    return {data: wire.buffer};
  }});
  const store = new ReviewCenterStore(), bundle = await store.openShare('a', model);
  assert.equal(bundle?.review.markdown.length, length); assert.ok(bundle.review.markdown.endsWith('&'));
  assert.equal(bundle.comments[0].visibility, 'internal'); assert.equal(bundle.comments[0].body, 'last comment');
  assert.equal(bundle.events[0].id, 'e'); store.closeShare(); assert.equal(Object.hasOwn(store.reviews[0], 'markdown'), false);
});

test('6,300 full-length comments and their ledger survive the owner GET without dropping the tail', async () => {
  const count = 6300, body = 'x'.repeat(4000);
  const response = bytes({review: {...summary('a'), markdown: 'Discussion', comment_count: count},
    comments: Array.from({length: count}, (_, i) => ({id: 'c' + i, body, visibility: i % 2 ? 'internal' : 'public'})),
    events: [{id: 'first'}, {id: 'last'}], section_titles: {'sec-1': 'Discussion'}});
  assert.ok(response.data.byteLength > 24 * 1024 * 1024);
  const {model} = owner({get(_id, limit) {
    if (response.data.byteLength > limit) throw new HttpFailure(0, 'response_too_large');
    return response;
  }});
  const store = new ReviewCenterStore(), bundle = await store.openShare('a', model);
  assert.equal(bundle?.comments.length, count); assert.equal(bundle.comments[0].id, 'c0');
  assert.equal(bundle.comments.at(-1).body.length, 4000); assert.equal(bundle.comments.at(-1).id, 'c6299');
  assert.equal(bundle.comments.at(-1).visibility, 'internal'); assert.deepEqual(bundle.events.map(e => e.id), ['first', 'last']);
  assert.equal(bundle.section_titles['sec-1'], 'Discussion');
});

test('owner read denial and a bundle beyond the local read budget never turn cached/partial detail into a successful read', async () => {
  for (const [error, key] of [[new HttpFailure(0, 'response_too_large'), 'response_too_large'], [new HttpFailure(403, 'permission_denied'), 'review_share_error_forbidden']]) {
    let fail = false;
    const {model, calls} = owner({list: () => [summary('a')], get: id => { if (fail) throw error; return bytes(document(id)); }});
    const store = new ReviewCenterStore(); await store.openShare('a', model); fail = true;
    assert.equal(await store.openShare('a', model), undefined); assert.equal(store.detailError, key);
    assert.equal(store.detail, undefined, 'do not present an incomplete or denied owner view');
    assert.equal(store.reviews[0]?.id, 'a'); assert.equal(Object.hasOwn(store.reviews[0], 'markdown'), false);
    assert.ok(calls.every(([method, path]) => method === 'GET' && [base, base + '/a'].includes(path)));
  }
});
