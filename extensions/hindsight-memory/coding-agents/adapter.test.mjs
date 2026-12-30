import test from 'node:test'
import assert from 'node:assert/strict'
import { adapter } from './adapter.mjs'
import { transcript } from './official.mjs'

const config = {
  enabled: true, trial: '123456789abcde', shared_project: 'work', owner_conversation: 'root',
  since: '2026-01-01T00:00:00Z', endpoint: 'http://127.0.0.1:1',
}
const list = { id: 'root', origin: 'user', project: 'work', updated: config.since }
const query = { contribution: 'hindsight-memory', caller_scene: 'owner_leader', projects: ['work'] }
const tool = { contribution: 'hindsightmemory_reflect', conversation_id: 'root', args: { query: 'why' } }
const first = { seq: 1, role: 'user', origin: 'human_direct', sender_kind: 'human', text: 'remember blue', at: config.since }
const reply = { seq: 3, role: 'assistant', text: 'blue', at: config.since }

function fixture(row = list, message = first) {
  const calls = []
  const writes = []
  const hub = {
    async call(method, p) {
      calls.push(method)
      assert.equal(p.since, config.since)
      if (method === 'assistant.conversations') {
        assert.equal(p.include_archived, true)
        return p.offset ? { items: [row] } : { items: [], next_offset: 1 }
      }
      assert.equal(method, 'assistant.messages')
      assert.equal(p.id, 'root')
      return p.after_seq === 1 ? { messages: [reply] } : { messages: [message], next_seq: 1 }
    },
  }
  const api = {
    async retain(messages) { writes.push(transcript(messages)) },
    async context(q) { return q || 'standing' },
    async reflect(q) { return q },
  }
  return { calls, writes, api, hub, plugin: adapter(config, hub, 'data', async () => api) }
}

test('disabled or missing scope does not start', () => {
  for (const patch of [{ enabled: false }, { shared_project: '' }, { owner_conversation: '' },
    { since: '' }, { endpoint: 'https://example.com' }, { trial: '../unsafe' }]) {
    assert.equal(adapter({ ...config, ...patch }, {}, 'data'), undefined)
  }
})

test('personal projects and group origins cannot read or write', async () => {
  for (const patch of [{ project: 'personal' }, { project: '' }, { space: 'private' }, { main: true },
    { origin: 'channel' }, { origin: 'lark_agent' }, { origin: 'task' }, { origin: undefined }, { id: 'other' }]) {
    const { plugin, calls } = fixture({ ...list, ...patch })
    await plugin.sync()
    assert.ok(!calls.includes('assistant.messages'))
    assert.deepEqual((await plugin.memory('entries', query)).entries, [])
    assert.equal((await plugin.tool('call', tool)).text, '')
  }
  for (const origin of ['channel_human', 'channel_bot', 'assistant_event', 'a2a_relay', 'cron']) {
    const { plugin, writes } = fixture(list, { ...first, origin })
    await plugin.sync()
    assert.equal(writes.length, 0)
  }
})

test('scoped contexts and active tool reject different callers', async () => {
  const { plugin } = fixture()
  const entries = async p => (await plugin.memory('entries', { ...query, ...p })).entries
  for (const patch of [{ projects: [] }, { projects: ['other'] }, { caller_scene: 'outward' }, { space: 'guest' }]) {
    assert.deepEqual(await entries(patch), [])
  }
  assert.equal((await entries({}))[0].standing, true)
  assert.equal((await entries({ query: 'why' }))[0].text, 'why')
  assert.equal((await plugin.tool('call', { ...tool, conversation_id: 'other' })).text, '')
  assert.equal((await plugin.tool('call', tool)).text, 'why')
})

test('retry reads complete pages and skips unchanged snapshots', async () => {
  const { api, plugin, writes } = fixture()
  const retain = api.retain
  api.retain = async () => { throw Error('offline') }
  await assert.rejects(plugin.sync(), /offline/)
  api.retain = retain
  await plugin.sync()
  await plugin.sync()
  assert.deepEqual(writes, [transcript([first, reply])])
  assert.throws(() => transcript([{ ...reply, role: 'system' }]))
})

test('binding changed during pagination cancels retain', async () => {
  const row = { ...list }
  const { hub, plugin, writes } = fixture(row)
  const call = hub.call
  hub.call = async (method, p) => {
    if (method === 'assistant.messages') row.project = 'personal'
    return call(method, p)
  }
  await plugin.sync()
  assert.equal(writes.length, 0)
})

test('skip unverified messages without dropping verified turns', async () => {
  const { plugin, hub, writes } = fixture()
  const call = hub.call
  hub.call = async (method, p) => {
    const page = await call(method, p)
    if (p.after_seq === 1) page.messages = [
      { ...first, seq: 2, origin: 'channel_human' }, reply,
      { ...first, seq: 4, origin: undefined }, { ...first, seq: 5, sender_kind: undefined },
      { ...first, seq: 6, text: 'next' },
    ]
    return page
  }
  await plugin.sync()
  assert.deepEqual(writes, [transcript([first, reply, { ...first, text: 'next' }])])
})

test('scoped memory acknowledges only the bound dataset and owner', async () => {
  const { plugin } = fixture()
  const request = {
    ...query, contract_version: 2, dataset_id: config.trial, scope: 'owner', space: 'main',
    visibility: 'private', project: 'work', query: 'why',
  }
  const page = await plugin.memory('entries', request)
  assert.equal(page.contract_version, 2)
  assert.equal(page.dataset_id, config.trial)
  assert.equal(page.entries[0].text, 'why')
  for (const patch of [{ dataset_id: 'other' }, { project: 'other' }, { scope: 'worker' }, { visibility: 'shared' }]) {
    assert.deepEqual((await plugin.memory('entries', { ...request, ...patch })).entries, [])
  }
})

test('a truncated reply preserves available text and adjacent turns', async () => {
  const { plugin, hub, writes } = fixture()
  const call = hub.call
  hub.call = async (method, p) => {
    const page = await call(method, p)
    if (p.after_seq === 1) page.messages = [{ ...reply, truncated: true }, { ...first, seq: 4, text: 'continue' }]
    return page
  }
  await plugin.sync()
  assert.deepEqual(writes[0].trim().split('\n').map(line => JSON.parse(line).message.content),
    [first.text, reply.text, 'continue'])
})
