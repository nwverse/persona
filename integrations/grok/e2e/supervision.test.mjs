// Run explicitly with GROK_CONTRACT_BIN. The CLI is real, the node and model are local fixtures.
import assert from 'node:assert/strict'
import { createServer } from 'node:http'
import { mkdir, mkdtemp, readFile, realpath, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createGrokRuntime } from '../lib/runtime.js'
import { readHead, splitHead } from '../lib/supervision.js'

const bin = process.env.GROK_CONTRACT_BIN

async function model(t) {
  const requests = []
  const server = createServer(async (req, res) => {
    let body = ''
    for await (const chunk of req) body += chunk
    if (req.url === '/v1/api-key') return res.end(JSON.stringify({ api_key_id: 'test', api_key_blocked: false, api_key_disabled: false, team_blocked: false }))
    if (req.url === '/v1/models') return res.end(JSON.stringify({ object: 'list', data: [{ id: 'grok-4.3', object: 'model', created: 1, owned_by: 'xai' }] }))
    if (req.url !== '/v1/chat/completions') return res.writeHead(400).end('{}')
    const { messages } = JSON.parse(body)
    requests.push(messages)
    // Manual compaction rejects a degenerate two-character summary.
    const content = 'A local test conversation asked for a simple check. The assistant confirmed the result. No changes or follow-up actions are pending. '.repeat(8)
    res.writeHead(200, { 'Content-Type': 'text/event-stream' })
    for (const [delta, finish_reason] of [[{ role: 'assistant', content }, null], [{}, 'stop']]) {
      const chunk = { id: 'test', object: 'chat.completion.chunk', created: 1, model: 'grok-4.3', choices: [{ index: 0, delta, finish_reason }] }
      res.write('data: ' + JSON.stringify(chunk) + '\n\n')
    }
    res.end('data: [DONE]\n\n')
  })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  t.after(() => { server.closeAllConnections(); server.close() })
  return { url: 'http://127.0.0.1:' + server.address().port + '/v1', requests }
}

test('Grok Build system instructions survive compaction, cold load, change and clear in the same native session', { skip: !bin, timeout: 180_000 }, async (t) => {
  const home = await realpath(await mkdtemp(join(tmpdir(), 'grok-contract-')))
  const cwd = join(home, '.persona', 'assistant')
  const grokHome = join(home, '.grok')
  await mkdir(cwd, { recursive: true })
  await writeFile(join(cwd, 'AGENTS.md'), 'Shared instructions')
  await mkdir(join(grokHome, 'rules'), { recursive: true })
  await writeFile(join(grokHome, 'rules', 'control.md'), 'GLOBAL_RULE_CONTROL')
  const { url, requests } = await model(t)
  const grokEnv = { HOME: home, PATH: '/usr/bin:/bin', TMPDIR: home, XAI_API_KEY: 'synthetic-test-only',
    GROK_XAI_API_BASE_URL: url, GROK_CLI_CHAT_PROXY_BASE_URL: url, GROK_NO_UPDATE: '1' }
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  const runtime = createGrokRuntime({ bin, home, grokHome, grokEnv, socketPath: node.path })
  t.after(async () => { await runtime.stop(); await rm(home, { recursive: true, force: true }) })
  await runtime.start()
  await node.ready
  assert.equal(node.hello.caps.supervision_policy, true)
  assert.equal(node.hello.caps.supervision_policy_rotates, undefined)
  assert.equal(requests.length, 0)
  const start = async (policy) => (await node.peer.call('session.start', { cwd, assistant: true, supervision_instructions: policy })).session.session_id
  const a = await start('CANARY_ALPHA')
  const b = await start('CANARY_BETA')
  const agent = (await node.peer.call('session.start', { cwd: home })).session.session_id
  const s = runtime.sessions.get(a)
  const native = s.raw
  const dir = join(grokHome, 'sessions', encodeURIComponent(cwd), native)
  const original = splitHead(await readHead(dir)).base
  const pids = node.last('runtime.assistant_pids').pids
  assert.ok(pids[a] && pids[b] && pids[a] !== pids[b])
  assert.equal(pids[agent], undefined)
  const turn = async (id, text, policy) => {
    const result = await node.peer.call('session.send', { session_id: id, text, supervision_instructions: policy })
    assert.equal(result.context_reset, undefined)
    const state = runtime.sessions.get(id)
    await until('turn settled', () => !state.running && !state.queued, 40_000)
    assert.ok(!state.failure, 'native turn must complete')
    const messages = requests.find((list) => list[0]?.role === 'system' && JSON.stringify(list.at(-1)).includes(text) && list[0].content.length > 2000)
    assert.ok(messages, 'model request for ' + text)
    assert.deepEqual(messages[0].content.match(/CANARY_\w+/g) || [], policy ? [policy] : [])
    assert.doesNotMatch(JSON.stringify(messages.slice(1)), /CANARY_/)
  }
  await Promise.all([turn(a, 'TURN_ALPHA', 'CANARY_ALPHA'), turn(b, 'TURN_BETA', 'CANARY_BETA'), turn(agent, 'TURN_AGENT')])
  assert.ok(requests.some((list) => list.some((m) => m.role === 'user' && JSON.stringify(m).includes('GLOBAL_RULE_CONTROL'))))
  await s.worker.raw('_x.ai/compact_conversation', { sessionId: s.raw })
  await turn(a, 'TURN_COMPACT', 'CANARY_ALPHA')
  s.worker.child.kill()
  await until('worker exited', () => !s.loaded)
  await turn(a, 'TURN_COLD', 'CANARY_ALPHA')
  await turn(a, 'TURN_CHANGE', 'CANARY_CHANGED')
  await s.worker.raw('_x.ai/compact_conversation', { sessionId: native })
  await turn(a, 'TURN_RECOMPACT', 'CANARY_CHANGED')
  await turn(a, 'TURN_CLEAR', '')
  assert.equal(await readHead(dir), original)
  s.worker.child.kill()
  await until('demoted worker exited', () => !s.loaded)
  await turn(a, 'TURN_AFTER_DEMOTION', '')
  assert.equal(await readHead(dir), original)
  assert.equal(runtime.sessions.get(a).raw, native)
  await node.peer.call('session.close', { session_id: b })
  const bDir = join(grokHome, 'sessions', encodeURIComponent(cwd), runtime.sessions.get(b).raw)
  assert.doesNotMatch(await readHead(bDir), /CANARY_/)
  assert.equal(await readFile(join(cwd, 'AGENTS.md'), 'utf8'), 'Shared instructions')
})
