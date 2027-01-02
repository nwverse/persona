import { test } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { startCore, wire } from './host.mjs';
import { localStoreDatabase } from '../support/local-store-sqlite.mjs';
import { resolveArkTSImport } from '../support/arkts-import.mjs';
import { CoreStorageDriver, registerStorageCoreFactory, executeStorageBatch } from '../../entry/src/main/ets/core/CoreStorageDriver.ts';

import { stopClientTimers } from '../support/test-resources.mjs';

const { ClientModel } = await import('../../entry/src/main/ets/models/ClientModel.ets');
const { ChatDraftStore } = await import('../../entry/src/main/ets/models/ChatDraftStore.ets');
const { HubProfile, ResourceRow } = await import('../../entry/src/main/ets/models/Wire.ets');
registerHooks({resolve(specifier, context, next) {
  if (specifier === './HubRepository') return {url:'data:text/javascript,export class HubRepository {} export const segment = encodeURIComponent', shortCircuit:true};
  if (specifier.startsWith('@kit.')) return {url:'client-boundary:' + specifier, shortCircuit:true};
  if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
  return next(specifier, context);
}});
const { TranscriptModel } = await import('../../entry/src/main/ets/models/TranscriptModel.ets');
const { packTranscriptCaches } = await import('../../entry/src/main/ets/core/TranscriptCache.ts');
const scope = JSON.stringify(['hub', 'work']);
const target = JSON.stringify([scope, 'session', 'm', 's']);
const launchKey = 'snapshot:' + scope;
const chatKey = 'transcript:' + target;
const raw = '{ "id":"original", "id":false, "seq":2, "role":"assistant", "kind":"text" }';
const launch = '{"sessions":[{"id":"one","id":"next"}],"conversations":[],"heldActions":[]}';
const snapshot = items => ({items, history:'history', covered:2, loadedOnce:true, hasMore:false});

function sandbox(t) {
  const cacheDir = mkdtempSync(join(tmpdir(), 'storage-adapter-'));
  const actions = [], handles = new Set(), problems = [];
  const create = () => {
    const rust = startCore();
    const opening = rust.coreConfig().then(config => rust.coreCreate(config));
    handles.add(rust);
    return {
      async execute(batch) {
        const id = await opening;
        return executeStorageBatch({
          dispatch(action) {
            actions.push(action);
            return rust.coreDispatch(id, wire.encodeAction(action));
          },
          async flush(timeout) {
            const settled = await rust.coreFlush(id, timeout);
            problems.push(...rust.takeCallbacks(id).filter(cb => cb.kind === 'effect'));
            return settled;
          },
          async drain(chat) { return wire.decodeChatPatch(await rust.coreDrain(id, chat)); },
          async drainLaunch(scope) { return wire.decodeLaunchPatch(await rust.coreDrainLaunch(id, scope)); },
        }, batch);
      },
      async close() {
        await rust.coreClose(await opening);
        await rust.end();
        handles.delete(rust);
      },
    };
  };
  registerStorageCoreFactory(create, async path => rmSync(path, {recursive:true, force:true}));
  t.after(() => {
    registerStorageCoreFactory(null, null);
    rmSync(cacheDir, {recursive:true, force:true});
    for (const child of handles) child.kill();
    assert.equal(handles.size, 0, 'all native handles closed');
    assert.deepEqual(problems, [], 'storage must not drive transport or reject a batch');
  });
  return { cacheDir, actions, handles, path: () => actions.find(a => a.kind === 'add_scope').path };
}

const restore = (driver, key) => driver.restore(key, 'legacy:1:0', () => true);

test('real worker: close, restart and restore the exact launch and committed tail bytes; 6 MiB drops the image once', async t => {
  const env = sandbox(t);
  const first = new CoreStorageDriver(env.cacheDir);
  const image = JSON.stringify({id:'image', seq:1, role:'user', kind:'image', image:{data:'x'.repeat(6 * 1024 * 1024)}});
  await first.save(launchKey, launch);
  await first.save(chatKey, '', snapshot('[' + image + ',' + raw + ']'));
  await first.close();
  const dir = env.path();
  const chats = join(dir, 'chats');
  const file = join(chats, readdirSync(chats).find(name => name.endsWith('.bin')));
  assert.ok(readFileSync(file).length < 1024);
  const second = new CoreStorageDriver(env.cacheDir);
  try {
    assert.equal(await restore(second, launchKey), launch);
    const result = await restore(second, chatKey);
    assert.ok(result.startsWith('{"items":[' + raw + '],'));
    assert.equal(JSON.parse(result).covered, 2);
    await second.save(chatKey, '', snapshot('[{"id":"kept","seq":1,"kind":"text"},' + raw + ']'), 1);
    const committed = JSON.parse(await restore(second, chatKey));
    assert.deepEqual(committed.items.map(item => item.id), ['kept']);
    assert.equal(committed.covered, 1);
    await second.invalidate(chatKey);
    assert.equal(await restore(second, chatKey), '');
    assert.equal(existsSync(file), false);
    assert.equal(await restore(second, launchKey), launch);
  } finally { await second.close(); }
});

test('real LocalStore, roster transaction and TranscriptModel read files before network; damaged files fall back to SQLite', async t => {
  const open = localStoreDatabase(t), env = sandbox(t);
  const first = await open('restore.db', env);
  const roster = new ChatDraftStore(first);
  const row = Object.assign(new ResourceRow('s', 'private title', 'session'), {machine:'m', session:'s'});
  const item = {id:'a', seq:1, kind:'text', role:'user', text:'secret body'};
  const page = {items:[item], history:'epoch', to_seq:1, has_more:false};
  const repo = {transport:{send() {}}, async call() {return page;}};
  const packer = TranscriptModel.snapshotPacker;
  t.after(() => { TranscriptModel.snapshotPacker = packer; });
  TranscriptModel.snapshotPacker = async (state, includeTail) => {
    assert.equal(includeTail, true);
    return packTranscriptCaches(state);
  };
  const model = new TranscriptModel(row, repo, first, target, () => {}, assert.fail);
  await roster.saveSessionSnapshot(scope, [row], [], [], () => true, '{"conversation_pins_supported":true}');
  await model.open();
  await model.close();
  const rosterText = await first.get(launchKey), tailText = await first.get(chatKey);
  assert.doesNotMatch(rosterText, /conversation_pins_supported/);
  assert.equal(existsSync(join(env.path(), 'snapshot.bin')), false, 'launch still throttled');
  const lifecycle = new ClientModel(first);
  t.after(() => stopClientTimers(lifecycle));
  await lifecycle.flushBackgroundCallbacks();
  assert.ok(existsSync(join(env.path(), 'snapshot.bin')));
  await first.close();
  assert.equal(env.handles.size, 0);
  const second = await open('restore.db', env);
  try {
    const original = second.get.bind(second);
    const misses = [];
    second.get = async key => { misses.push(key); return original(key); };
    assert.equal(await new ChatDraftStore(second).readSessionSnapshot(scope), rosterText);
    const client = new ClientModel(second);
    t.after(() => stopClientTimers(client));
    client.profile = Object.assign(new HubProfile('hub'), {manager:'work'});
    client.selected = row;
    await client.restoreSnapshot(client.connectionGeneration(), scope);
    assert.equal(client.sessions[0].title, row.title);
    const preview = [];
    client.publishTranscript = rows => preview.push(rows[0].id);
    await client.restoreCachedTranscript(row);
    assert.deepEqual(preview, ['a']);
    const published = [];
    const offline = new TranscriptModel(row, {transport:repo.transport, async call() {
      published.push('network'); return {...page, fallback:true};
    }}, second, target, rows => published.push(rows[0]?.id), assert.fail, undefined, undefined, true, {autoRetry:false});
    await offline.open();
    await offline.close();
    assert.deepEqual(published.slice(0, 2), ['a', 'network']);
    assert.deepEqual(misses, [], 'no fallback reads on a matching native hit');
    assert.ok(env.actions.some(a => a.kind === 'open_chat_stored'));
    assert.ok(env.actions.some(a => a.kind === 'restore_launch'));
    const chats = join(env.path(), 'chats');
    const files = [join(chats, readdirSync(chats)[0]), join(env.path(), 'snapshot.bin')];
    for (const file of files) {
      const bytes = readFileSync(file); bytes[bytes.length - 1] ^= 1; writeFileSync(file, bytes);
    }
    const warnings = [];
    t.mock.method(console, 'warn', message => warnings.push(message));
    assert.equal(await second.readCached(chatKey, 'legacy:1:0'), tailText);
    assert.equal(await new ChatDraftStore(second).readSessionSnapshot(scope), rosterText);
    assert.deepEqual(misses, [chatKey, launchKey]);
    assert.ok(files.every(file => existsSync(file + '.corrupt-1')));
    assert.equal(warnings.length, 2);
    assert.doesNotMatch(warnings.join(' '), /private|secret|\/|hub|epoch/);
  } finally { await second.close(); }
});

test('profile retirement cancels pending launches, erases inactive managers and fences old writers across handles', async t => {
  const open = localStoreDatabase(t), env = sandbox(t);
  const a = await open('purge.db', env), b = await open('purge.db', env);
  const peer = 'snapshot:' + JSON.stringify(['hub-2', 'work']);
  const epoch = a.revision(launchKey);
  await a.put(launchKey, launch);
  await b.put(peer, launch);
  await a.flushCoreStorage();
  await a.close();
  assert.equal(env.handles.size, 1);
  await b.put(launchKey, '{}');
  assert.equal(await b.readCached(launchKey), '{}', 'the delayed file cannot resurrect the old list');
  await b.purgeHub('hub');
  assert.ok(env.actions.some(a => a.kind === 'remove_scope' && a.id === scope));
  assert.equal(existsSync(env.path()), false);
  b.allowHub('hub');
  await assert.rejects(b.put(launchKey, launch, epoch), /scope_retired/);
  assert.equal(await b.readCached(launchKey), '');
  assert.equal(await b.readCached(peer), launch);
  await b.close();
  const c = await open('purge.db', env);
  await c.purgeHub('hub-2');
  assert.equal(existsSync(env.actions.find(a => a.kind === 'add_scope' && a.id !== scope).path), false);
  await c.close();
});

test('failed worker joins defer cleanup across LocalStore lifetimes and do not acknowledge an unpair', async t => {
  const open = localStoreDatabase(t), env = sandbox(t);
  const events = [];
  let busy = true;
  registerStorageCoreFactory(() => ({
    async execute() {return '';},
    async close() { if (busy) throw Error('busy'); events.push('joined'); },
  }), async () => {events.push('erased');});
  const a = await open('retry.db', env);
  await a.put(launchKey, launch);
  await a.close();
  await assert.rejects(a.purgeHub('hub'), /storage_close/);
  a.allowHub('hub');
  assert.equal(a.accepts(launchKey, a.revision(launchKey)), false, 'purge is still pending');
  assert.deepEqual(events, []);
  busy = false;
  const b = await open('retry.db', env);
  assert.equal(await b.get(launchKey), '');
  assert.deepEqual(events, ['joined', 'erased']);
  assert.equal(b.accepts(launchKey, b.revision(launchKey)), true);
  await b.close();
});

test('an unopened handle retires the live peer worker before acknowledging deletion', async t => {
  const open = localStoreDatabase(t), env = sandbox(t);
  const active = await open('shared.db', env);
  await active.put(launchKey, launch);
  const detached = new active.constructor('shared.db');
  await detached.purgeHub('hub');
  await active.close();
  assert.equal(existsSync(env.path()), false);
  assert.ok(env.actions.some(action => action.kind === 'remove_scope' && action.id === scope));
  assert.equal(env.handles.size, 0);
});

test('last-window close and forget cannot recreate a retired file in either enqueue order', async t => {
  const open = localStoreDatabase(t), env = sandbox(t);
  for (const closeFirst of [true, false]) {
    const local = await open(`race-${closeFirst}.db`, env);
    await local.put(launchKey, launch);
    const dir = env.actions.findLast(a => a.kind === 'add_scope').path;
    const close = () => local.close(), forget = () => local.purgeHub('hub');
    await Promise.all(closeFirst ? [close(), forget()] : [forget(), close()]);
    assert.equal(env.handles.size, 0);
    assert.equal(existsSync(dir), false, `close first: ${closeFirst}`);
  }
});

test('missing or throwing native bindings preserve the real TypeScript cache path', async t => {
  const open = localStoreDatabase(t), env = sandbox(t);
  const warnings = [];
  t.mock.method(console, 'warn', message => warnings.push(message));
  for (const create of [null, () => {throw Error('private failure');}]) {
    registerStorageCoreFactory(create, null);
    const local = await open('fallback.db', env);
    await local.put(launchKey, launch);
    await local.put(chatKey, 'ts-cache');
    assert.equal(await local.readCached(launchKey), launch);
    assert.equal(await local.readCached(chatKey), 'ts-cache');
    await local.close();
  }
  assert.equal(warnings.length, 2);
  assert.doesNotMatch(warnings.join(' '), /private|sensitive|hub|work/);
});

const corruptFaults = {
  magic(bytes) { const copy = Buffer.from(bytes); copy[0] ^= 1; return copy; },
  crc(bytes) { const copy = Buffer.from(bytes); copy[9] ^= 1; return copy; },
  truncated(bytes) { return Buffer.from(bytes.subarray(0, 5)); },
};

function chatCacheFile(dir) {
  const chats = join(dir, 'chats');
  const names = readdirSync(chats).filter(name => name.endsWith('.bin'));
  assert.equal(names.length, 1, 'one chat cache file');
  return join(chats, names[0]);
}

function installSnapshotPacker(t) {
  const packer = TranscriptModel.snapshotPacker;
  t.after(() => { TranscriptModel.snapshotPacker = packer; });
  TranscriptModel.snapshotPacker = async (state, includeTail) => {
    assert.equal(includeTail, true);
    return packTranscriptCaches(state);
  };
}

async function seedCoreFiles(open, name, env) {
  const store = await open(name, env);
  const row = Object.assign(new ResourceRow('s', 'private title', 'session'), {machine:'m', session:'s'});
  const page = {items:[{id:'a', seq:1, kind:'text', role:'user', text:'secret body'}], history:'epoch', to_seq:1, has_more:false};
  const repo = {transport:{send() {}}, async call() {return page;}};
  await new ChatDraftStore(store).saveSessionSnapshot(scope, [row], [], [], () => true, '{"conversation_pins_supported":true}');
  const model = new TranscriptModel(row, repo, store, target, () => {}, assert.fail);
  await model.open();
  await model.close();
  const rosterText = await store.get(launchKey), tailText = await store.get(chatKey);
  assert.doesNotMatch(rosterText, /conversation_pins_supported/);
  await store.flushCoreStorage();
  const dir = env.path();
  await store.close();
  assert.equal(env.handles.size, 0, 'seeded worker closed');
  assert.ok(existsSync(join(dir, 'manifest.json')));
  assert.ok(existsSync(join(dir, 'snapshot.bin')));
  assert.ok(existsSync(chatCacheFile(dir)));
  return {row, dir, rosterText, tailText};
}

test('damaged launch and chat cache files are quarantined, fall back to SQLite and recover on the next write', async t => {
  const open = localStoreDatabase(t);
  installSnapshotPacker(t);
  const warnings = [];
  t.mock.method(console, 'warn', message => warnings.push(message));
  for (const cache of ['launch', 'chat']) {
    for (const fault of ['magic', 'crc', 'truncated']) {
      const env = sandbox(t);
      const name = `fault-${cache}-${fault}.db`;
      const { row, dir, rosterText, tailText } = await seedCoreFiles(open, name, env);
      const launchFile = join(dir, 'snapshot.bin');
      const chatFile = chatCacheFile(dir);
      const file = cache === 'launch' ? launchFile : chatFile;
      const damaged = corruptFaults[fault](readFileSync(file));
      writeFileSync(file, damaged);
      const second = await open(name, env);
      let recovered;
      try {
        const original = second.get.bind(second);
        const misses = [];
        second.get = async key => { misses.push(key); return original(key); };
        const start = warnings.length;
        if (cache === 'launch') {
          assert.equal(await new ChatDraftStore(second).readSessionSnapshot(scope), rosterText);
          assert.equal(await second.readCached(chatKey, 'legacy:1:0'), tailText);
          assert.deepEqual(misses, [launchKey]);
        } else {
          assert.equal(await second.readCached(chatKey, 'legacy:1:0'), tailText);
          assert.equal(await new ChatDraftStore(second).readSessionSnapshot(scope), rosterText);
          assert.deepEqual(misses, [chatKey]);
        }
        assert.equal(warnings.length - start, 1, `${cache}/${fault}: one diagnostic`);
        assert.doesNotMatch(warnings.slice(start).join(' '), /private|secret|\/|hub|epoch|recovered|fresh/);
        assert.equal(existsSync(file), false, `${cache}/${fault}: target quarantined`);
        const quarantine = file + '.corrupt-1';
        assert.deepEqual(readFileSync(quarantine), damaged, `${cache}/${fault}: quarantine preserves bytes`);
        if (cache === 'launch') {
          const nextRow = Object.assign(new ResourceRow('r', 'recovered title', 'session'), {machine:'m', session:'r'});
          await new ChatDraftStore(second).saveSessionSnapshot(scope, [nextRow], [], [], () => true);
          await second.flushCoreStorage();
          recovered = await second.get(launchKey);
        } else {
          const nextPage = {items:[{id:'b', seq:1, kind:'text', role:'user', text:'recovered body'}], history:'fresh', to_seq:1, has_more:false};
          const repo = {transport:{send() {}}, async call() {return nextPage;}};
          const model = new TranscriptModel(row, repo, second, target, () => {}, assert.fail);
          await model.open();
          await model.close();
          await second.flushCoreStorage();
          recovered = await second.get(chatKey);
        }
        assert.equal(existsSync(quarantine), false, `${cache}/${fault}: quarantine removed`);
        assert.ok(existsSync(file), `${cache}/${fault}: target rewritten`);
        assert.equal(readFileSync(file).subarray(0, 8).toString(), 'PCACHE01');
        assert.ok(existsSync(cache === 'launch' ? chatFile : launchFile), `${cache}/${fault}: other file kept`);
        assert.doesNotMatch(warnings.slice(start).join(' '), /private|secret|\/|hub|epoch|recovered|fresh/);
      } finally { await second.close(); }
      const third = await open(name, env);
      try {
        const original = third.get.bind(third);
        const misses = [];
        third.get = async key => { misses.push(key); return original(key); };
        if (cache === 'launch') {
          assert.equal(await new ChatDraftStore(third).readSessionSnapshot(scope), recovered);
          assert.equal(await third.readCached(chatKey, 'legacy:1:0'), tailText);
        } else {
          assert.equal(await third.readCached(chatKey, 'legacy:1:0'), recovered);
          assert.equal(await new ChatDraftStore(third).readSessionSnapshot(scope), rosterText);
        }
        assert.deepEqual(misses, [], `${cache}/${fault}: cold read uses core files`);
      } finally { await third.close(); }
      assert.equal(env.handles.size, 0, `${cache}/${fault}: handles released`);
    }
  }
});

test('newer manifest envelope and content versions are refused without rewriting files and keep SQLite reads intact', async t => {
  const open = localStoreDatabase(t);
  installSnapshotPacker(t);
  for (const field of ['envelope_version', 'content_version']) {
    const env = sandbox(t);
    const name = `manifest-${field}.db`;
    const { row, dir, rosterText, tailText } = await seedCoreFiles(open, name, env);
    const manifest = join(dir, 'manifest.json');
    const launchFile = join(dir, 'snapshot.bin');
    const chatFile = chatCacheFile(dir);
    const parsed = JSON.parse(readFileSync(manifest, 'utf8'));
    assert.equal(parsed.scope, scope);
    assert.equal(parsed.envelope_version, 1);
    assert.equal(parsed.content_version, 1);
    assert.equal(typeof parsed.created_by, 'string');
    const original = readFileSync(manifest, 'utf8');
    assert.ok(original.includes(`"${field}":1`));
    writeFileSync(manifest, original.replace(`"${field}":1`, `"${field}":2`));
    const manifestBytes = readFileSync(manifest);
    const launchBytes = readFileSync(launchFile);
    const chatBytes = readFileSync(chatFile);
    const entries = readdirSync(dir).sort();
    const chatEntries = readdirSync(join(dir, 'chats')).sort();
    const second = await open(name, env);
    try {
      const originalGet = second.get.bind(second);
      const misses = [];
      second.get = async key => { misses.push(key); return originalGet(key); };
      assert.equal(await new ChatDraftStore(second).readSessionSnapshot(scope), rosterText);
      assert.equal(await second.readCached(chatKey, 'legacy:1:0'), tailText);
      assert.deepEqual(misses, [launchKey, chatKey]);
      const nextRow = Object.assign(new ResourceRow('r', 'newer title', 'session'), {machine:'m', session:'r'});
      await new ChatDraftStore(second).saveSessionSnapshot(scope, [nextRow], [], [], () => true);
      const nextPage = {items:[{id:'b', seq:1, kind:'text', role:'user', text:'newer body'}], history:'fresh', to_seq:1, has_more:false};
      const repo = {transport:{send() {}}, async call() {return nextPage;}};
      const model = new TranscriptModel(row, repo, second, target, () => {}, assert.fail);
      await model.open();
      await model.close();
      await second.flushCoreStorage();
    } finally { await second.close(); }
    assert.deepEqual(readFileSync(manifest), manifestBytes);
    assert.deepEqual(readFileSync(launchFile), launchBytes);
    assert.deepEqual(readFileSync(chatFile), chatBytes);
    assert.deepEqual(readdirSync(dir).sort(), entries);
    assert.deepEqual(readdirSync(join(dir, 'chats')).sort(), chatEntries);
    assert.equal(existsSync(launchFile + '.corrupt-1'), false);
    assert.equal(existsSync(chatFile + '.corrupt-1'), false);
    assert.equal(env.handles.size, 0, `${field}: handles released`);
  }
});

test('interrupted temporary files are removed while committed files and unrelated temporaries remain intact', async t => {
  const open = localStoreDatabase(t);
  installSnapshotPacker(t);
  const env = sandbox(t);
  const name = 'temps.db';
  const { dir, rosterText, tailText } = await seedCoreFiles(open, name, env);
  const manifest = join(dir, 'manifest.json');
  const launchFile = join(dir, 'snapshot.bin');
  const chatFile = chatCacheFile(dir);
  const manifestBytes = readFileSync(manifest);
  const launchBytes = readFileSync(launchFile);
  const chatBytes = readFileSync(chatFile);
  const temps = [join(dir, 'manifest.json.tmp'), join(dir, 'snapshot.bin.tmp'), chatFile + '.tmp'];
  for (const file of temps) writeFileSync(file, 'partial');
  const unrelated = [join(dir, 'other.tmp'), join(dir, 'chats', 'unrelated.tmp')];
  unrelated.forEach((file, index) => writeFileSync(file, `keep-${index}`));
  const second = await open(name, env);
  try {
    const original = second.get.bind(second);
    const misses = [];
    second.get = async key => { misses.push(key); return original(key); };
    assert.equal(await new ChatDraftStore(second).readSessionSnapshot(scope), rosterText);
    assert.equal(await second.readCached(chatKey, 'legacy:1:0'), tailText);
    assert.deepEqual(misses, []);
    assert.ok(env.actions.some(action => action.kind === 'restore_launch'));
    assert.ok(env.actions.some(action => action.kind === 'open_chat_stored'));
  } finally { await second.close(); }
  for (const file of temps) assert.equal(existsSync(file), false, `${file} removed`);
  unrelated.forEach((file, index) => assert.equal(readFileSync(file, 'utf8'), `keep-${index}`));
  assert.deepEqual(readFileSync(manifest), manifestBytes);
  assert.deepEqual(readFileSync(launchFile), launchBytes);
  assert.deepEqual(readFileSync(chatFile), chatBytes);
  assert.equal(env.handles.size, 0, 'handles released');
});
