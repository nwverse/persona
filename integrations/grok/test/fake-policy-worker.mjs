#!/usr/bin/env node
import { randomUUID } from 'node:crypto'
import { appendFileSync, existsSync, mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const home = process.env.GROK_HOME
const fault = (name) => existsSync(join(home, name))
if (process.argv[2] === '--version') {
  console.log(fault('wrong-build') ? 'grok 1.0.122 (unknown)' : 'grok 1.0.122 (6601fc1d2a9d)')
  process.exit(0)
}
if (process.argv.slice(2).join(' ') !== 'agent --no-leader stdio') process.exit(1)
const reply = (id, result) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result }) + '\n')
let pending
createInterface({ input: process.stdin }).on('line', (line) => {
  const { id, method, params } = JSON.parse(line)
  const { cwd, _meta = {} } = params
  if (method === 'initialize') return reply(id, {
    _meta: { grokShell: true, agentVersion: fault('wrong-acp') ? '0' : '1.0.122' },
    agentCapabilities: { loadSession: true, sessionCapabilities: { close: {} }, _meta: { 'x.ai/hooks': { blockingEvents: ['pre_tool_use'] } } },
  })
  if (method === 'session/new' || method === 'session/load') {
    const sessionId = params.sessionId || randomUUID()
    const dir = join(home, 'sessions', encodeURIComponent(cwd), sessionId)
    mkdirSync(dir, { recursive: true })
    const system = join(dir, 'system_prompt.txt')
    if (method === 'session/new' || _meta.systemPromptOverride) {
      let content = _meta.systemPromptOverride || 'Native instructions'
      if (_meta.rules) content += '\n\n<human_rules>\n' + _meta.rules + '\n</human_rules>'
      if (fault('ignore') || content.includes('IGNORED_POLICY')) content = 'Native instructions'
      writeFileSync(system, content)
      writeFileSync(join(dir, 'chat_history.jsonl'), JSON.stringify({ type: 'system', content }) + '\n')
      writeFileSync(join(dir, 'summary.json'), JSON.stringify({ info: { id: sessionId, cwd }, updated_at: new Date().toISOString() }))
    }
    return reply(id, { sessionId })
  }
  if (method === 'session/set_config_option' && params.value === 'fail-and-break-rollback') {
    writeFileSync(join(home, 'wrong-acp'), '')
    return reply(id, {})
  }
  if (method === 'session/prompt') {
    appendFileSync(join(home, 'calls'), JSON.stringify({ pid: process.pid, ...params }) + '\n')
    if (params.prompt[0].text === 'hold') { pending = id; return }
  }
  if (method === 'session/cancel') { if (pending) reply(pending, { stopReason: 'cancelled' }); return }
  reply(id, {})
})
