import { official, prune } from './official.mjs'

export function adapter(config, hub, data, open = official, cleanup = prune) {
  const { enabled, trial, endpoint, allowed_projects, since, forget_conversations = [] } = config
  if (enabled !== true || !data || !Array.isArray(allowed_projects) || !Number.isFinite(Date.parse(since)) ||
      !/^[a-f0-9]{14}$/.test(trial) || !/^http:\/\/127\.0\.0\.1:\d+$/.test(endpoint)) return

  const projects = allowed_projects.filter(p => p.trim())
  const owner = ['', ...projects] // Empty project denotes the private main conversation.
  const options = { ...config, data }
  const engine = (conversation, project, read = owner) => open({ ...options, project, conversation, read })

  async function inventory() {
    const rows = new Map()
    let offset = 0
    do {
      const page = await hub.call('assistant.conversations', { since, include_archived: true, offset })
      for (const c of page.items) {
        if (c.origin !== 'user' || c.space || forget_conversations.includes(c.id)) continue
        if (c.main ? !c.project : projects.includes(c.project)) rows.set(c.id, c)
      }
      if (page.next_offset && page.next_offset <= offset) throw Error('Invalid cursor')
      offset = page.next_offset
    } while (offset)
    return rows
  }

  const synced = new Map()
  async function sync() {
    const conversations = await inventory()
    await cleanup(options, owner, forget_conversations, conversations)
    let failed = false
    for (const [id, row] of conversations) {
      if (!row.updated || (synced.get(id)?.updated === row.updated && synced.get(id).project === row.project)) continue
      try {
        await send(row)
      } catch { failed = true }
    }
    if (failed) throw Error('Conversation sync failed')
  }

  async function send(row) {
    const rows = []
    let after_seq
    do {
      const page = await hub.call('assistant.messages', { id: row.id, since, after_seq })
      if (page.next_seq != null && page.next_seq <= (after_seq ?? -1)) throw Error('Invalid cursor')
      rows.push(...page.messages.filter(m => m.role === 'assistant'
        ? !m.origin && m.sender_kind === 'agent'
        : m.role === 'user' && (!m.origin || m.origin === 'human_direct') && m.sender_kind === 'human'))
      after_seq = page.next_seq
    } while (after_seq != null)
    const current = (await inventory()).get(row.id)
    if (current?.updated !== row.updated || current.project !== row.project) return
    if (!rows.some(m => m.role === 'user')) {
      await cleanup(options, owner, [row.id])
    } else {
      await (await engine(row.id, row.project || '')).retain(rows)
    }
    synced.set(row.id, { updated: row.updated, project: row.project })
  }

  async function memory(method, p) {
    const page = { entries: [], tagged: true, has_more: false }
    if (p.contract_version != null) {
      if (p.contract_version !== 2 || p.dataset_id !== trial) return page
      Object.assign(page, { contract_version: 2, dataset_id: trial })
    }
    if (method !== 'entries' || p.contribution !== 'hindsight-memory' || p.after ||
        (p.space && p.space !== 'main') || p.all_shared_projects) return page
    const project = p.projects?.length === 1 ? p.projects[0] : undefined
    const worker = p.contract_version === 2 && p.scope === 'worker' && p.visibility === 'shared' &&
      (!p.caller_scene || p.caller_scene === 'dev_agent_handoff') && p.project === project &&
      projects.includes(project) && p.query
    if (!worker) {
      if (p.contract_version && (p.scope !== 'owner' || p.visibility !== 'private')) return page
      if (p.caller_scene !== 'owner_main' && !(p.caller_scene === 'owner_leader' &&
          projects.includes(project) && (!p.contract_version || p.project === project))) return page
    }
    const api = await engine('lookup', undefined, worker ? [project] : owner)
    const text = await api.context(p.query)
    if (text) page.entries.push({
      id: p.query ? 'recall' : 'opening', text: text.replaceAll('hindsight_reflect', 'hindsightmemory_reflect'),
      standing: !p.query, status: 'active',
      who: { mode: 'limited', executors: worker ? ['worker'] : ['main', 'leader'] },
      ...(worker && { where: { mode: 'limited', places: [{ kind: 'project', id: project }] } }),
    })
    return page
  }

  async function tool(method, p) {
    if (method === 'call' && p.contribution === 'hindsightmemory_reflect' && p.args?.query?.trim() &&
        (await inventory()).has(p.conversation_id)) {
      return { text: await (await engine(p.conversation_id)).reflect(p.args.query) }
    }
    return { text: '' }
  }

  return { sync, memory, tool }
}
