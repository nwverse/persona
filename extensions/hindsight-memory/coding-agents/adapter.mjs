import { official } from './official.mjs'

export function adapter(config, hub, data, open = official) {
  const { enabled, trial, endpoint, shared_project: project, owner_conversation: conversation, since } = config
  if (enabled !== true || !data || !project || !conversation || !Number.isFinite(Date.parse(since)) ||
      !/^[a-f0-9]{14}$/.test(trial) || !/^http:\/\/127\.0\.0\.1:\d+$/.test(endpoint)) return

  // One explicitly bound owner conversation per trial. Never infer ownership from a title.
  async function allowed() {
    let offset = 0
    do {
      const page = await hub.call('assistant.conversations', { since, include_archived: true, offset })
      const row = page.items.find(c => c.id === conversation)
      if (row) return row.origin === 'user' && row.project === project && !row.main && !row.space && row
      if (page.next_offset && page.next_offset <= offset) return false
      offset = page.next_offset
    } while (offset)
    return false
  }

  let client
  async function engine() {
    client ??= open({ ...config, data, project, conversation }).catch(err => { client = undefined; throw err })
    return client
  }

  let lastUpdate
  async function sync() {
    const current = await allowed()
    if (!current || !current.updated || current.updated === lastUpdate) return
    const rows = []
    let after_seq
    do {
      const page = await hub.call('assistant.messages', { id: conversation, since, after_seq })
      if (page.next_seq != null && page.next_seq <= (after_seq ?? -1)) throw Error('Invalid cursor')
      rows.push(...page.messages.filter(m => m.role === 'assistant'
        ? !m.origin && m.sender_kind !== 'system'
        : m.role === 'user' && m.origin === 'human_direct' && m.sender_kind === 'human'))
      after_seq = page.next_seq
    } while (after_seq != null)
    if (!rows.some(m => m.role === 'user')) return
    if ((await allowed())?.updated !== current.updated) return
    await (await engine()).retain(rows)
    lastUpdate = current.updated
  }

  async function memory(method, p) {
    const entries = []
    const page = { entries, tagged: true, has_more: false }
    if (p.contract_version != null) {
      if (p.contract_version !== 2 || p.dataset_id !== trial) return page
      Object.assign(page, { contract_version: 2, dataset_id: trial })
      if (p.scope !== 'owner' || p.visibility !== 'private' || p.project !== project) return page
    }
    if (method === 'entries' && p.contribution === 'hindsight-memory' && !p.after && p.caller_scene === 'owner_leader' &&
        (!p.space || p.space === 'main') && !p.all_shared_projects && p.projects?.length === 1 && p.projects[0] === project && await allowed()) {
      const api = await engine()
      const text = await api.context(p.query)
      if (text) entries.push({
        id: p.query ? 'recall' : 'opening', text: text.replaceAll('hindsight_reflect', 'hindsightmemory_reflect'),
        standing: !p.query, status: 'active', where: { mode: 'limited', places: [{ kind: 'task', id: conversation }] },
      })
    }
    return page
  }

  async function tool(method, p) {
    if (method === 'call' && p.conversation_id === conversation && p.contribution === 'hindsightmemory_reflect' &&
        p.args?.query?.trim() && await allowed()) {
      const api = await engine()
      return { text: await api.reflect(p.args.query) }
    }
    return { text: '' }
  }

  return { sync, memory, tool }
}
