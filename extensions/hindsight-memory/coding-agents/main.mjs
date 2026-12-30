#!/usr/bin/env bun
import { main } from '@persona/extension'
import { adapter } from './adapter.mjs'

let active
async function tick() {
  try { await active.sync() }
  catch { console.error('Conversation sync failed') }
  finally { setTimeout(tick, 60_000) }
}

await main({
  id: 'hindsight-memory', version: '0.1.0',
  init({ config, info, granted, active: contributions }, hub) {
    if (!granted.hub?.includes('assistant.read') || !granted.network?.includes('config:endpoint:http') ||
        (contributions && !contributions.memory_sources?.includes('hindsight-memory'))) return
    active = adapter(config ?? {}, hub, info.data_dir)
    if (active) setTimeout(tick, 0)
  },
  namespaces: {
    memory: async (...args) => await active?.memory(...args).catch(() => null) ??
      { entries: [], tagged: true, has_more: false },
    mcp_tools: async (...args) => await active?.tool(...args).catch(() => null) ?? { text: '' },
  },
})
