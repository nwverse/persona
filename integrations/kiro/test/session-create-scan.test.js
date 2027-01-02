import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createKiroRuntime } from '../lib/runtime.js'

// Kiro writes the native session file seconds before it answers session/new, so a scan can list a session that is
// still being created (#53453).
const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function setup(t, { env: extra, identity } = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-create-scan-'))
  const storage = join(root, 'state')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(join(storage, 'identities'), { recursive: true }), mkdir(cwd)])
  if (identity) await writeFile(join(storage, 'identities', identity.raw + '.json'), JSON.stringify({ version: 1, id: identity.id }))
  const node = await startFakeNode(t, { strict: true })
  const env = {
    ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage,
    KIRO_TEST_SAVE_ON_NEW: '1', KIRO_TEST_DATE_NEW: '1', KIRO_TEST_HOLD_NEW: '1', KIRO_TEST_HOLD_LIST: '1', ...extra,
  }
  // The scan timer never fires here: each test runs its scans through sessions.history at a known point.
  const runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 600_000, idleMs: 60_000, sessionsDir: storage })
  t.after(async () => {
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)
  const call = (method, params) => node.peer.call(method, params)
  return {
    storage, cwd, env, call, node,
    scan: () => call('sessions.history', { since: new Date(0).toISOString(), until: new Date(Date.now() + 3_600_000).toISOString() }),
    hold: async (name) => {
      await rm(join(storage, `${name}-started`), { force: true })
      await writeFile(join(storage, `${name}-hold`), '')
    },
    reached: (name) => until(`${name} reached`, () => existsSync(join(storage, `${name}-started`))),
    release: (name) => rm(join(storage, `${name}-hold`)),
    seed: (raw) => writeFile(join(storage, raw + '.json'), JSON.stringify({
      info: { sessionId: raw, cwd, title: raw, updatedAt: new Date().toISOString() }, updates: [],
    })),
    newID: async () => {
      const lines = (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8')).trim().split('\n').map((l) => JSON.parse(l))
      assert.ok(lines.some((l) => l.type === 'new'))
      const files = (await readdir(storage)).filter((f) => /^[0-9a-f-]{36}\.json$/.test(f))
      assert.equal(files.length, 1, 'Kiro has saved the session being created')
      return files[0].slice(0, -5)
    },
  }
}

const ids = (history) => history.rows.map((r) => r.session_id).sort()

for (const requested of [undefined, 'requested-id']) {
  const label = requested ? 'a requested session ID' : 'no session ID'
  test(`a scan that runs during session/new does not fail a start with ${label}`, async (t) => {
    const f = await setup(t)
    await f.hold('new')
    const starting = f.call('session.start', { cwd: f.cwd, session_id: requested })
    starting.catch(() => {})
    await f.reached('new')
    const raw = await f.newID()
    await f.seed('made-in-terminal')

    const during = await f.scan()
    await f.release('new')
    const id = requested ?? `kiro-${raw}`
    assert.equal((await starting).session.session_id, id)
    // Which unknown session is the one being created was not known during the scan, so it published none.
    assert.deepEqual(ids(during), [])
    assert.equal(during.complete, false, 'a scan that held sessions back does not vouch for the list')

    const after = await f.scan()
    assert.deepEqual(ids(after), ['kiro-made-in-terminal', id].sort(), 'each native session has one row')
    assert.equal(after.complete, true)
    assert.equal(f.node.all('runtime.sessions').some((e) => requested && e.sessions.some((s) => s.session_id === `kiro-${raw}`)), false)
  })
}

test('a scan that started before the start and finishes during session/new does not fail it', async (t) => {
  const f = await setup(t)
  await f.hold('list')
  const scanning = f.scan()
  await f.reached('list')
  await f.hold('new')
  const starting = f.call('session.start', { cwd: f.cwd, session_id: 'requested-id' })
  starting.catch(() => {})
  await f.reached('new')
  await f.newID()
  await f.release('list')
  const during = await scanning
  await f.release('new')
  assert.equal((await starting).session.session_id, 'requested-id')
  assert.deepEqual(ids(during), [])
  assert.deepEqual(ids(await f.scan()), ['requested-id'])
})

test('a start that finishes does not expose another one still waiting on session/new to scans', async (t) => {
  const f = await setup(t)
  const second = join(f.cwd, 'second')
  await mkdir(second)
  await f.hold('new')
  await f.hold('new-second')
  const first = f.call('session.start', { cwd: f.cwd, session_id: 'first-id' })
  const other = f.call('session.start', { cwd: second, session_id: 'second-id' })
  first.catch(() => {})
  other.catch(() => {})
  await until('Kiro has saved both sessions', async () => {
    const files = (await readdir(f.storage)).filter((name) => /^[0-9a-f-]{36}\.json$/.test(name))
    const texts = await Promise.all(files.map((name) => readFile(join(f.storage, name), 'utf8')))
    return texts.filter(Boolean).length === 2
  })
  const both = await f.scan()

  await f.release('new')
  assert.equal((await first).session.session_id, 'first-id')
  const one = await f.scan()

  await f.release('new-second')
  assert.equal((await other).session.session_id, 'second-id')
  assert.deepEqual(ids(both), [])
  assert.equal(both.complete, false)
  assert.deepEqual(ids(one), ['first-id'])
  assert.equal(one.complete, false)

  const after = await f.scan()
  assert.deepEqual(ids(after), ['first-id', 'second-id'])
  assert.equal(after.complete, true)
})

test('session/new answering with a tracked session ID is still refused and leaves that session alone', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_NEW_ID: 'tracked' } })
  await f.seed('tracked')
  assert.deepEqual(ids(await f.scan()), ['kiro-tracked'])
  await assert.rejects(f.call('session.start', { cwd: f.cwd, session_id: 'requested-id' }), /invalid or duplicate session ID/)
  assert.deepEqual(ids(await f.scan()), ['kiro-tracked'])
  assert.deepEqual(await readdir(join(f.storage, 'identities')), [])
})

test('a session with a saved identity is still found during session/new, so its ID is refused', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_NEW_ID: 'persisted' }, identity: { raw: 'persisted', id: 'earlier-id' } })
  await f.hold('new')
  const starting = f.call('session.start', { cwd: f.cwd, session_id: 'requested-id' })
  starting.catch(() => {})
  await f.reached('new')
  assert.deepEqual(ids(await f.scan()), ['earlier-id'])
  await f.release('new')
  await assert.rejects(starting, /invalid or duplicate session ID/)
  assert.deepEqual(ids(await f.scan()), ['earlier-id'])
  const record = JSON.parse(await readFile(join(f.storage, 'identities', 'persisted.json'), 'utf8'))
  assert.equal(record.id, 'earlier-id')
})

test('a start that fails after a scan leaves no state behind and can be retried', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_NEW_FAIL: '1' } })
  await f.hold('new')
  const params = { cwd: f.cwd, session_id: 'requested-id', permission_mode: 'bypassPermissions' }
  const starting = f.call('session.start', params)
  starting.catch(() => {})
  await f.reached('new')
  const raw = await f.newID()
  assert.deepEqual(ids(await f.scan()), [])
  await f.release('new')
  await assert.rejects(starting, /session\/new failed/)

  assert.deepEqual(await readdir(join(f.storage, 'identities')), [])
  assert.equal(existsSync(join(f.storage, 'modes.json')), false)
  assert.deepEqual(await f.call('runtime.check_idle', {}), { idle: true })
  // Scans find sessions again: what Kiro kept is an ordinary native session, not bound to the failed start.
  const after = await f.scan()
  assert.deepEqual(ids(after), [`kiro-${raw}`])
  assert.equal(after.rows[0].permission_mode, 'default')
  assert.equal(after.rows[0].started_by_persona, false)

  delete f.env.KIRO_TEST_NEW_FAIL
  assert.equal((await f.call('session.start', params)).session.session_id, 'requested-id')
})
