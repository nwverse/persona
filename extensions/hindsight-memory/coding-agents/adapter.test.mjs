import test from 'node:test'
import assert from 'node:assert/strict'
import { adapter } from './adapter.mjs'
import { createServer } from 'node:http'
import { once } from 'node:events'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { official, prune, transcript } from './official.mjs'

const config = {
  enabled: true, trial: '123456789abcde', allowed_projects: ['work'],
  since: '2026-01-01T00:00:00Z', endpoint: 'http://127.0.0.1:1',
}
const list = { id: 'root', origin: 'user', project: 'work', updated: config.since }
const query = { contribution: 'hindsight-memory', caller_scene: 'owner_leader', projects: ['work'] }
const tool = { contribution: 'hindsightmemory_reflect', conversation_id: 'root', args: { query: 'why' } }
const first = { seq: 1, role: 'user', origin: 'human_direct', sender_kind: 'human', text: 'remember blue', at: config.since }
const reply = { seq: 3, role: 'assistant', sender_kind: 'agent', text: 'blue', at: config.since }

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
  return { calls, writes, api, hub, plugin: adapter(config, hub, 'data', async () => api, async () => {}) }
}

test('disabled or missing scope does not start', () => {
  for (const patch of [{ enabled: false }, { allowed_projects: 'work' },
    { since: '' }, { endpoint: 'https://example.com' }, { trial: '../unsafe' }]) {
    assert.equal(adapter({ ...config, ...patch }, {}, 'data'), undefined)
  }
})

test('personal projects and group origins cannot read or write', async () => {
  for (const patch of [{ project: 'personal' }, { project: '' }, { space: 'private' }, { main: true },
    { origin: 'channel' }, { origin: 'lark_agent' }, { origin: 'task' }, { origin: undefined }]) {
    const { plugin, calls } = fixture({ ...list, ...patch })
    await plugin.sync()
    assert.ok(!calls.includes('assistant.messages'))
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
  await assert.rejects(plugin.sync(), /sync failed/)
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
      { ...first, seq: 4, origin: undefined, sender_kind: undefined }, { ...first, seq: 5, sender_kind: undefined },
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

test('multiple project conversations and main sync independently across pages', async () => {
  const seen = []
  const { hub } = fixture()
  const call = hub.call
  hub.call = async (method, p) => {
    if (method === 'assistant.messages') return { messages: [first, reply] }
    if (!p.offset) return { items: [
      { ...list, id: 'home', main: true, project: undefined }, { ...list, id: 'second' },
      { ...list, id: 'unlisted', project: 'other' }, { ...list, id: 'removed' },
    ], next_offset: 4 }
    return call(method, p)
  }
  const plugin = adapter({ ...config, forget_conversations: ['removed'] }, hub, 'data', async opts => ({
    retain: async () => seen.push([opts.conversation, opts.project]),
  }), async () => {})
  await plugin.sync()
  await plugin.sync()
  assert.deepEqual(seen, [['home', ''], ['second', 'work'], ['root', 'work']])
})

test('owner sees all allowed scopes and workers only their authenticated project', async () => {
  const plugin = adapter({ ...config, allowed_projects: ['work', 'another'] }, fixture().hub, 'data',
    async opts => ({ context: async () => JSON.stringify(opts.read) }))
  const worker = { ...query, contract_version: 2, dataset_id: config.trial, scope: 'worker',
    visibility: 'shared', caller_scene: '', project: 'work', query: 'why' }
  const read = async p => (await plugin.memory('entries', p)).entries[0]?.text
  assert.equal(await read({ ...query, caller_scene: 'owner_main', projects: [] }), '["","work","another"]')
  assert.equal(await read(worker), '["work"]')
  for (const patch of [{ projects: [] }, { project: '' }, { project: 'another' }, { caller_scene: 'owner_main' },
    { all_shared_projects: true }, { projects: ['other'], project: 'other' }, { caller_scene: 'outward' }]) {
    assert.equal(await read({ ...worker, ...patch }), undefined)
  }
})

test('official hooks isolate read tags and only delete revoked trial documents', async t => {
  const requests = []
  const server = createServer(async (req, res) => {
    const chunks = []
    for await (const chunk of req) chunks.push(chunk)
    const body = chunks.length ? JSON.parse(Buffer.concat(chunks)) : {}
    requests.push({ method: req.method, url: req.url, body })
    res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
      results: [], success: true, items_count: 1, content: 'sample',
    }))
  }).listen(0, '127.0.0.1')
  await once(server, 'listening')
  const data = await mkdtemp(join(tmpdir(), 'hooks-'))
  t.after(async () => { server.close(); await rm(data, { recursive: true, force: true }) })
  const options = { ...config, data, endpoint: 'http://127.0.0.1:' + server.address().port }
  const scopes = ['', 'work', 'another']
  for (const project of scopes) {
    const api = await official({ ...options, project, conversation: project || 'home', read: scopes })
    await api.retain([first, reply])
  }
  const docs = requests.filter(r => r.body.items).map(r => r.body.items[0])
  assert.equal(docs.length, 3)
  assert.ok(docs[0].tags.includes('owner:main'))
  const tag = docs[1].tags.find(x => x.startsWith('project:'))
  assert.ok(tag)
  for (const read of [scopes, ['work']]) {
    const api = await official({ ...options, conversation: 'lookup', read })
    await api.context('What was the prior decision?')
    if (read === scopes) await api.reflect('What did we decide?')
  }
  const recalls = requests.filter(r => r.url.endsWith('/recall')).map(r => r.body)
  assert.equal(recalls.length, 2)
  const reflection = requests.find(r => r.url.endsWith('/reflect')).body
  assert.deepEqual(reflection.tags, recalls[0].tags)
  assert.equal(reflection.tags_match, 'any_strict')
  assert.equal(recalls[0].tags.length, 3)
  assert.deepEqual(recalls[1].tags, [tag])
  assert.equal(recalls[1].tags_match, 'any_strict')
  await prune(options, scopes, [])
  assert.ok(!requests.some(r => r.method === 'DELETE'))
  await prune(options, ['', 'work'], ['home'])
  const deletes = requests.filter(r => r.method === 'DELETE').map(r => decodeURIComponent(r.url.split('/').pop()))
  assert.deepEqual(deletes.sort(), [docs[0].document_id, docs[2].document_id].sort())
})

test('withdrawal resends the shortened snapshot and clears the last missing turn', async () => {
  const row = { ...list }
  let messages = [first, reply, { ...first, seq: 4, text: 'later' }]
  const hub = { call: async method => method === 'assistant.messages' ? { messages } : { items: [row] } }
  const removed = [], sent = []
  const plugin = adapter(config, hub, 'data', async () => ({
    retain: async rows => sent.push(rows.map(r => r.text)),
  }), async (_, scopes, ids) => removed.push(...ids))
  await plugin.sync()
  row.updated = '2026-01-02T00:00:00Z'
  messages = [first, reply]
  await plugin.sync()
  row.updated = '2026-01-03T00:00:00Z'
  messages = []
  await plugin.sync()
  assert.deepEqual(sent, [[first.text, reply.text, 'later'], [first.text, reply.text]])
  assert.deepEqual(removed, ['root'])
})

test('accept a human card answer without origin but skip channel humans', async () => {
  const answer = { ...first, origin: '', text: 'Color? → Blue' }
  const { plugin, hub, writes } = fixture(list, answer)
  const call = hub.call
  hub.call = async (method, p) => {
    const page = await call(method, p)
    if (p.after_seq === 1) page.messages.unshift({ ...first, seq: 2, origin: 'channel_human' })
    return page
  }
  await plugin.sync()
  assert.deepEqual(writes, [transcript([answer, reply])])
})
