import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { turnEndLine, workOf, workWithoutReply } from '../lib/turn-end.js'

// Every word a fixture gives the turn has this in it, so that a line that carried any of them would show it.
const WORDS = 'synthetic'
const input = { type: 'USER_INPUT', content: `${WORDS} request` }
const says = (content) => ({ type: 'PLANNER_RESPONSE', content })
const calls = (name, content) => ({ type: 'PLANNER_RESPONSE', content, tool_calls: [{ name, args: { CommandLine: WORDS } }] })
const result = { type: 'GENERIC', content: `${WORDS} output` }

test('a turn has a reply when words stand after its last tool call', () => {
  const cases = [
    ['worked, then nothing', [input, says(WORDS), calls('run_command', WORDS), result], { reply: 0, tools: 1, last: 'tool_use' }],
    ['worked, then only thought', [input, calls('run_command'), result, { type: 'PLANNER_RESPONSE', thinking: WORDS }], { reply: 0, tools: 1, last: 'thinking' }],
    ['worked, then replied', [input, calls('run_command'), result, says('好的。')], { reply: 3, tools: 1, last: 'thinking' }],
    ['replied, then closed the round', [input, calls('run_command'), result, says('Done.'), calls('mcp_persona_supervision_finish'), result], { reply: 5, tools: 2, last: 'tool_use' }],
    ['only the latest input counts', [input, says('Done.'), input, calls('run_command'), result], { reply: 0, tools: 1, last: 'tool_use' }],
    ['nothing at all', [input], { reply: 0, tools: 0, last: 'none' }],
  ]
  for (const [name, steps, want] of cases) assert.deepEqual(workOf(steps), want, name)
})

test('only a turn that worked, was not stopped and owes a reply counts', () => {
  const turn = { liveSteps: [input, calls('run_command'), result], streamingText: ' ' }
  assert.deepEqual(workWithoutReply(turn, 'end_turn'), { reply: 0, tools: 1, last: 'tool_use' })
  for (const [name, change, stop] of [
    ['stopped', {}, 'cancelled'],
    ['its reply was handed over', { yielded: true }],
    ['a compaction', { compaction: true }],
    ['a silent finish', { silentFinishReady: true }],
    ['a reply still streaming', { streamingText: 'Done.' }],
    ['a reply before the call that closes the round', { liveSteps: [...turn.liveSteps, says('Done.'), calls('supervision_finish'), result] }],
    ['nothing done', { liveSteps: [input] }],
  ]) assert.equal(workWithoutReply({ ...turn, ...change }, stop), undefined, name)
})

test('the line is one line of bare words, whatever the names are', () => {
  const line = turnEndLine({ reply: 0, tools: 2, last: 'tool_use' }, {
    launcher: 'my "own"\nlauncher', asked: 'claude-sonnet-5-6', stop: 'a reason of a gateway', recorded: 0, background: false, elapsedMs: 64000.4,
  })
  assert.equal(line, 'turn_end_without_text runtime=agy launcher=my__own__launcher asked_model=claude-sonnet-5-6 reported_model=- ' +
    'stop=other tools=2 last_step=tool_use runtime_text_chars=0 background=false elapsed_ms=64000')
})

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`

// turn runs one turn of the companion on a fake Antigravity and is what it logged about its end. record: the steps
// Antigravity's own record has of it.
async function turn(t, updates, { record, stop, channel } = {}) {
  const directory = mkdtempSync(join(tmpdir(), 'agy-end-')), logs = []
  writeFileSync(join(directory, 'updates.jsonl'), '')
  writeFileSync(join(directory, 'calls.jsonl'), '')
  const win = process.platform === 'win32', binary = join(directory, 'agy'), brain = join(directory, 'config/brain', RAW)
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${directory}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(brain, '.system_generated/logs'), { recursive: true })
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ ...(win ? { agyBin: process.execPath, agyArgs: [FAKE, directory, 'acp'] } : { agyBin: binary }),
    agyDir: join(directory, 'config'), home: directory, socketPath: node.path, log: (line) => logs.push(String(line)), transient401RetryDelayMs: 20,
    fetchImpl: async () => new Response(JSON.stringify({ models: [] })) })
  t.after(async () => { await runtime.stop(); rmSync(directory, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory, ...channel && { channel } })
  const status = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)?.status
  await until('the session is listed', status)
  await node.peer.call('session.send', { session_id: SESSION, text: `${WORDS} request`, client_msg_id: 'm1', model: 'test-model', ...channel && { channel } })
  await until('the prompt is sent', () => readFileSync(join(directory, 'calls.jsonl'), 'utf8').includes('session/prompt'))
  if (record) {
    const at = new Date().toISOString()
    writeFileSync(join(brain, '.system_generated/logs/transcript.jsonl'), record.map((step, i) =>
      JSON.stringify({ step_index: i, source: step.type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', status: 'DONE', created_at: at, ...step })).join('\n') + '\n')
  }
  for (const update of updates) appendFileSync(join(directory, 'updates.jsonl'), `${JSON.stringify(update)}\n`)
  if (stop) {
    await new Promise((resolve) => setTimeout(resolve, 100))
    const stopped = node.peer.call('session.interrupt', { session_id: SESSION })
    appendFileSync(join(directory, 'updates.jsonl'), `${JSON.stringify({ end: true, stopReason: 'cancelled' })}\n`)
    await stopped
  }
  await until('the turn ends', () => status() !== 'working')
  await new Promise((resolve) => setTimeout(resolve, 150))
  assert.ok(!logs.some((line) => line.includes('turn_end_without_text') && line.includes(WORDS)), 'the line has words of the turn')
  return logs.filter((line) => line.includes('turn_end_without_text'))
}

const tool = [
  { sessionUpdate: 'tool_call', toolCallId: 'c1', title: 'run_command', rawInput: { CommandLine: WORDS } },
  { sessionUpdate: 'tool_call_update', toolCallId: 'c1', status: 'completed', rawOutput: `${WORDS} output` },
]
const text = (words) => ({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: words } })
const silent = [
  { sessionUpdate: 'tool_call', toolCallId: 'c2', title: 'mcp_persona_supervision_finish', rawInput: { visibility: 'silent' } },
  { sessionUpdate: 'tool_call_update', toolCallId: 'c2', status: 'completed', rawOutput: '{"visibility":"silent"}' },
]
const line = (stop, chars, launcher = 'agy') => new RegExp(`^conversation 11111111: turn_end_without_text runtime=agy launcher=${launcher} asked_model=test-model reported_model=- stop=${stop} tools=1 last_step=tool_use runtime_text_chars=${chars} background=false elapsed_ms=\\d+$`)

for (const [name, updates, options, want] of [
  ['worked and ended with nothing', [...tool, { end: true }], {}, line('end_turn', 0)],
  ['reached a limit', [...tool, { end: true, stopReason: 'max_tokens' }], {}, line('max_tokens', 0)],
  ['has a reply in its own record that did not come', [...tool, { end: true }], { record: [input, calls('run_command'), result, says('Done.')] }, line('end_turn', 5)],
  ['ran on a channel of its own', [...tool, { end: true }], { channel: { id: 'gw-work', auth_mode: 'gemini-api-key', rev: 'r1',
    env: { GOOGLE_GEMINI_BASE_URL: 'http://127.0.0.1:9', GEMINI_API_KEY: 'test-key' } } }, line('end_turn', 0, 'gw-work')],
  ['was stopped by the user', tool, { stop: true }],
  ['Antigravity cancelled itself', [...tool, { end: true, stopReason: 'cancelled' }], {}],
  ['replied', [...tool, text(`${WORDS} reply`), { end: true }], {}],
  ['finished silently', [...tool, ...silent, { end: true }], {}],
]) {
  test(`a turn that ${name} ${want ? 'is logged with why' : 'leaves no line'}`, { timeout: 15_000 }, async (t) => {
    const lines = await turn(t, updates, options)
    assert.equal(lines.length, want ? 1 : 0, lines.join('\n'))
    if (want) assert.match(lines[0], want)
  })
}
