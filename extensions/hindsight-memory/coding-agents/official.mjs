import { execFile } from 'node:child_process'
import { mkdir, readFile, writeFile, rename, readdir, rm } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { Client } from '@modelcontextprotocol/sdk/client/index.js'
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js'

const nodePath = globalThis.Bun ? Bun.which('node') : process.execPath
const dist = fileURLToPath(new URL('.', import.meta.resolve('@vectorize-io/hindsight-coding-agents')))
const hash = value => createHash('sha256').update(value).digest('hex').slice(0, 24)

export function transcript(messages) {
  return messages.map(({ role, text, at }) => {
    if (!['user', 'assistant'].includes(role)) throw Error('Invalid message role')
    return JSON.stringify({ type: role, timestamp: at, message: { role, content: text } })
  }).join('\n') + '\n'
}

const bank = trial => 'persona-trial-' + trial
const tag = project => project ? 'project:' + hash(project) : 'owner:main'

// A missing inventory row can mean an offline machine. Only explicit revocations
// or an empty verified snapshot authorize deletion of our own trial documents.
export async function prune({ data, trial, endpoint }, projects, forgotten, conversations = []) {
  const root = join(data, bank(trial), 'writes')
  const keep = projects.map(hash)
  const ids = forgotten.map(hash)
  const bindings = new Map(Array.from(conversations, ([id, c]) => [hash(id), hash(c.project || '')]))
  const folders = await readdir(root, { withFileTypes: true }).catch(err => {
    if (err.code === 'ENOENT') return []
    throw err
  })
  for (const folder of folders) {
    const [scope, id] = folder.name.split('-')
    if (!folder.isDirectory() || !/^[a-f0-9]{24}-[a-f0-9]{24}$/.test(folder.name) ||
        (keep.includes(scope) && !ids.includes(id) && (!bindings.has(id) || bindings.get(id) === scope))) continue
    const doc = encodeURIComponent('conversation:' + id)
    const res = await fetch(endpoint + '/v1/default/banks/' + bank(trial) + '/documents/' + doc,
      { method: 'DELETE', redirect: 'error', signal: AbortSignal.timeout(5000) })
    if (!res.ok && res.status !== 404) throw Error('Document removal failed')
    await rm(join(root, folder.name), { recursive: true, force: true })
  }
}

export async function official({ data, endpoint, project, conversation, trial, model, read }) {
  const bankId = bank(trial)
  const session_id = hash(conversation)
  const writing = project !== undefined
  const cwd = writing ? join(data, bankId, 'writes', hash(project) + '-' + session_id)
    : join(data, bankId, 'reads', hash(JSON.stringify(read)))
  const transcript_path = join(cwd, session_id + '.jsonl')
  const env = {
    HOME: cwd, TMPDIR: cwd, PATH: '/usr/local/bin:/usr/bin:/bin',
    HINDSIGHT_CONFIG: join(cwd, 'config.json'),
  }
  await mkdir(cwd, { recursive: true, mode: 0o700 })
  await writeFile(env.HINDSIGHT_CONFIG, JSON.stringify({
    serverMode: 'self-hosted', apiUrl: endpoint, bankId, retainTags: writing ? [tag(project)] : [],
    recallTags: read.map(tag), recallTagsMatch: 'any_strict',
    sessionContext: model && read.includes('') ? ['mental_model:' + model] : [], autoInject: 'recall', autoInjectEveryTurns: 1,
    recallOptions: { types: ['world', 'experience', 'observation'] },
    manageBankConfig: false, sessionsApi: false, gitIngest: 'none', autoSeed: false,
    autoUpdate: false, codebaseSurvey: false, writeTools: false, reflectBudget: 'low',
  }), { mode: 0o600 })

  function hook(name, hook_event_name, prompt = '', extra = {}) {
    return new Promise((resolve, reject) => {
      const child = execFile(nodePath, [join(dist, name + '.js')], {
        cwd, env: { ...env, ...extra }, timeout: hook_event_name === 'Stop' ? 30000 : 5000,
      }, (err, stdout) => err ? reject(err) : resolve(stdout))
      child.stdin.on('error', reject)
      child.stdin.end(JSON.stringify({ hook_event_name, cwd, session_id, transcript_path, prompt }))
    })
  }

  return {
    async retain(messages) {
      await writeFile(transcript_path + '.tmp', transcript(messages), { mode: 0o600 })
      await rename(transcript_path + '.tmp', transcript_path)
      // Official hooks also exit zero on network errors. Retry on the next scan.
      const diag = join(cwd, 'stop.jsonl')
      await writeFile(diag, '', { mode: 0o600 })
      await hook('claude-stop-hook', 'Stop', '', { HINDSIGHT_DIAG_FILE: diag })
      const lines = (await readFile(diag, 'utf8')).trim().split('\n').filter(Boolean)
      if (!lines.map(line => JSON.parse(line)).some(d => d.event === 'retain_ok' && d.session === session_id)) {
        throw Error('Retain failed')
      }
    },
    async context(query) {
      const reply = query ? await hook('claude-hook', 'UserPromptSubmit', query)
        : await hook('claude-sessionstart-hook', 'SessionStart')
      return reply && JSON.parse(reply).hookSpecificOutput?.additionalContext || ''
    },
    async reflect(query) {
      const client = new Client({ name: 'persona', version: '1' })
      const transport = new StdioClientTransport({
        command: nodePath, args: [join(dist, 'mcp-server.js'), '--harness', 'claude-code'],
        env, cwd, stderr: 'ignore',
      })
      try {
        await client.connect(transport, { timeout: 5000 })
        const result = await client.callTool({ name: 'hindsight_reflect', arguments: { query } },
          undefined, { timeout: 60000 })
        return result.isError ? '' : result.content[0]?.text || ''
      } finally {
        await client.close()
      }
    },
  }
}
