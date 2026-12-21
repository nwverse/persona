import { test } from 'node:test'
import assert from 'node:assert/strict'
import { request } from 'node:http'
import { createMcpProxy } from '../lib/mcp.js'

test('stop() during startup rejects pending forSession() instead of hanging or crashing', async (t) => {
  const proxy = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  t.after(() => proxy.stop())
  const pending = proxy.forSession({ id: 'grok-chat-race-1' })
  proxy.stop()

  let timer
  const outcome = await Promise.race([
    pending.then(
      (value) => ({ status: 'fulfilled', value }),
      (reason) => ({ status: 'rejected', reason }),
    ),
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error('forSession hung after stop()')), 1000)
      timer.unref?.()
    }),
  ]).finally(() => clearTimeout(timer))

  assert.equal(outcome.status, 'rejected')
  assert.match(outcome.reason?.message ?? '', /MCP proxy closed/)
})

test('forSession() after stop() rejects cleanly on both cold and previously started proxies', async (t) => {
  // Cold proxy: stop() before any forSession() must prevent binding a new listener.
  const cold = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  t.after(() => cold.stop())
  cold.stop()
  await assert.rejects(() => cold.forSession({ id: 'grok-chat-cold' }), /MCP proxy closed/)

  // Warm proxy: stop() racing the microtask after await starting must reject cleanly, not throw TypeError.
  const warm = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  t.after(() => warm.stop())
  await warm.forSession({ id: 'grok-chat-warm-1' })
  const racing = warm.forSession({ id: 'grok-chat-warm-2' })
  warm.stop()
  await assert.rejects(racing, /MCP proxy closed/)
  await assert.rejects(() => warm.forSession({ id: 'grok-chat-warm-3' }), /MCP proxy closed/)
})

test('releasing a session while its HTTP request body is pending prevents tool execution', async (t) => {
  let calls = 0
  const proxy = createMcpProxy({
    tools: () => [],
    call: () => {
      calls++
      return { content: [] }
    },
  })
  t.after(() => proxy.stop())

  const session = { id: 'grok-chat-revoked' }
  const [server] = await proxy.forSession(session)
  const auth = server.headers.find((h) => h.name === 'Authorization')?.value
  const body = JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'probe', arguments: {} } })

  const status = await new Promise((resolve, reject) => {
    const req = request(server.url, {
      method: 'POST',
      timeout: 2000,
      headers: {
        Authorization: auth,
        'Content-Type': 'application/json',
        'Content-Length': Buffer.byteLength(body),
        Expect: '100-continue',
      },
    })
    t.after(() => req.destroy())
    req.on('error', reject)
    req.on('timeout', () => req.destroy(new Error('pending request timed out')))
    req.on('continue', () => {
      proxy.release(session)
      req.end(body)
    })
    req.on('response', (res) => {
      res.resume()
      res.on('end', () => resolve(res.statusCode))
    })
    req.flushHeaders()
  })

  assert.equal(status, 404)
  assert.equal(calls, 0)
})

test('invalid JSON returns -32700, invalid tools/call params return -32602 without calling handler, and malformed tool results are normalized', async (t) => {
  let calls = 0
  const proxy = createMcpProxy({
    tools: async () => [null, { name: 'ok', description: 'Valid tool' }, { name: '' }],
    call: async (_session, name) => {
      calls++
      if (name === 'null-res') return null
      return { content: [null, { type: 'text', text: 'hi' }, { type: 'image', data: 'AA', mime_type: 'image/jpeg' }], is_error: false }
    },
  })
  t.after(() => proxy.stop())

  const [server] = await proxy.forSession({ id: 'grok-chat-jsonrpc' })
  const headers = Object.fromEntries(server.headers.map((h) => [h.name, h.value]))
  const post = async (body) => {
    const res = await fetch(server.url, { method: 'POST', headers, body })
    return { status: res.status, json: await res.json() }
  }

  // 1. Invalid JSON body returns JSON-RPC Parse error (-32700), not HTTP 500.
  const badJson = await post('{broken')
  assert.equal(badJson.status, 200)
  assert.deepEqual(badJson.json, { jsonrpc: '2.0', id: null, error: { code: -32700, message: 'Parse error' } })

  // 2. Malformed tools/call params return -32602 without invoking call().
  for (const params of [null, {}, { name: '' }, { name: 42 }, { name: 'ok', arguments: ['bad'] }, { name: 'ok', arguments: 'bad' }]) {
    const badParams = await post(JSON.stringify({ jsonrpc: '2.0', id: 7, method: 'tools/call', params }))
    assert.equal(badParams.status, 200)
    assert.deepEqual(badParams.json, { jsonrpc: '2.0', id: 7, error: { code: -32602, message: 'Invalid params' } })
  }
  assert.equal(calls, 0)

  // 3. tools/list and tools/call tolerate null entries and nullish results.
  const listed = await post(JSON.stringify({ jsonrpc: '2.0', id: 8, method: 'tools/list' }))
  assert.equal(listed.status, 200)
  assert.deepEqual(listed.json.result, {
    tools: [{ name: 'ok', description: 'Valid tool', inputSchema: { type: 'object', properties: {} } }],
  })

  const nullRes = await post(JSON.stringify({ jsonrpc: '2.0', id: 9, method: 'tools/call', params: { name: 'null-res' } }))
  assert.equal(nullRes.status, 200)
  assert.deepEqual(nullRes.json.result, { content: [], isError: false })

  const mixedRes = await post(JSON.stringify({ jsonrpc: '2.0', id: 10, method: 'tools/call', params: { name: 'ok', arguments: {} } }))
  assert.equal(mixedRes.status, 200)
  assert.deepEqual(mixedRes.json.result, {
    content: [{ type: 'text', text: 'hi' }, { type: 'image', data: 'AA', mimeType: 'image/jpeg' }],
    isError: false,
  })
})
