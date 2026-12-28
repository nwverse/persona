// Exercise real queue admission and recovery without starting an agent or calling a model.
import assert from 'node:assert/strict'
import { mkdirSync } from 'node:fs'
import { join } from 'node:path'
import { startFakeNode } from '../../../../../../integrations/runtime-sdk/testing/fake-node.js'
import { createQueuedInputs } from '../../../../../../integrations/antigravity/lib/queued-inputs.js'
import { createAgyRuntime } from '../../../../../../integrations/antigravity/lib/runtime.js'

const [dir, scenario] = process.argv.slice(2)
const id = '22222222-3333-4444-8555-666666666666'
const session_id = 'agy-' + id
const params = { session_id, text: 'status check', once_id: 'relay-first' }
const open = () => createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
async function withRuntime(call) {
  const node = await startFakeNode()
  const runtime = createAgyRuntime({ home: dir, agyDir: dir, socketPath: node.path,
    agyBin: join(dir, 'no-agent'), personadBin: join(dir, 'no-hub'), log: () => {} })
  try {
    runtime.start()
    await node.ready
    await call(node.peer)
  } finally {
    runtime.stop()
    node.close()
  }
}

mkdirSync(join(dir, 'brain', id), { recursive: true })
// A restored queue keeps the new input waiting without a live worker.
open().replace(id, [], [{ text: 'earlier', images: [] }])
await withRuntime(async peer => {
  assert.equal((await peer.call('session.send', params)).queued, true)
})
const queue = open()
const [, input] = queue.restore(id)
assert.equal(input.onceId, params.once_id)
if (scenario === 'running') queue.dispatch(id, input, 1, 0)
if (scenario === 'legacy') delete input.beforeDispatch
queue.clear(id)
await withRuntime(async peer => {
  await assert.rejects(peer.call('session.send', params), err => {
    process.stdout.write(JSON.stringify({ code: err.code, message: err.message, data: err.data }))
    return true
  })
})
