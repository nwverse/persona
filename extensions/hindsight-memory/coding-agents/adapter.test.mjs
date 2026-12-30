import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtemp, readFile, readdir, rm } from 'node:fs/promises'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { adapter } from './adapter.mjs'
import { mask, official, transcript } from './official.mjs'

const config = {
  enabled: true, trial: '123456789abcde', shared_project: 'work', owner_conversation: 'root',
  since: '2026-01-01T00:00:00Z', endpoint: 'http://127.0.0.1:1',
}
const list = { id: 'root', origin: 'user', project: 'work', updated: config.since }
const query = { contribution: 'hindsight-memory', caller_scene: 'owner_leader', projects: ['work'] }
const tool = { contribution: 'hindsightmemory_reflect', conversation_id: 'root', args: { query: 'why' } }
const first = { seq: 1, role: 'user', text: 'remember blue', at: config.since }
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

test('redact credentials and phones before official input', () => {
  const key = 'sk-' + 'synthetic'.repeat(3)
  const phone = '138' + '1234' + '5678'
  for (const secret of [key, 'api_key="test value"', 'authorization: Bearer sample', 'password=example',
    '-----BEGIN PRIVATE KEY-----\nexample\n-----END PRIVATE KEY-----']) {
    assert.equal(mask('a ' + secret + ' b'), 'a [key] b')
  }
  for (const number of [phone, '+86' + phone, '(415) 555-0142']) assert.equal(mask(number), '[phone]')
  const clean = 'task-123456789 and token usage 19000012345678901'
  assert.equal(mask(clean), clean)
  const raw = transcript([first, reply].map(m => ({ ...m, text: key + ' ' + phone })), mask)
  assert.ok(!raw.includes(key) && !raw.includes(phone))
})

test('offline official hook leaves only masked input and reports failure', async t => {
  const data = await mkdtemp(join(tmpdir(), 'trial-'))
  t.after(() => rm(data, { recursive: true, force: true }))
  const api = await official({ ...config, mask_channels: ['conversation'], data, project: 'work', conversation: 'root' })
  await assert.rejects(api.retain([{ ...first, text: 'password=example' }, reply]))
  const cwd = join(data, (await readdir(data))[0])
  const file = (await readdir(cwd)).find(f => /^[a-f0-9]+\.jsonl$/.test(f))
  const saved = await readFile(join(cwd, file), 'utf8')
  assert.ok(saved.includes('[key]') && !saved.includes('example'))
})

const sample = '  password=example\n(415) 555-0142  '

async function hookInput(t, settings) {
  const data = await mkdtemp(join(tmpdir(), 'channels-'))
  t.after(() => rm(data, { recursive: true, force: true }))
  const { hub } = fixture(list, { ...first, text: sample })
  const plugin = adapter({ ...config, ...settings }, hub, data)
  await assert.rejects(plugin.sync(), /Retain failed/)
  const cwd = join(data, (await readdir(data))[0])
  const file = (await readdir(cwd)).find(f => /^[a-f0-9]+\.jsonl$/.test(f))
  return JSON.parse((await readFile(join(cwd, file), 'utf8')).split('\n')[0]).message.content
}

test('default sends exact conversation text', async t => {
  assert.equal(await hookInput(t, {}), sample)
  assert.equal(await hookInput(t, { mask_channels: ['feishu', 'email', 'document'] }), sample)
})

test('conversation selection masks the official hook input', async t => {
  assert.equal(await hookInput(t, { mask_channels: ['conversation'] }), '  [key]\n[phone]  ')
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
