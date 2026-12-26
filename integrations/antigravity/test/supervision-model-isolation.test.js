import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { POLICY_DIR_NAME } from '../lib/policy.js'
import { createAgyRuntime } from '../lib/runtime.js'

const RAW = '22222222-3333-4444-8555-666666666666'
const SESSION = `agy-${RAW}`
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))
const SLOW = 15_000
const at = '2026-01-01T00:00:00Z'

const SUP_INPUT = '<persona-context kind="message-source" title="">\n{"kind":"supervision","relay_id":"relay-sup-1"}\n</persona-context>\nCheck task progress.'

const nativeRecord = (step) => ({
  type: `CORTEX_STEP_TYPE_${step.type}`,
  metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
  ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
  ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
})

async function setup(t, { snapshotExtra = {}, beforeStart } = {}) {
  const baseRecords = [
    { step_index: 0, type: 'USER_INPUT', content: 'First prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'First answer', model: 'gemini-neon-high' },
  ].map((step) => ({ ...step, status: 'DONE', created_at: at }))
  const promptPlan = [{ export: true, reply: 'Done.' }, { export: true, reply: 'Done 2.' }]

  const home = mkdtempSync(join(tmpdir(), 'agy-sup-model-iso-'))
  const config = join(home, 'config')
  const brain = join(config, 'brain', RAW)
  const logs = join(brain, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), baseRecords.map((r) => JSON.stringify(r)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({
    status: 'CASCADE_RUN_STATUS_IDLE',
    models: [
      { modelId: 'gemini-neon-high', name: 'Gemini Neon (High)' },
      { modelId: 'gemini-neon-low', name: 'Gemini Neon (Low)' },
      { modelId: 'gemini-helium-high', name: 'Gemini Helium (High)' },
      { modelId: 'gemini-carbon-high', name: 'Gemini Carbon (High)' },
    ],
    promptPlan,
    trajectory: { cascadeId: RAW, steps: baseRecords.map(nativeRecord) },
    ...snapshotExtra,
  }))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', baseRecords.length, 'Supervision isolation', JSON.stringify([`file://${home}`]), new Date().toISOString())

  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)
  beforeStart?.({ home, config, brain })

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home, agyDir: config, agyBin: binary, policyRoot: join(config, POLICY_DIR_NAME), socketPath: node.path,
    log: () => {}, pendingModelCheckMs: 50,
  })
  runtime.start()
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  await node.ready
  await until('initial inventory', () => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === SESSION), SLOW)

  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  const modelCalls = () => calls().filter((c) => c.method === 'session/set_model').map((c) => c.params?.modelId)
  const prompts = () => calls().filter((c) => c.method === 'session/prompt')

  return { brain, node, modelCalls, prompts, row }
}

// Supervision is a delivery source, not a model boundary: a supervision-source turn applies an explicit model and
// effort exactly like an ordinary turn. The old temporary_model field is no longer read or emitted.
test('a supervision-source turn applies explicit model and effort like a normal turn and ignores temporary_model', async (t) => {
  const { brain, node, modelCalls, prompts, row } = await setup(t, {
    snapshotExtra: {
      emitConfigUpdateOnModel: true,
      resumeDefaults: { model: 'gemini-neon-low' },
    },
    beforeStart: ({ brain: b }) => {
      writeFileSync(join(b, '.persona-model'), 'gemini-neon-low\n')
    },
  })

  await node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-neon-low', effort: 'low' })
  await until('owner model/effort listed', () => row()?.model === 'gemini-neon-low' && row()?.effort === 'low', SLOW)
  const beforeCalls = modelCalls().length

  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-helium-high',
    effort: 'high',
  })
  await until('supervision turn applied the explicit model', () =>
    prompts().length === 1 && row()?.model === 'gemini-helium-high' && row()?.effort === 'high' &&
    readFileSync(join(brain, '.persona-model'), 'utf8').trim() === 'gemini-helium-high', SLOW)
  assert.deepEqual(modelCalls().slice(beforeCalls), ['gemini-helium-high'])
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-helium-high')
  if (existsSync(join(brain, '.persona-session.json'))) {
    const saved = JSON.parse(readFileSync(join(brain, '.persona-session.json'), 'utf8'))
    assert.equal(saved.model, 'gemini-helium-high')
    assert.equal(saved.explicit_model, 'gemini-helium-high')
    assert.equal(saved.mode_info?.effort, 'high')
  }
  assert.equal(row()?.model, 'gemini-helium-high')
  assert.equal(row()?.effort, 'high')

  // The legacy flag must be inert: it triggers neither a restore switch nor dirty-state bookkeeping.
  const beforeSecond = modelCalls().length
  await node.peer.call('session.send', {
    session_id: SESSION,
    text: SUP_INPUT,
    model: 'gemini-carbon-high',
    effort: 'high',
    temporary_model: true,
  })
  await until('second turn settled', () =>
    prompts().length === 2 && row()?.model === 'gemini-carbon-high' &&
    readFileSync(join(brain, '.persona-model'), 'utf8').trim() === 'gemini-carbon-high', SLOW)
  assert.deepEqual(modelCalls().slice(beforeSecond), ['gemini-carbon-high'])
  assert.equal(readFileSync(join(brain, '.persona-model'), 'utf8').trim(), 'gemini-carbon-high')
  assert.equal(row()?.model, 'gemini-carbon-high')
})
