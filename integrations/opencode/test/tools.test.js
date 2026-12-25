// A conversation has its tools before its first message and keeps them while it runs. Against a stand-in for OpenCode, or
// the real one scripts/ci/opencode-contract.mjs names, with a local model.
import assert from 'node:assert/strict'
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeCompanion } from '../lib/companion.js'
import { environment, fakeModel } from './real-acp-fixture.mjs'

const real = process.env.OPENCODE_CONTRACT_BIN
const here = (name) => fileURLToPath(new URL(name, import.meta.url))
const probe = { name: 'probe', description: 'Return the test conversation identity', input_schema: { type: 'object', properties: {} } }

async function fixture(t, platform = process.platform) {
  const home = mkdtempSync(join(tmpdir(), 'opencode-tools-')), cwd = join(home, 'work'), record = join(home, 'record')
  mkdirSync(cwd); writeFileSync(record, '')
  const env = { ...(real ? environment(home, (await fakeModel(t)).url) : process.env), HOME: home, FAKE_OPENCODE_RECORD: record }
  delete env.PERSONA_HOME
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'], tools: [probe] }), program = join(home, 'persona.mjs')
  const actual = Object.getOwnPropertyDescriptor(process, 'platform')
  Object.defineProperty(process, 'platform', { ...actual, value: platform })
  const companion = createOpencodeCompanion({ home, env, personadBin: program, socketPath: node.path, retryMs: 20, pushDelayMs: 5,
    ...(real ? { bin: real } : { bin: process.execPath, args: [here('./fake-acp-worker.mjs')] }),
    openDb: async () => ({ all: () => [], close() {} }), discoverModels: async () => [{ providerID: 'test', id: 'test-model', name: 'Test Model' }] })
  Object.defineProperty(process, 'platform', actual)
  t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
  await companion.start(); await node.ready
  // Who a tool call of the conversation acted as, and by which process: its own ('process') or the companion's.
  const used = async (id) => {
    const own = () => readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line)).filter((r) => r.tool)
    const before = [own().length, node.toolCalls.length], s = companion.live.get(id)
    await node.peer.call('session.send', { session_id: id, text: real ? `PROBE_IDENTITY ${before}` : 'probe' })
    await until('the turn', () => !s.running && !s.queued, 40_000)
    assert.equal(s.turnError, '')
    return [...own().slice(before[0]).map((r) => ['process', r.session === id && r.above.includes(s.worker.acp.pid)]),
      ...node.toolCalls.slice(before[1]).map((r) => ['companion', r.session_id === id && r.assistant])]
  }
  const start = async () => (await node.peer.call('session.start', { cwd, assistant: true })).session.session_id
  return { home, program, companion, used, start }
}

test('a conversation has its tools whatever the program on this computer is', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t), write = (text) => { writeFileSync(f.program, text); chmodSync(f.program, 0o755) }
  const programs = {
    missing: () => {},
    'cannot be run': () => { write('#!/bin/sh\n'); chmodSync(f.program, 0o644) },
    'exits at once': () => write('#!/bin/sh\nexit 1\n'),
    'older than the plain list': () => write(`#!${process.execPath}\nprocess.env.FAKE_PERSONA = 'old'\nimport(${JSON.stringify(here('./fake-persona.mjs'))})\n`),
    'a directory': () => { rmSync(f.program); mkdirSync(f.program) },
  }
  for (const [what, make] of Object.entries(programs)) {
    make()
    const id = await f.start()
    assert.deepEqual(await f.used(id), [['companion', true]], what)
    assert.deepEqual(await f.used(id), [['companion', true]], `${what}, again`)
  }
  rmSync(f.program, { recursive: true })
  copyFileSync(here('./fake-persona.mjs'), f.program); chmodSync(f.program, 0o755)
  assert.deepEqual(await f.used(await f.start()), [['process', true]], 'this one')
})

test('a conversation whose tools end gets them back with its next message', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t)
  copyFileSync(here('./fake-persona.mjs'), f.program); chmodSync(f.program, 0o755)
  const id = await f.start(), s = f.companion.live.get(id), worker = s.worker.acp.pid
  assert.deepEqual(await f.used(id), [['process', true]])
  for (const still of ['process', 'process', 'companion']) {
    if (still === 'companion') rmSync(f.program)
    const pid = s.toolsPid
    process.kill(pid, 'SIGKILL')
    await until('the tools end', () => { try { process.kill(pid, 0) } catch { return true } })
    assert.deepEqual(await f.used(id), [[still, true]])
  }
  assert.equal(s.worker.acp.pid, worker, 'the conversation itself runs on')
  assert.equal(existsSync(f.program), false)
})

test('where a caller cannot be told, a resumed conversation gets a new address and the old one stays closed', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t, 'win32'), id = await f.start(), s = f.companion.live.get(id), old = []
  for (let i = 0; i < 3; i++) {
    assert.deepEqual(await f.used(id), [['companion', true]])
    old.push(s.mcpRoute)
    await f.companion.assistantWorkers.discard(s.worker)
  }
  assert.deepEqual(await f.used(id), [['companion', true]])
  for (const { url, headersObject } of old) assert.equal((await fetch(url, { method: 'POST', headers: headersObject, body: '{}' })).status, 404)
})
