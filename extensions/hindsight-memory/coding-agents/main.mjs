#!/usr/bin/env bun
import { createInterface } from 'node:readline'
import { connect } from '@persona/extension'
import { adapter } from './adapter.mjs'

let active, timer, toolEnabled
async function tick() {
  try { await active.sync() }
  catch { console.error('Conversation sync failed') }
  finally { if (active) timer = setTimeout(tick, 60_000) }
}

const rpc = connect({
  id: 'hindsight-memory', version: '0.1.0',
  init({ config, info, granted, active: contributions }, hub) {
    if (!granted.hub?.includes('assistant.read') || !granted.network?.includes('config:endpoint:http') ||
        (contributions && !contributions.memory_sources?.includes('hindsight-memory'))) return
    toolEnabled = !contributions || contributions.mcp_tools?.includes('hindsightmemory_reflect')
    active = adapter(config ?? {}, hub, info.data_dir)
    if (active) timer = setTimeout(tick, 0)
  },
  namespaces: {
    memory: async (...args) => await active?.memory(...args).catch(() => null) ??
      { entries: [], tagged: true, has_more: false },
    mcp_tools: async (...args) => (toolEnabled && await active?.tool(...args).catch(() => null)) || { text: '' },
  },
}, line => {
  // Mirror the Go SDK's WithScopedMemory initialization for the TypeScript SDK.
  const frame = JSON.parse(line)
  if (active && frame.result?.protocol === 1 && frame.result.id === 'hindsight-memory') {
    frame.result.host_capabilities = [{
      name: 'memory.entries.contract',
      methods: [{ contribution: 'hindsight-memory', name: 'memory.entries', version: 2 }],
    }]
    line = JSON.stringify(frame)
  }
  process.stdout.write(line + '\n')
})

for await (const line of createInterface({ input: process.stdin })) rpc.line(line)
clearTimeout(timer)
active = undefined
await rpc.shutdown()
