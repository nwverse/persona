import assert from 'node:assert/strict'
import { test } from 'node:test'
import { parseConfig } from '../lib/config.js'

const bad = (override) => parseConfig({
  profiles: [{ id: 'x', mode: 'cloud', api_key: 'env:K', ...override }],
}).problems[0]

test('parseConfig rejects NUL bytes in custom headers', () => {
  assert.match(bad({ headers: { 'X-Trace': 'ok\0injected' } }) ?? '', /headers\.X-Trace/)
})

test('parseConfig rejects non-plain-object headers, model_headers, list, and start sections', () => {
  assert.match(bad({ headers: ['x'] }) ?? '', /headers/)
  assert.match(bad({ headers: 'x' }) ?? '', /headers/)
  assert.match(bad({ model_headers: ['env:K'] }) ?? '', /model_headers/)
  assert.match(bad({ model_headers: 'env:K' }) ?? '', /model_headers/)
  assert.match(bad({ list: ['sessions'] }) ?? '', /list/)
  assert.match(bad({ list: 'bad' }) ?? '', /list/)
  assert.match(bad({ start: [] }) ?? '', /start/)
  assert.match(bad({ start: 'agent-1' }) ?? '', /start/)
})

test('parseConfig rejects non-string profile IDs, base_url, start fields, and agent/session IDs', () => {
  assert.match(bad({ id: 123 }) ?? '', /id/)
  assert.match(bad({ id: true }) ?? '', /id/)
  assert.match(bad({ mode: 'self', base_url: ['https://ma.example.com'] }) ?? '', /base_url/)
  assert.match(bad({ base_url: 42 }) ?? '', /base_url/)
  assert.match(bad({ start: { agent: 123 } }) ?? '', /start\.agent/)
  assert.match(bad({ start: { agent: 'agent-1', environment_id: true } }) ?? '', /start\.environment_id/)
  assert.match(bad({ start: { agent: 'agent-1', launcher: 99 } }) ?? '', /start\.launcher/)
  assert.match(bad({ agents: [123] }) ?? '', /agents/)
  assert.match(bad({ sessions: [false] }) ?? '', /sessions/)
})
