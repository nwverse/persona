import assert from 'node:assert/strict'
import { test } from 'node:test'
import { GrokAcp } from '../lib/acp.js'

const SCRIPT = `
const { createInterface } = require('node:readline');
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...v }) + '\\n');
let pending;
createInterface({ input: process.stdin }).on('line', (line) => {
  const v = JSON.parse(line);
  if (v.method === 'initialize') send({ id: v.id, result: { agentCapabilities: { _meta: { 'x.ai/hooks': { blockingEvents: process.env.NO_HOOKS ? [] : ['pre_tool_use'] } } } } });
  else if (v.method === 'exit') process.exit(1);
  else if (v.method === 'permission') { pending = v.id; send({ id: 'reverse1', method: 'session/request_permission', params: { options: [{ kind: 'allow_once', optionId: 'yes' }] } }); }
  else if (v.id === 'reverse1') send({ id: pending, result: v });
  else if (v.id !== undefined) send({ id: v.id, result: v.params });
});
`

test('Grok transport rejects in-flight requests on exit and initializes a successor', async (t) => {
  const acp = new GrokAcp({ bin: process.execPath, args: ['-e', SCRIPT] })
  t.after(() => acp.stop())
  await acp.ready()
  assert.equal(acp.generation, 1)
  await assert.rejects(acp.call('exit', {}), /Grok exited/)
  assert.deepEqual(await acp.call('echo', { value: 1 }), { value: 1 })
  assert.equal(acp.generation, 2)
})

test('an unhandled reverse permission request never silently approves a tool', async (t) => {
  const acp = new GrokAcp({ bin: process.execPath, args: ['-e', SCRIPT] })
  t.after(() => acp.stop())
  const reply = await acp.call('permission', {})
  assert.equal(reply.result, undefined)
  assert.match(reply.error.message, /Unsupported Grok request/)
})

test('a Grok version lacking mandatory tool hooks is refused', async (t) => {
  const acp = new GrokAcp({ bin: process.execPath, args: ['-e', SCRIPT], env: { ...process.env, NO_HOOKS: '1' } })
  t.after(() => acp.stop())
  await assert.rejects(acp.ready(), /does not support the tool hooks/)
  assert.equal(acp.child, null)
})

test('GrokAcp ignores non-object JSON stdout lines and rejects null initialize replies', async (t) => {
  const noisy = `
    const { createInterface } = require('node:readline');
    process.stdout.write('null\\n42\\n[]\\n"str"\\n');
    createInterface({ input: process.stdin }).on('line', (line) => {
      const v = JSON.parse(line);
      process.stdout.write('null\\n');
      if (v.method === 'initialize') {
        const result = process.env.NULL_INIT ? null : { agentCapabilities: { _meta: { 'x.ai/hooks': { blockingEvents: ['pre_tool_use'] } } } };
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: v.id, result }) + '\\n');
      } else if (v.id !== undefined) {
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: v.id, result: v.params }) + '\\n');
      }
    });
  `
  const acp = new GrokAcp({ bin: process.execPath, args: ['-e', noisy] })
  t.after(() => acp.stop())
  await acp.ready()
  assert.deepEqual(await acp.call('echo', { ok: true }), { ok: true })

  const badInit = new GrokAcp({ bin: process.execPath, args: ['-e', noisy], env: { ...process.env, NULL_INIT: '1' } })
  t.after(() => badInit.stop())
  await assert.rejects(badInit.ready(), /does not support the tool hooks/)
  assert.equal(badInit.child, null)
})

test('GrokAcp cleans up pending entries on write errors, closes readline on lost, and shares in-flight stop()', async (t) => {
  const trapScript = `
    const { createInterface } = require('node:readline');
    process.on('SIGTERM', () => {});
    process.on('SIGUSR2', () => process.exit(0));
    createInterface({ input: process.stdin }).on('line', (line) => {
      const v = JSON.parse(line);
      if (v.method === 'initialize') {
        process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: v.id, result: { agentCapabilities: { _meta: { 'x.ai/hooks': { blockingEvents: ['pre_tool_use'] } } } } }) + '\\n');
      }
    });
  `
  const acp = new GrokAcp({ bin: process.execPath, args: ['-e', trapScript] })
  t.after(async () => {
    try { child?.kill('SIGKILL') } catch {}
    await acp.stop()
  })
  await acp.ready()
  const child = acp.child
  assert.ok(child)

  const originalWrite = child.stdin.write.bind(child.stdin)
  child.stdin.write = () => { throw new Error('broken pipe') }
  await assert.rejects(acp.raw('echo', {}), /broken pipe/)
  assert.equal(acp.pending.size, 0, 'synchronous write failure must clean up pending map and timer')
  child.stdin.write = originalWrite

  const stop1 = acp.stop()
  const stop2 = acp.stop()
  let stop2Resolved = false
  stop2.then(() => { stop2Resolved = true })
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(child.stdout.listenerCount('data'), 0, 'lost() must close stdout readline interface')
  assert.equal(stop2Resolved, false, 'concurrent stop() must wait for the child process to exit')
  child.kill('SIGUSR2')
  await Promise.all([stop1, stop2])
})

test('GrokAcp handles unwritable or throwing stdin in answer(), notify(), and raw() without unhandled rejections', async (t) => {
  const logs = []
  const unhandled = []
  const onUnhandled = (reason) => unhandled.push(reason)
  process.on('unhandledRejection', onUnhandled)
  t.after(() => process.off('unhandledRejection', onUnhandled))

  const acp = new GrokAcp({
    bin: process.execPath,
    args: ['-e', SCRIPT],
    log: (msg) => logs.push(msg),
    request: async () => ({ outcome: { outcome: 'cancelled' } }),
  })
  t.after(() => acp.stop())

  // 1. answer() throwing on broken stdin must not reject or leak an unhandledRejection.
  await acp.ready()
  const child1 = acp.child
  assert.ok(child1)
  child1.stdin.write = () => { throw new Error('broken pipe in answer') }
  await assert.doesNotReject(acp.answer(child1, { id: 'rev-1', method: 'session/request_permission', params: {} }))
  assert.equal(acp.child, null, 'failed answer write should transition child to lost')
  assert.equal(unhandled.length, 0)

  // 2. notify() throwing on broken stdin must not throw synchronously and should mark child lost.
  await acp.ready()
  const child2 = acp.child
  assert.ok(child2)
  child2.stdin.write = () => { throw new Error('broken pipe in notify') }
  assert.equal(acp.notify('session/cancel', { sessionId: 's1' }), false)
  assert.equal(acp.child, null, 'failed notify write should transition child to lost')

  // 3. ended stdin (writableEnded === true) must be rejected before calling write().
  await acp.ready()
  const child3 = acp.child
  assert.ok(child3)
  let wroteAfterEnd = false
  child3.stdin.write = () => { wroteAfterEnd = true; return true }
  Object.defineProperty(child3.stdin, 'writableEnded', { value: true, configurable: true })
  assert.equal(acp.notify('session/cancel', { sessionId: 's1' }), false)
  await assert.rejects(acp.raw('echo', {}), /not connected/)
  await assert.doesNotReject(acp.answer(child3, { id: 'rev-2', method: 'session/request_permission', params: {} }))
  assert.equal(wroteAfterEnd, false, 'must not write to an ended stdin stream')
  assert.ok(logs.length > 0)
  assert.equal(unhandled.length, 0)
})
