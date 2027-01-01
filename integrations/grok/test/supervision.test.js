import assert from 'node:assert/strict'
import fs from 'node:fs/promises'
import { syncBuiltinESMExports } from 'node:module'
import { chmod, copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createGrokRuntime } from '../lib/runtime.js'
import { fingerprint, readHead, splitHead } from '../lib/supervision.js'
import { createMcpProxy } from '../lib/mcp.js'

const posix = { skip: process.platform === 'win32' }
const refused = (e) => e.code === 'assistant_supervision_runtime'
async function fixture(t, fault) {
  const home = await mkdtemp(join(tmpdir(), 'grok-guard-'))
  const cwd = join(home, '.persona', 'assistant')
  const grokHome = join(home, '.grok')
  const bin = join(home, 'grok.mjs')
  await mkdir(cwd, { recursive: true })
  await mkdir(grokHome)
  await writeFile(join(cwd, 'AGENTS.md'), 'shared')
  await writeFile(join(grokHome, 'calls'), '')
  await copyFile(new URL('./fake-policy-worker.mjs', import.meta.url), bin)
  await chmod(bin, 0o700)
  const enable = (name) => writeFile(join(grokHome, name), '')
  if (fault) await enable(fault)
  const f = { home, cwd, grokHome, enable }
  f.restart = async () => {
    await f.runtime?.stop()
    f.node = await startFakeNode(t, { features: ['assistant_pids'] })
    f.runtime = createGrokRuntime({ home, grokHome, bin, socketPath: f.node.path })
    await f.runtime.start()
    await f.node.ready
  }
  t.after(async () => { await f.runtime?.stop(); await rm(home, { recursive: true, force: true }) })
  await f.restart()
  f.start = async (text, params) => (await f.node.peer.call('session.start', { cwd, assistant: true, supervision_instructions: text, ...params })).session.session_id
  f.send = (id, text, policy) => f.node.peer.call('session.send', { session_id: id, text, supervision_instructions: policy })
  f.dir = (id) => join(grokHome, 'sessions', encodeURIComponent(cwd), id.slice('grok-chat-'.length))
  f.calls = async () => (await readFile(join(grokHome, 'calls'), 'utf8')).trim().split('\n').filter(Boolean).map(JSON.parse)
  return f
}

for (const fault of ['wrong-build', 'wrong-acp', 'ignore']) {
  test('failed verification keeps ordinary chat available: ' + fault, posix, async (t) => {
    const f = await fixture(t, fault)
    assert.equal(f.node.hello.caps.supervision_policy, undefined)
    await assert.rejects(f.start('policy', { prompt: 'never' }), refused)
    const id = await f.start('')
    await assert.rejects(f.send(id, 'never', 'policy'), refused)
    await f.send(id, 'ordinary')
    await f.runtime.sessions.get(id).tail
    assert.deepEqual((await f.calls()).map((c) => c.prompt[0].text), ['ordinary'])
  })
}

test('isolated assistants, busy rejection, rollback, restart, explicit demotion and close', posix, async (t) => {
  const f = await fixture(t)
  assert.equal(f.node.hello.caps.supervision_policy, true)
  assert.equal(f.node.hello.caps.supervision_policy_rotates, undefined)
  const a = await f.start('POLICY_A')
  const b = await f.start('POLICY_B')
  await assert.rejects(f.start('POLICY_C', { cwd: f.home, assistant: false }), refused)
  const agent = await f.start('', { cwd: f.home, assistant: false })
  const pids = f.node.last('runtime.assistant_pids').pids
  assert.ok(pids[a] && pids[b] && pids[a] !== pids[b])
  assert.equal(pids[agent], undefined)
  await f.send(a, 'hold', 'POLICY_A')
  await until('held', async () => (await f.calls()).length === 1)
  for (const policy of ['', 'POLICY_B']) await assert.rejects(f.send(a, 'never', policy), { code: 'busy' })
  await f.node.peer.call('session.interrupt', { session_id: a })
  await assert.rejects(f.send(a, 'never', 'IGNORED_POLICY'), refused)
  assert.equal(splitHead(await readHead(f.dir(a))).text, 'POLICY_A')
  await f.send(a, 'replace', 'POLICY_NEW')
  await f.runtime.sessions.get(a).tail
  assert.equal(splitHead(await readHead(f.dir(a))).text, 'POLICY_NEW')
  assert.equal(splitHead(await readHead(f.dir(b))).text, 'POLICY_B')
  assert.doesNotMatch(await readFile(join(f.dir(a), 'persona-runtime.json'), 'utf8'), /POLICY_/)
  assert.notEqual(f.node.last('runtime.assistant_pids').pids[a], pids[a])
  await f.restart()
  await f.send(a, 'recovered', 'POLICY_NEW')
  await f.runtime.sessions.get(a).tail
  await f.send(a, 'clear', '')
  await f.runtime.sessions.get(a).tail
  assert.equal(await readHead(f.dir(a)), 'Native instructions')
  await f.node.peer.call('session.close', { session_id: b })
  assert.equal(await readHead(f.dir(b)), 'Native instructions')
  assert.equal(f.node.last('runtime.assistant_pids').pids[b], undefined)
  assert.equal(await readFile(join(f.cwd, 'AGENTS.md'), 'utf8'), 'shared')
  assert.deepEqual((await f.calls()).map((c) => c.prompt[0].text), ['hold', 'replace', 'recovered', 'clear'])
})

test('reject invalid policies, mismatched native records and lost metadata before dispatch', posix, async (t) => {
  const f = await fixture(t)
  for (const invalid of [null, false, 'x'.repeat(131073), '<persona-supervision>']) await assert.rejects(f.start(invalid), refused)
  const a = await f.start('POLICY_A')
  await writeFile(join(f.dir(a), 'system_prompt.txt'), 'changed')
  await assert.rejects(f.send(a, 'never', 'POLICY_A'), refused)
  const b = await f.start('POLICY_B')
  await rm(join(f.dir(b), 'persona-runtime.json'))
  await f.restart()
  await assert.rejects(f.send(b, 'never', ''), refused)
  assert.deepEqual(await f.calls(), [])
})

test('a worker version change after startup refuses the policy and never prompts', posix, async (t) => {
  const f = await fixture(t)
  const a = await f.start('POLICY_A')
  await f.enable('wrong-acp')
  await assert.rejects(f.send(a, 'never', 'POLICY_B'), refused)
  await assert.rejects(f.start('POLICY_C'), refused)
  assert.deepEqual(await f.calls(), [])
})

test('MCP registrations use different bearer values per conversation and after retirement', async (t) => {
  const proxy = createMcpProxy({})
  t.after(() => proxy.stop())
  const a = { id: 'a' }
  const [first] = await proxy.forSession(a)
  const [other] = await proxy.forSession({ id: 'b' })
  proxy.release(a)
  const [next] = await proxy.forSession(a)
  assert.notEqual(first.headers[0].value, other.headers[0].value)
  assert.notEqual(first.headers[0].value, next.headers[0].value)
})

test('a worker can answer hooks only for its own chat and a failed final check sends nothing', posix, async (t) => {
  const f = await fixture(t)
  const a = await f.start('POLICY_A')
  const b = await f.start('POLICY_B')
  const first = f.runtime.sessions.get(a)
  const other = f.runtime.sessions.get(b)
  const decision = await first.worker.request('_x.ai/hooks/run', { sessionId: other.raw, toolName: 'read_file' })
  assert.equal(decision.decision, 'deny')
  const tools = f.runtime.runtime.tools
  f.runtime.runtime.tools = async (...args) => {
    const result = await tools(...args)
    await writeFile(join(f.dir(a), 'chat_history.jsonl'), '{}\n')
    return result
  }
  await assert.rejects(f.send(a, 'never', 'POLICY_A'), refused)
  await first.tail
  assert.deepEqual(await f.calls(), [])
  assert.equal(first.items.some((item) => item.text === 'never'), false)
})

test('interrupt during a cold replacement restores the previous policy without delivery', posix, async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  const state = f.runtime.sessions.get(id)
  const started = Promise.withResolvers()
  const resume = Promise.withResolvers()
  const worker = state.worker
  const stop = worker.stop.bind(worker)
  worker.stop = async () => { started.resolve(); await resume.promise; await stop() }
  const sending = assert.rejects(f.send(id, 'never', 'POLICY_B'), refused)
  await started.promise
  try {
    await assert.rejects(f.send(id, 'concurrent', 'POLICY_A'), { code: 'busy' })
    await f.node.peer.call('session.interrupt', { session_id: id })
  } finally { resume.resolve() }
  await sending
  assert.equal(splitHead(await readHead(f.dir(id))).text, 'POLICY_A')
  assert.deepEqual(await f.calls(), [])
})

async function writeHead(dir, content) {
  await writeFile(join(dir, 'system_prompt.txt'), content)
  await writeFile(join(dir, 'chat_history.jsonl'), JSON.stringify({ type: 'system', content }) + '\n')
}

test('demotion checks the base again at dispatch and after a cold restart', posix, async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  const dir = f.dir(id)
  const old = await readHead(dir)
  const s = f.runtime.sessions.get(id)
  await f.send(id, 'hold', '')
  await until('first prompt', async () => (await f.calls()).length === 1)
  assert.equal((await f.send(id, 'must not run', '')).queued, true)
  await writeHead(dir, old)
  // Settle the running turn without cancelling the queue.
  s.worker.notify('session/cancel', { sessionId: s.raw })
  await s.tail
  assert.deepEqual((await f.calls()).map((c) => c.prompt[0].text), ['hold'])
  assert.equal(s.items.some((item) => item.text === 'must not run'), false)
  const base = splitHead(old).base
  assert.equal(JSON.parse(await readFile(join(dir, 'persona-runtime.json'))).system_hash, fingerprint(base))
  await f.restart()
  await assert.rejects(f.send(id, 'stale restart', ''), refused)
  await writeHead(dir, base)
  await f.send(id, 'ordinary', '')
  await f.runtime.sessions.get(id).tail
  await assert.rejects(f.send(id, 'failed promotion', 'IGNORED_POLICY'), refused)
  assert.equal(f.runtime.sessions.get(id).headHash, fingerprint(base))
  assert.deepEqual((await f.calls()).map((c) => c.prompt[0].text), ['hold', 'ordinary'])
})

test('a failed promotion and failed rollback cannot authorize the candidate on restart', posix, async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  await f.send(id, 'clear', '')
  await f.runtime.sessions.get(id).tail
  const base = await readHead(f.dir(id))
  await assert.rejects(f.node.peer.call('session.send', {
    session_id: id, supervision_instructions: 'POLICY_B', text: 'never', model: 'fail-and-break-rollback',
  }), refused)
  // The candidate reached Grok, but its settings failed and the recovery worker could not initialize.
  assert.equal(splitHead(await readHead(f.dir(id))).text, 'POLICY_B')
  await rm(join(f.grokHome, 'wrong-acp'))
  await f.restart()
  await assert.rejects(f.send(id, 'no implicit promotion'), refused)
  assert.equal(JSON.parse(await readFile(join(f.dir(id), 'persona-runtime.json'))).system_hash, fingerprint(base))
  assert.deepEqual((await f.calls()).map((c) => c.prompt[0].text), ['clear'])
})

test('restored assistants admit sends and mode changes only after reading their metadata', { ...posix, timeout: 15_000 }, async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  const metadata = join(f.dir(id), 'persona-runtime.json')
  for (const action of ['send', 'modes']) {
    const entered = Promise.withResolvers(), release = Promise.withResolvers()
    const read = fs.readFile
    const gate = t.mock.method(fs, 'readFile', async (file, ...args) => {
      const data = await read(file, ...args)
      if (file === metadata) { entered.resolve(); await release.promise }
      return data
    })
    syncBuiltinESMExports()
    let scan, request
    try {
      await f.restart()
      scan = f.runtime.driver.listSessions()
      await entered.promise
      request = action === 'send'
        ? f.runtime.driver.send({ session_id: id, supervision_instructions: 'POLICY_B', text: 'after restore' })
        : f.runtime.driver.modes({ session_id: id, permission_mode: 'plan' })
      assert.equal(f.runtime.sessions.has(id), false, 'do not publish a partially restored assistant')
    } finally {
      release.resolve()
      gate.mock.restore()
      syncBuiltinESMExports()
      await Promise.all([scan, request])
    }
    const s = f.runtime.sessions.get(id)
    await s.tail
    const head = await readHead(f.dir(id))
    assert.equal(splitHead(head).text, 'POLICY_B')
    assert.equal(s.headHash, fingerprint(head))
    assert.equal(JSON.parse(await readFile(metadata)).system_hash, s.headHash)
    if (action === 'modes') assert.equal(s.mode, 'plan')
  }
  assert.deepEqual((await f.calls()).map((c) => c.prompt[0].text), ['after restore'])
})

test('hub reconnect never publishes an initializing successor before it finishes loading', posix, async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  const second = await f.start('POLICY_B')
  const s = f.runtime.sessions.get(id)
  s.worker.child.kill()
  await until('retired', () => !s.loaded && !f.node.last('runtime.assistant_pids').pids[id])
  const entered = Promise.withResolvers(), release = Promise.withResolvers()
  const raw = s.worker.raw.bind(s.worker)
  s.worker.raw = async (method, ...args) => {
    if (method === 'session/load') { entered.resolve(); await release.promise }
    return raw(method, ...args)
  }
  const sending = f.send(id, 'after reconnect', 'POLICY_A')
  await entered.promise
  const pid = s.worker.child.pid
  const previous = f.node.all('runtime.assistant_pids').length
  try {
    f.node.setHub(false)
    f.node.setHub(true)
    // The SDK replays the existing map, then the companion reports the second chat.
    await until('hub replay', () => f.node.all('runtime.assistant_pids').length >= previous + 2)
    for (const { pids } of f.node.all('runtime.assistant_pids').slice(previous)) {
      assert.ok(pids[second])
      assert.equal(pids[id], undefined)
    }
  } finally { release.resolve(); await sending; await s.tail }
  assert.equal(f.node.last('runtime.assistant_pids').pids[id], pid)
})

for (const fault of ['ended', 'throw', 'callback']) {
  test('no success, echo or stale deduplication on prompt write failure: ' + fault, posix, async (t) => {
    const f = await fixture(t)
    const id = await f.start('POLICY_A')
    const s = f.runtime.sessions.get(id)
    const stdin = s.worker.child.stdin
    if (fault === 'ended') Object.defineProperty(stdin, 'writableEnded', { value: true, configurable: true })
    else stdin.write = (_, callback) => {
      if (fault === 'throw') throw new Error('write failed')
      if (callback) setImmediate(() => callback(new Error('write failed')))
      return false
    }
    const input = { session_id: id, client_msg_id: 'retry', text: 'retry me', supervision_instructions: 'POLICY_A' }
    await assert.rejects(f.node.peer.call('session.send', input), refused)
    await s.tail
    assert.equal(s.items.some((item) => item.role === 'user'), false)
    assert.equal(s.worker.pending.size, 0)
    assert.deepEqual(await f.calls(), [])
    await f.node.peer.call('session.send', input)
    await s.tail
    assert.equal((await f.calls()).length, 1)
  })
}

// Every seed runs every transition, varying order and the competing operation.
// The model counts actual prompt writes, independently of the RPC's queued receipts.
test('bounded seeded supervision transitions keep the committed head and worker identity', { ...posix, timeout: 60_000 }, async (t) => {
  for (const seed of [52198, 8251, 11173]) {
    let bits = seed
    const pick = (n) => {
      bits ^= bits << 13
      bits ^= bits >>> 17
      bits ^= bits << 5
      return (bits >>> 0) % n
    }
    const f = await fixture(t)
    const id = await f.start('POLICY_A')
    const s = f.runtime.sessions.get(id)
    const modes = () => f.node.peer.call('session.modes', { session_id: id, permission_mode: 'plan' })
    const interrupt = () => f.node.peer.call('session.interrupt', { session_id: id })
    let policy = 'POLICY_A', epoch = 0
    const expected = []
    const actions = ['control', 'admit', 'commit', 'interrupt', 'restart', 'queue', 'write']
    while (actions.length) {
      const action = actions.splice(pick(actions.length), 1)[0]
      const label = seed + '/' + action
      const next = policy ? '' : 'POLICY_B'
      const worker = s.worker
      if (action === 'restart' || action === 'queue') {
        const generation = worker.generation
        if (action === 'queue') {
          await f.send(id, 'hold', policy)
          expected.push('hold')
          // Pipe completion precedes the worker's read. Do not kill it until it has recorded the held turn.
          await until(label, async () => (await f.calls()).length === expected.length)
          assert.equal((await f.send(id, label, policy)).queued, true)
          await assert.rejects(f.send(id, 'busy change', next), { code: 'busy' })
          expected.push(label)
        }
        worker.child.kill()
        if (action === 'restart') {
          await until(label, () => !s.loaded)
          await f.send(id, label, policy)
          expected.push(label)
        }
        await s.tail
        assert.ok(worker.generation > generation, label)
      } else if (action === 'write') {
        const stdin = worker.child.stdin
        const write = stdin.write.bind(stdin)
        const entered = Promise.withResolvers()
        stdin.write = (data, callback) => {
          entered.resolve(() => write(data, callback))
          return false // backpressure alone is neither success nor failure
        }
        let accepted = false
        const sending = f.send(id, label, policy).then(() => { accepted = true })
        const flush = await entered.promise
        try {
          await assert.rejects(modes(), { code: 'busy' })
          assert.equal(accepted, false, label)
          assert.equal(s.items.some((item) => item.text === label), false, label)
        } finally { stdin.write = write; flush() }
        await sending
        expected.push(label)
      } else {
        const change = action === 'commit' || action === 'interrupt'
        const method = change ? 'stop' : 'ready'
        const original = worker[method].bind(worker)
        const entered = Promise.withResolvers(), release = Promise.withResolvers()
        worker[method] = async () => {
          worker[method] = original
          entered.resolve()
          await release.promise
          return original()
        }
        const task = action === 'control' ? modes() : f.send(id, label, change ? next : policy)
        await entered.promise
        try {
          assert.equal(Boolean(s.changing), change, label)
          assert.equal(s.admissions || 0, action === 'control' ? 0 : 1, label)
          assert.equal(s.controls || 0, action === 'control' ? 1 : 0, label)
          const competing = action !== 'control' && pick(2) ? modes() : f.send(id, 'competing change', next)
          await assert.rejects(competing, { code: 'busy' })
          if (action === 'interrupt') { await interrupt(); epoch++ }
        } finally { release.resolve() }
        if (action === 'interrupt') await assert.rejects(task, refused)
        else {
          await task
          if (change) policy = next
          if (action !== 'control') expected.push(label)
        }
      }
      await s.tail
      const head = await readHead(f.dir(id))
      assert.equal(splitHead(head).text, policy, label)
      assert.equal(s.headHash, fingerprint(head), label)
      assert.equal(s.epoch, epoch, label)
      assert.equal(s.loaded, s.worker.generation, label)
      assert.equal(f.node.last('runtime.assistant_pids').pids[id], s.worker.child.pid, label)
      assert.ok(!s.changing && !s.admissions && !s.controls && !s.running && !s.queued, label)
      assert.deepEqual((await f.calls()).map((c) => c.prompt[0].text), expected, label)
    }
    await f.node.peer.call('session.close', { session_id: id })
    assert.ok(s.closed && !s.worker && !s.loaded)
    assert.equal(f.node.last('runtime.assistant_pids').pids[id], undefined)
  }
})
