import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { appendFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { CLI_WRITE_MS, cliPresence, createPresenceProbe, flockKey, heldFlocks } from '../lib/cli-presence.js'
import { transcriptState } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

// #13451: a conversation an agy CLI has open in a terminal is that agy's. The companion reads its presence lock without
// taking it, leaves its native history alone, refuses to drive it, and takes its status from the transcript while
// agy's summary lags.

const RAW = '13451000-4444-4555-8666-777777777777'
const SESSION = `agy-${RAW}`
const AT = '2026-01-01T00:00:00Z'

const tableLine = (id, file, kind = 'WRITE', pid = 4242) => {
  const [major, minor, ino] = file.split(':')
  return `${id}: FLOCK  ADVISORY  ${kind} ${pid} ${Number(major).toString(16).padStart(2, '0')}:${Number(minor).toString(16).padStart(2, '0')}:${ino} 0 EOF`
}
const keyOf = (path) => {
  const st = statSync(path, { bigint: true })
  return flockKey(st.dev, st.ino)
}

test('heldFlocks lists exclusive flocks only, and skips waiters, POSIX locks and shared locks', () => {
  const held = heldFlocks([
    '1: FLOCK  ADVISORY  WRITE 1001 fd:01:123 0 EOF',
    '1: -> FLOCK  ADVISORY  WRITE 1002 fd:01:123 0 EOF',
    '2: FLOCK  ADVISORY  READ  1003 fd:01:456 0 EOF',
    '3: POSIX  ADVISORY  WRITE 1004 00:2a:789 0 EOF',
    '4: OFDLCK ADVISORY  WRITE -1 00:2a:790 0 EOF',
    '5: FLOCK  ADVISORY  WRITE 1005 103:0a:18446744073709551615 0 EOF',
    'garbage',
  ].join('\n'))
  assert.deepEqual([...held].sort(), ['253:1:123', '259:10:18446744073709551615'])
})

test('flockKey decodes Linux device numbers the way the kernel lists them', () => {
  assert.equal(flockKey(0xfd01n, 7n), '253:1:7')
  // glibc's encoding of a large device: major 0x123, minor 0x45678
  const dev = (0x45678n & 0xffn) | ((0x123n & 0xfffn) << 8n) | ((0x45678n & ~0xffn) << 12n)
  assert.equal(flockKey(dev, 1n), '291:284280:1')
})

test('the presence probe reads the lock table and never needs the lock', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const lock = join(dir, 'presence', `${RAW}.lock`), other = join(dir, 'other', `${RAW}.lock`)
  const table = join(dir, 'locks')
  let now = 0
  const probe = createPresenceProbe({ platform: 'linux', procLocks: table, ttlMs: 1000, now: () => now })
  assert.equal(probe([lock]), 'missing', 'no presence file')
  mkdirSync(join(dir, 'presence'))
  writeFileSync(lock, '')
  assert.equal(probe([lock]), 'unknown', 'an unreadable lock table tells nothing')
  writeFileSync(table, tableLine(1, keyOf(lock)) + '\n')
  assert.equal(probe([lock]), 'unknown', 'one read answers until it expires')
  assert.equal(probe([lock], true), 'held', 'a fresh read sees the CLI')
  writeFileSync(table, tableLine(1, keyOf(lock), 'READ') + '\n')
  now += 1000
  assert.equal(probe([lock]), 'free', 'a shared lock is nobody holding it open')
  assert.equal(probe([other, lock]), 'free')
  mkdirSync(join(dir, 'other'))
  writeFileSync(other, '')
  writeFileSync(table, tableLine(1, keyOf(other)) + '\n')
  assert.equal(probe([lock, other], true), 'held', 'either directory may keep the lock')
  const elsewhere = createPresenceProbe({ platform: 'darwin', procLocks: table })
  assert.equal(elsewhere([lock]), 'unknown', 'only Linux lists held flocks')
  assert.equal(elsewhere([join(dir, 'none.lock')]), 'missing')
})

test('the presence probe sees a real flock and its release', { skip: process.platform !== 'linux' }, async (t) => {
  if (spawnSync('flock', ['--version']).status !== 0) return t.skip('no flock(1) here')
  try { readFileSync('/proc/locks') } catch { return t.skip('/proc/locks unreadable') }
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-real-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const lock = join(dir, `${RAW}.lock`)
  writeFileSync(lock, '')
  const probe = createPresenceProbe()
  assert.equal(probe([lock], true), 'free')
  // flock(1) hands its descriptor to sleep: the whole group goes, or the lock stays.
  const holder = spawn('flock', ['-x', lock, 'sleep', '30'], { stdio: 'ignore', detached: true })
  const release = () => { try { process.kill(-holder.pid, 'SIGKILL') } catch {} }
  t.after(release)
  await until('the holder takes the lock', () => probe([lock], true) === 'held', 5000)
  release()
  await until('the lock is released', () => probe([lock], true) === 'free', 5000)
})

test('cliPresence: open while held, or while another process writes where the lock cannot be read', () => {
  const now = 10 * CLI_WRITE_MS
  assert.equal(cliPresence('missing', now, now, false), undefined)
  assert.deepEqual(cliPresence('held', now - 1000, now, false), { state: 'held', open: true, writing: true, settled: false, quietAt: now - 1000 + CLI_WRITE_MS })
  assert.deepEqual(cliPresence('held', now - CLI_WRITE_MS, now, false), { state: 'held', open: true, writing: false, settled: true, quietAt: 0 })
  assert.equal(cliPresence('held', now - 1000, now, true).writing, false, 'the companion\'s own write is no CLI at work')
  assert.equal(cliPresence('unknown', now - 1000, now, false).open, true)
  assert.equal(cliPresence('unknown', now - 1000, now, true).open, false)
  assert.equal(cliPresence('unknown', now - CLI_WRITE_MS, now, false).open, false)
  assert.deepEqual(cliPresence('free', now - 1000, now, false), { state: 'free', open: false, writing: false, settled: true, quietAt: 0 })
})

const reply = [
  { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Question', status: 'DONE', created_at: AT },
  { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Answer', status: 'DONE', created_at: AT },
]
const toolOpen = [...reply,
  { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Again', status: 'DONE', created_at: AT },
  { step_index: 3, type: 'RUN_COMMAND', status: 'RUNNING', created_at: AT }]

test('a lagging summary takes its status from the transcript of a conversation a CLI opened', () => {
  const behind = { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 1 }
  const writing = { writing: true, settled: false }, settled = { writing: false, settled: true }, neither = { writing: false, settled: false }
  assert.deepEqual(transcriptState(reply, behind), { status: 'unknown', reason: 'summary_behind' }, 'no CLI: as before')
  assert.deepEqual(transcriptState(reply, behind, { cli: () => undefined }), { status: 'unknown', reason: 'summary_behind' })
  assert.deepEqual(transcriptState(reply, behind, { cli: () => writing }), { status: 'working' })
  assert.deepEqual(transcriptState(toolOpen, behind, { cli: () => writing }), { status: 'working' })
  assert.deepEqual(transcriptState(reply, behind, { cli: () => settled }), { status: 'done' })
  assert.deepEqual(transcriptState(toolOpen, behind, { cli: () => settled }), { status: 'unknown', reason: 'summary_behind' }, 'an open tool call never reads done')
  assert.deepEqual(transcriptState(reply, behind, { cli: () => neither }), { status: 'unknown', reason: 'summary_behind' })
  const empty = { status: '', step_count: 1 }
  assert.deepEqual(transcriptState(reply, empty, { cli: () => writing }), { status: 'working' }, 'agy empties the run state of what it does not run')
  assert.deepEqual(transcriptState(reply, empty, { cli: () => settled }), { status: 'done' })
  const strange = { status: 'CASCADE_RUN_STATUS_SOMETHING_NEW', step_count: 1 }
  let asked = 0
  assert.deepEqual(transcriptState(reply, strange, { cli: () => (asked++, writing) }), { status: 'unknown', reason: 'summary_not_idle' })
  assert.equal(asked, 0, 'a status agy sets that the companion does not know stays unknown')
  const caughtUp = { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 2 }
  assert.deepEqual(transcriptState(reply, caughtUp, { cli: () => (asked++, writing) }), { status: 'done' })
  assert.equal(asked, 0, 'the lock is read only while the summary lags')
})

const FAKE_ACP = `
import { appendFileSync, existsSync, readFileSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const dir = process.argv[2]
const logFile = process.argv[process.argv.indexOf('--log-file') + 1]
const record = (entry) => appendFileSync(dir + '/calls.jsonl', JSON.stringify({ worker: process.pid, ...entry }) + '\\n')
const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
const server = createServer(async (req, res) => {
  const method = req.method === 'POST' && req.url.split('/').at(-1)
  const chunks = []
  for await (const chunk of req) chunks.push(chunk)
  record({ method, params: JSON.parse(Buffer.concat(chunks).toString() || '{}') })
  const state = JSON.parse(readFileSync(dir + '/trajectory.json', 'utf8'))
  if (method === 'GetCascadeTrajectorySteps') return res.end(JSON.stringify({ steps: state.trajectory.steps }))
  if (method !== 'GetCascadeTrajectory') return res.writeHead(404).end(JSON.stringify({ message: 'Unknown method' }))
  writeFileSync(dir + '/trajectory-asked', '')
  while (state.blockTrajectory && !existsSync(dir + '/release-trajectory')) await new Promise((r) => setTimeout(r, 10))
  res.end(JSON.stringify(state))
})
await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
writeFileSync(logFile, 'Language server listening on random port at ' + server.address().port + ' for HTTP\\n')
createInterface({ input: process.stdin }).on('line', (line) => {
  const req = JSON.parse(line)
  record(req)
  if (req.id !== undefined) send({ id: req.id, result: {} })
}).on('close', () => server.close(() => process.exit(0)))
`

const toNative = (step) => ({
  type: `CORTEX_STEP_TYPE_${step.type}`,
  metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
  ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
  ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
})
const steps = [...reply,
  { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Second', status: 'DONE', created_at: AT },
  { step_index: 3, type: 'PLANNER_RESPONSE', content: 'Second answer', status: 'DONE', created_at: AT }]

async function fixture(t, { presence = 'held', transcriptSteps = steps, stepCount = 2, nativeSteps = steps.slice(0, 2).map(toNative), blockTrajectory = false } = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-cli-open-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const transcript = join(logs, 'transcript_full.jsonl')
  writeFileSync(transcript, transcriptSteps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({ status: 'CASCADE_RUN_STATUS_IDLE', trajectory: { cascadeId: RAW, steps: nativeSteps }, blockTrajectory }))
  writeFileSync(join(home, 'fake-acp.mjs'), FAKE_ACP)
  const lock = join(config, 'presence', `${RAW}.lock`), table = join(home, 'locks')
  const setPresence = (state) => {
    if (state === 'missing') return rmSync(lock, { force: true })
    mkdirSync(join(config, 'presence'), { recursive: true })
    writeFileSync(lock, '')
    if (state === 'unknown') rmSync(table, { force: true }) // the lock table cannot be read
    else writeFileSync(table, state === 'held' ? tableLine(1, keyOf(lock)) + '\n' : '')
  }
  setPresence(presence)
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  // The summary stops where the second turn began, behind the transcript (#13451).
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', stepCount, 'CLI fixture', JSON.stringify([`file://${home}`]), '2026-01-01T00:00:10Z')
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home, agyDir: config, agyBin: process.execPath, agyArgs: [join(home, 'fake-acp.mjs'), home], socketPath: node.path, log: () => {},
    presencePlatform: 'linux', procLocksPath: table,
  })
  t.after(async () => {
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  await until('session listed', () => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === SESSION), 15_000)
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  const refresh = async (title) => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: SESSION, title })
    return until('list pushed after the rename', () => node.all('runtime.sessions').length > before && row()?.title === title && row(), 15_000)
  }
  return { home, transcript, node, runtime, calls, row, refresh, setPresence }
}

const driving = (method) => (call) => call.method === method && (call.params?.sessionId === RAW || call.params?.cascadeId === RAW)

test('a conversation open in the agy CLI reads working while the CLI writes, then done once it went quiet', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { refresh, calls } = await fixture(t)
  assert.equal((await refresh('Writing')).status, 'working')
  now += CLI_WRITE_MS + 1000
  assert.equal((await refresh('Quiet')).status, 'done', 'a complete reply nobody wrote for a minute')
  now += 30_000
  await refresh('After the cut-check grace')
  await new Promise((resolve) => setTimeout(resolve, 200))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')), 'no native cut check on the CLI\'s conversation')
  assert.ok(!calls().some(driving('session/resume')) && !calls().some(driving('session/load')), 'the companion never resumes it')
})

test('send, fork, rewind and mode changes are refused while the CLI has the conversation open', { timeout: 30_000 }, async (t) => {
  const { node, calls, setPresence } = await fixture(t)
  const refused = (error) => error.code === 'agy_in_terminal' && error.data?.delivered === 'none'
  await assert.rejects(node.peer.call('session.send', { session_id: SESSION, text: 'Hello' }), refused)
  await assert.rejects(node.peer.call('session.fork', { session_id: SESSION, at_item_id: '' }), refused)
  await assert.rejects(node.peer.call('session.rewind', { session_id: SESSION, prompt: 'Second', occurrence: 1, prompts_after: 0, restore: 'conversation' }), refused)
  await assert.rejects(node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }), refused)
  assert.ok(!calls().some(driving('session/prompt')) && !calls().some(driving('session/resume')), 'nothing reached agy')
  setPresence('free')
  const error = await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }).then(() => undefined, (err) => err)
  assert.notEqual(error?.code, 'agy_in_terminal', 'once the CLI closed it, the call goes through')
})

test('where the lock cannot be read, a presence file and a fresh foreign write count as open', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { node, refresh, calls } = await fixture(t, { presence: 'unknown' })
  assert.equal((await refresh('Writing, unread lock')).status, 'working')
  await assert.rejects(node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }), (error) => error.code === 'agy_in_terminal')
  now += CLI_WRITE_MS + 1000
  assert.equal((await refresh('Quiet, unread lock')).status, 'done')
  now += 30_000
  await refresh('After the grace, unread lock')
  await new Promise((resolve) => setTimeout(resolve, 200))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')), 'a presence file whose lock cannot be read keeps native reads away')
})

test('a cut check whose transcript changed while the snapshot was taken installs no cut, and closes its session', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { home, node, transcript, refresh, calls } = await fixture(t, { presence: 'missing', blockTrajectory: true })
  now += 20_001
  await refresh('Lagging')
  now += 20_001
  await refresh('Still lagging')
  await until('the native snapshot is asked for', () => calls().some(driving('GetCascadeTrajectory')), 10_000)
  // Another agy appends while the snapshot is in flight. The snapshot, taken before, holds the two steps the summary
  // counted, a prefix of the transcript the check began with: without the recheck that read as a rewind to two steps.
  const third = { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Third', status: 'DONE', created_at: AT }
  appendFileSync(transcript, JSON.stringify(third) + '\n')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({ status: 'CASCADE_RUN_STATUS_IDLE', trajectory: { cascadeId: RAW, steps: [...steps, third].map(toNative) } }))
  writeFileSync(join(home, 'release-trajectory'), '')
  await until('the inspect-only session is closed', () => calls().some(driving('session/close')), 10_000)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.doesNotMatch(page.history, /:cut:/, 'no cut hides the newer steps')
  assert.ok(page.items.some((item) => item.text === 'Second answer'))
})

test('an inspect-only cut check that finds a rewind still closes the session it resumed', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { node, refresh, calls } = await fixture(t, { presence: 'missing' })
  now += 20_001
  await refresh('Lagging')
  now += 20_001
  await refresh('Still lagging')
  await until('the check resumed the session', () => calls().some(driving('session/resume')), 10_000)
  await until('and closed it again', () => calls().some(driving('session/close')), 10_000)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.match(page.history, /:cut:2$/, 'the check itself still works')
})

test('no native cut check or tail read while the CLI holds the conversation, though its status stays unknown', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  // The CLI is quiet, and its last step is a tool call that has not finished: nothing says done, so the row stays
  // unknown (summary_behind), the state that starts a native cut check after 20 seconds for anyone else's conversation.
  const { node, refresh, calls, setPresence } = await fixture(t, { transcriptSteps: toolOpen })
  now += CLI_WRITE_MS + 1000
  assert.equal((await refresh('Lagging')).status, 'unknown')
  now += 20_001
  await refresh('Still lagging')
  now += 20_001
  await refresh('Still lagging after the grace')
  await node.peer.call('session.items', { session_id: SESSION })
  await new Promise((resolve) => setTimeout(resolve, 300))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')), 'no cut check')
  assert.ok(!calls().some(driving('session/resume')), 'no resume into the companion\'s agy')
  // Once the CLI closed it, the same conversation is checked as any other.
  setPresence('free')
  now += 20_001
  await refresh('Closed')
  now += 20_001
  await refresh('Closed, after the grace')
  await until('the check runs once the CLI closed the conversation', () => calls().some(driving('GetCascadeTrajectory')), 10_000)
})

for (const presence of ['held', 'free']) {
  test(`a native tail read for steps agy counted past the export ${presence === 'held' ? 'waits while the CLI holds the conversation' : 'runs once the CLI closed it'}`, { timeout: 30_000 }, async (t) => {
    let now = Date.now()
    t.mock.method(Date, 'now', () => now)
    // agy's summary counts four steps, the export has two: the companion would read the missing tail from agy. Files
    // written in the last minute keep native reads away for anyone (externalNativeReadUnsafe), so the clock moves past it.
    const { node, calls } = await fixture(t, { presence, transcriptSteps: reply, stepCount: 4, nativeSteps: steps.map(toNative) })
    now += CLI_WRITE_MS + 1000
    await node.peer.call('session.items', { session_id: SESSION })
    if (presence === 'free') return until('the tail is read', () => calls().some(driving('GetCascadeTrajectorySteps')), 10_000)
    await new Promise((resolve) => setTimeout(resolve, 300))
    assert.ok(!calls().some(driving('GetCascadeTrajectorySteps')), 'no native tail read')
  })
}
