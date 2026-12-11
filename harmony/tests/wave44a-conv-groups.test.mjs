import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { GROUP_COLORS, groupNameError, groupTagChoices, movedConversationTags, readConversationGroups, sidebarGroups } from '../entry/src/main/ets/core/ConversationGroups.ts';
import { preserveReorderedNavigationKeys, SIDEBAR_PAGES_MAX } from '../entry/src/main/ets/core/SidebarNavigation.ts';

const root = new URL('../entry/src/main/ets/', import.meta.url);
const source = path => readFileSync(new URL(path, root), 'utf8');

// Exercise the native renderer's projection and editor lifecycle with real ResourceRow objects on the host.
registerHooks({
  resolve(spec, context, next) {
    if (spec.startsWith('.') && context.parentURL?.includes('/main/ets/')) {
      for (const ext of ['.ets', '.ts']) {
        const url = new URL(spec + ext, context.parentURL);
        if (existsSync(url)) return { url: url.href, shortCircuit: true };
      }
    }
    return next(spec, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    let code = readFileSync(new URL(url), 'utf8');
    if (url.endsWith('/SidebarConversationGroups.ets')) {
      const projection = code.slice(code.indexOf('export class SidebarGroupList'), code.indexOf('@ComponentV2\nexport struct SidebarConversationGroups'));
      code = "import { Wire } from '../models/Wire';\nimport { allAssistantChatGroups, assistantSidebarChats, assistantChatSource } from '../models/AssistantRecentChats';\n" +
        "import { reconcileBoundRows } from '../models/RowBinding';\nimport { sidebarGroups, groupTagChoices } from '../core/ConversationGroups';\n" + projection;
    } else if (url.endsWith('/ConversationGroupEditorSheet.ets')) {
      const editor = code.slice(code.indexOf('export struct ConversationGroupEditorSheet'), code.indexOf('  private choiceLabel'));
      code = "import { groupNameError, nextGroupColor } from '../core/ConversationGroups';\n" +
        editor.replace('export struct', 'export class').replace(/@Monitor\([^)]*\)\s*/g, '') + '\n}';
    }
    code = code.replace(/@(ObservedV2|Trace|Require|Param|Local)\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(code), shortCircuit: true };
  }
});

const { ConversationGroupActions, ChatActionTarget, GroupEditorTarget } = await import('../entry/src/main/ets/models/AllChatActions.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { SidebarGroupList } = await import('../entry/src/main/ets/components/SidebarConversationGroups.ets');
const { ConversationGroupEditorSheet } = await import('../entry/src/main/ets/components/ConversationGroupEditorSheet.ets');
const { ScheduledChatOrigins } = await import('../entry/src/main/ets/models/AssistantRecentChats.ets');
const nextTurn = () => new Promise(done => setImmediate(done));
const group = (tag, color = 'blue') => ({ tag, color });
const one = group('One'), two = group('Two', 'green');

function chat(id, tags = [], fields = {}) {
  return ResourceRow.from({ session_id: id, machine_id: 'computer', title: id, tags, ...fields }, 'conversation');
}

async function fixture(rows = [chat('chat/1', ['note', 'One'])], profile = { conversation_groups: [one, two] }) {
  const state = { profile, calls: [], get: undefined, change: undefined, generation: 1, refreshes: 0 };
  const repo = {
    async call(path, method, body, _op, admit, _completed, acknowledged, _empty, _max, headers) {
      assert.ok(admit());
      assert.equal(headers['X-Persona-Manager'], client.profile.manager);
      if (method === 'GET') return state.get ? state.get() : structuredClone(state.profile);
      state.calls.push({ path, method, body });
      const result = state.change ? await state.change(path, body, admit) : path === '/api/v1/assistant/conversation-groups'
        ? (() => {
            const expected = JSON.stringify(body.expected_conversation_groups);
            const current = JSON.stringify(state.profile.conversation_groups || []);
            if (expected !== current) throw Object.assign(new Error('groups_changed'), { status: 409 });
            state.profile.conversation_groups = structuredClone(body.conversation_groups);
            return { ok: true, changed: true };
          })()
        : path === '/api/v1/assistant'
        ? (state.profile = structuredClone(body)) : { ok: true, changed: true };
      assert.equal(typeof acknowledged, 'function');
      if (!acknowledged(result)) throw Object.assign(new Error('result_unknown'), { resultUnknown: true });
      return result;
    }
  };
  const client = {
    profile: { id: 'group', manager: 'desk' }, connected: true, viewerRole: 'full', demo: false, features: [],
    sidebarConfig: JSON.stringify({ leaders: ['pinned'], background_supervisor: 'supervisor' }), mainId: 'main',
    mainMachineId: 'computer', conversations: rows, conversationOrder: [], assistantSettingsRevision: 0,
    scope: () => 'group/' + client.profile.manager, connectionGeneration: () => state.generation,
    owns: (gen, scope) => gen === state.generation && scope === client.scope(), repo: () => repo,
    refresh: async () => { state.refreshes++; }, operationBlocked: () => false
  };
  const actions = new ConversationGroupActions();
  actions.bind(client);
  await nextTurn();
  return { state, client, actions, owner: actions.owner, target: row => new ChatActionTarget(client, row) };
}

test('the current profile, explicit null and empty lists, and legacy filters have distinct capabilities', () => {
  assert.deepEqual(readConversationGroups({ conversation_groups: null, conversation_tag_filters: ['old'] }), { supported: true, groups: [] });
  assert.deepEqual(readConversationGroups({ conversation_groups: [], conversation_tag_filters: ['old'] }), { supported: true, groups: [] });
  const filters = [' tag0 ', 'tag0', '', ...Array.from({ length: 25 }, (_, i) => 'tag' + i)];
  const legacy = readConversationGroups({ conversation_tag_filters: filters });
  assert.equal(legacy.supported, false);
  assert.equal(legacy.groups.length, 20);
  assert.deepEqual(legacy.groups.slice(0, 9).map(g => g.color), ['blue', 'green', 'amber', 'orange', 'pink', 'purple', 'teal', 'gray', 'blue']);
  assert.deepEqual(readConversationGroups({ conversation_groups: [one, two] }).groups, [one, two]);
  assert.throws(() => readConversationGroups({ conversation_groups: [group('work', 'future')] }), /response_invalid/);
  assert.equal(groupNameError(' 🐈'.trim().repeat(32)), '');
  assert.equal(groupNameError('🐈'.repeat(33)), 'conversation_groups_too_long');
  const wire = readFileSync(new URL('../../server/internal/assistantwire/conversation_groups.go', import.meta.url), 'utf8');
  assert.equal(GROUP_COLORS.map(color => '"' + color + '"').join(', '), wire.match(/ConversationGroupColors = \[\]string\{([^}]+)\}/)[1]);
});

test('membership follows group order, moves preserve ordinary tags and never truncate a full chat', () => {
  const rows = [{ id: 1, tags: ['Two', 'One', 'note'] }, { id: 2, tags: ['other'] }];
  assert.deepEqual(sidebarGroups(rows, [one, two], row => row.tags).map(s => s.rows.map(r => r.id)), [[1], []]);
  assert.deepEqual(movedConversationTags(rows[0].tags, [one, two], 'Two'), ['Two', 'note']);
  assert.deepEqual(movedConversationTags(rows[0].tags, [one, two], ''), ['note']);
  assert.equal(movedConversationTags(Array.from({ length: 10 }, (_, i) => String(i)), [one], 'One'), undefined);
  const choices = groupTagChoices([['x', 'x'], ['x', 'One'], ['x'], ['__proto__']], [one], row => row, row => row.length === 2 && row[1] === 'x');
  assert.deepEqual(Object.fromEntries(choices.map(c => [c.tag, c.count])), { ['__proto__']: 1, x: 1 });
});

test('native sidebar groups all eligible chats before capping Recent and keeps permanent chats separate', async () => {
  const rows = ['main', 'pinned', 'supervisor', 'old', ...Array.from({ length: 8 }, (_, i) => 'plain' + i)].map(id =>
    chat(id, ['main', 'pinned', 'supervisor', 'old'].includes(id) ? ['Two', 'One'] : []));
  rows.push(chat('archived', ['One'], { archived: true }), chat('foreign', ['One'], { manager_id: 'other' }));
  const { client, actions } = await fixture(rows);
  client.conversationOrder = ['plain5', 'plain4', 'plain3', 'plain2', 'plain1', 'old'];
  const list = new SidebarGroupList();
  const history = new ScheduledChatOrigins([], []);
  const result = list.project(client, rows, history, actions, -1);
  assert.deepEqual(list.sections.map(s => s.rows.map(r => r.value.id)), [['old'], []]);
  assert.deepEqual(result.recent.map(row => row.id), client.conversationOrder.slice(0, 5));
  assert.deepEqual(result.directions.map(row => row.id), ['pinned']);
  const legacy = await fixture(rows, { conversation_tag_filters: ['Two', 'One'] });
  assert.equal(legacy.actions.editable(legacy.owner), false);
  list.project(legacy.client, rows, history, legacy.actions, -1);
  assert.deepEqual(list.sections[0].rows.map(r => r.value.id), ['old']);
});

test('derived segments distinguish origins, explicit continuations and earlier server titles', async () => {
  const rows = [chat('mine'), chat('channel', [], { origin: 'channel' }), chat('inbox', [], { origin: 'inbox' }),
    chat('spawn', [], { origin: 'spawned' }), chat('ext', [], { origin: 'extension' }),
    chat('continued', [], { continued_from: 'previous' }), chat('legacy', [], { title: '旧主对话 · 2' }),
    chat('timer', [], { origin: 'task', continued_from: 'old' }), chat('supervisor')];
  const { client, actions } = await fixture(rows, { conversation_groups: [] });
  const list = new SidebarGroupList(), history = new ScheduledChatOrigins([], []);
  const ids = filter => list.project(client, rows, history, actions, filter).recent.map(r => r.id).sort();
  assert.deepEqual(ids(0), ['channel', 'mine']);
  assert.deepEqual(ids(1), ['continued', 'legacy']);
  assert.deepEqual(ids(2), ['supervisor', 'timer']);
  assert.ok(ids(-1).includes('ext'));
});

test('a chat creates its group in one scoped PUT, can leave it, and protected or ambiguous targets cannot write', async () => {
  const rows = [chat('chat/1', ['note', 'One']), chat('main'), chat('pinned'), chat('supervisor')];
  const { actions, client, owner, state, target } = await fixture(rows);
  state.change = async (_path, body) => {
    if (body.color) state.profile.conversation_groups.push(group(body.group, body.color));
    return { ok: true, changed: true };
  };
  assert.equal(await actions.move(owner, target(rows[0]), ' New ', 'teal'), '');
  assert.deepEqual(state.calls[0], { path: '/api/v1/assistant/conversations/chat%2F1/group', method: 'PUT', body: { group: 'New', color: 'teal' } });
  assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'New']);
  assert.equal(await actions.move(owner, target(rows[0]), ''), '');
  assert.deepEqual(state.calls.at(-1).body, { group: '' });
  for (const row of rows.slice(1)) assert.equal(await actions.move(owner, target(row), 'One'), 'request_updated');
  client.conversations.push(chat('chat/1', [], { machine_id: 'another' }));
  assert.equal(await actions.move(owner, target(rows[0]), 'One'), 'request_updated');
  client.viewerRole = 'answer_only';
  assert.equal(await actions.ungroup(owner, 'One'), 'request_updated');
  assert.equal(state.calls.length, 2);
});

test('the last free group slot and the ten-tag limit reject without creating a phantom group', async () => {
  const row = chat('full-chat', Array.from({ length: 10 }, (_, i) => 'n' + i));
  const { actions, owner, state, target } = await fixture([row]);
  assert.equal(await actions.move(owner, target(row), 'New', 'pink'), 'conversation_groups_tags_full');
  state.profile = { conversation_groups: Array.from({ length: 20 }, (_, i) => group('g' + i)) };
  await actions.refresh(owner);
  assert.equal(await actions.create(owner, 'overflow', 'amber'), 'conversation_groups_full');
  assert.equal(await actions.move(owner, target(row), 'overflow', 'amber'), 'conversation_groups_full');
  assert.equal(state.calls.length, 0);
});

test('rename is atomic, reports duplicate and missing groups, and a malformed receipt is unknown', async () => {
  const { actions, owner, state, client } = await fixture();
  for (const [status, expected] of [[409, 'conversation_groups_name_taken'], [404, 'conversation_groups_missing']]) {
    state.change = () => { throw Object.assign(new Error('refused'), { status }); };
    assert.equal(await actions.rename(owner, 'One', 'Nouvelle'), expected);
    assert.deepEqual(state.calls.at(-1), { path: '/api/v1/assistant/conversation-groups/rename', method: 'POST', body: { from: 'One', to: 'Nouvelle' } });
    assert.deepEqual(actions.groups, [one, two]);
    assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'One']);
  }
  state.change = () => ({ ok: true, changed: 'yes' });
  assert.equal(await actions.rename(owner, 'One', 'Nouvelle'), 'result_unknown');
  state.change = () => ({ conversation_groups: [{ tag: 'One', color: 'future' }] });
  assert.equal(await actions.recolor(owner, 'One', 'pink'), 'result_unknown');
});

test('undo reinserts one group in the latest order while keeping concurrent additions', async () => {
  const { actions, owner, state, client } = await fixture();
  assert.equal(await actions.step(owner, 'Two', -1), '');
  assert.deepEqual(state.profile.conversation_groups, [two, one]);
  assert.equal(await actions.ungroup(owner, 'One'), '');
  assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'One']);
  state.profile.conversation_groups.push(group('Elsewhere', 'orange'));
  assert.equal(await actions.restore(owner, one, 1), '');
  assert.deepEqual(state.profile.conversation_groups, [two, one, group('Elsewhere', 'orange')]);
});

test('a superseded Undo read cannot overwrite another device’s newer group list', async () => {
  const { actions, owner, state } = await fixture([], { conversation_groups: [] });
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  let n = 0;
  state.get = () => (++n === 1 ? first : second).promise;
  const undo = actions.restore(owner, one, 0);
  const read = actions.refresh(owner);
  first.resolve({ conversation_groups: [] });
  assert.equal(await undo, 'request_updated');
  second.resolve({ conversation_groups: [two] });
  await read;
  assert.deepEqual(actions.groups, [two]);
  assert.deepEqual(state.calls, []);
});

test('pending writes serialize, preserve a newer row snapshot, and retire with their owner', async () => {
  const { actions, client, owner, state, target } = await fixture();
  const t = target(client.conversations[0]), ack = Promise.withResolvers();
  state.change = () => ack.promise;
  const moving = actions.move(owner, t, 'Two');
  assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'Two']);
  assert.equal(await actions.step(owner, 'Two', -1), 'request_updated');
  client.conversations = [chat('chat/1', ['added-elsewhere', 'Two'])];
  ack.resolve({ ok: true, changed: true });
  assert.equal(await moving, '');
  assert.deepEqual(actions.tags(client.conversations[0]), ['added-elsewhere', 'Two']);
  const delayed = Promise.withResolvers();
  state.change = () => delayed.promise;
  const rename = actions.rename(owner, 'One', 'New');
  state.generation++;
  actions.bind(client);
  delayed.resolve({ ok: true, changed: true });
  assert.equal(await rename, 'request_updated');
  assert.deepEqual(actions.groups, [one, two]);
  assert.equal(actions.busy, false);
});

test('editor keeps a refused draft across repeated submit and ignores a dismissed sheet’s late answer', async () => {
  const { actions, owner, state } = await fixture();
  const panel = new ConversationGroupEditorSheet();
  panel.actions = actions;
  panel.target = actions.editor = new GroupEditorTarget(owner, 'One');
  panel.aboutToAppear();
  panel.name = 'New';
  const ack = Promise.withResolvers();
  state.change = () => ack.promise;
  const saving = panel.submit();
  await panel.submit();
  ack.reject(Object.assign(new Error('occupied'), { status: 409 }));
  await saving;
  assert.equal(panel.error, 'conversation_groups_name_taken');
  assert.equal(panel.name, 'New');
  const delayed = Promise.withResolvers();
  state.change = () => delayed.promise;
  const pending = panel.submit();
  panel.aboutToDisappear();
  const replacement = actions.editor = new GroupEditorTarget(owner, 'Two');
  delayed.resolve({ ok: true, changed: true });
  await pending;
  assert.equal(actions.editor, replacement);
});

test('the organizer preserves disabled slots while reserving capacity for every available page', () => {
  assert.deepEqual(preserveReorderedNavigationKeys(['a', 'hidden', 'b', 'hidden'], ['b', 'a', 'new']), ['b', 'hidden', 'a', 'new']);
  const stored = Array.from({ length: SIDEBAR_PAGES_MAX }, (_, i) => 'plugin' + i);
  const output = preserveReorderedNavigationKeys(stored, ['mine', 'other']);
  assert.deepEqual(output, stored.slice(0, -2).concat(['mine', 'other']));
  assert.match(source('components/NavigationOrderSheet.ets'), /preserveReorderedNavigationKeys\(normalizeNavigationOrderList\(prev.order\), reordered\)/);
});

test('both shell layouts mount the same sections, and all four locales include labels for the complete palette', () => {
  const shell = source('pages/Index.ets'), sidebar = source('components/SidebarConversationGroups.ets');
  assert.ok(shell.split('\n').length < 7450);
  assert.match(shell, /this\.sidebarChats\(true\)/);
  assert.match(shell, /this\.sidebarChats\(false\)/);
  assert.match(shell, /ConversationGroupEditorSheet\(\{ actions: this\.conversationGroupActions/);
  assert.match(sidebar, /Rect\(\)\.width\(2\)/);
  const used = new Set([...((shell + sidebar + source('components/ConversationGroupEditorSheet.ets') + source('models/AllChatActions.ets') +
    source('core/ConversationGroups.ts')).matchAll(/'(conversation_groups_[a-z_]+)'/g))].map(match => match[1]).filter(key => !key.endsWith('_')));
  for (const color of GROUP_COLORS) used.add('conversation_groups_color_' + color);
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const { string } = JSON.parse(readFileSync(new URL('../resources/' + locale + '/element/wave44a_conv_groups.json', root)));
    assert.deepEqual(new Set(string.map(entry => entry.name)), used);
    assert.ok(string.every(entry => entry.value.trim()));
  }
});

test('a stale whole-list edit reloads the server order without overwriting a remote group', async () => {
  const { actions, owner, state } = await fixture();
  state.profile = { conversation_groups: [two, one, group('Added elsewhere', 'purple')] };
  assert.equal(await actions.step(owner, 'One', 1), 'request_updated');
  await nextTurn();
  assert.equal(state.calls.length, 1);
  assert.deepEqual(actions.groups, state.profile.conversation_groups);
});
