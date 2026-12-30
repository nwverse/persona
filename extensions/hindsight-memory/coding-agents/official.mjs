import { execFile } from 'node:child_process'
import { mkdir, readFile, writeFile, rename } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { Client } from '@modelcontextprotocol/sdk/client/index.js'
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js'

const nodePath = globalThis.Bun ? Bun.which('node') : process.execPath
const dist = fileURLToPath(new URL('.', import.meta.resolve('@vectorize-io/hindsight-coding-agents')))
const hash = value => createHash('sha256').update(value).digest('hex').slice(0, 24)

export function mask(text) {
  return text
    .replace(/-----BEGIN [^-]*PRIVATE KEY-----[\s\S]*?(?:-----END [^-]*PRIVATE KEY-----|$)/g, '[key]')
    .replace(/(?:password|secret[_-]?key|api[_-]?key|token|authorization)["']?\s*[:=]\s*(?:bearer\s+|basic\s+)?(?:"[^"]*"|'[^']*'|[^\s,;]+)/gi, '[key]')
    .replace(/\b(?:sk-|gh[pousr]_|github_pat_|AKIA|ASIA|AIza|xox\w-|glpat-|npm_|hf_|pypi-|bearer\s+)[\w.\-+/=]{8,}/gi, '[key]')
    .replace(/(?<!\d)(?:(?:\+?86[ -]?)?1[3-9]\d[ -]?\d{4}[ -]?\d{4}|(?:\+1[ -]?)?\(?\d{3}\)?[ -]\d{3}[ -]\d{4})(?!\d)/g, '[phone]')
}

export function transcript(messages, prepare = text => text) {
  return messages.map(({ role, text, at, truncated }) => {
    if (truncated || !['user', 'assistant'].includes(role)) throw Error('Incomplete conversation')
    return JSON.stringify({ type: role, timestamp: at, message: { role, content: prepare(text) } })
  }).join('\n') + '\n'
}

// A private home per project keeps official cursors and hook caches out of real agents.
export async function official({ data, endpoint, project, conversation, trial, model, mask_channels = [] }) {
  const prepare = mask_channels.includes('conversation') ? mask : text => text
  const bankId = 'persona-trial-' + trial + '-' + hash(project)
  const cwd = join(data, bankId)
  const session_id = hash(conversation)
  const transcript_path = join(cwd, session_id + '.jsonl')
  const env = {
    HOME: cwd, TMPDIR: cwd, PATH: '/usr/local/bin:/usr/bin:/bin',
    HINDSIGHT_CONFIG: join(cwd, 'config.json'),
  }
  const tags = ['project:' + hash(project)]
  await mkdir(cwd, { recursive: true, mode: 0o700 })
  await writeFile(env.HINDSIGHT_CONFIG, JSON.stringify({
    serverMode: 'self-hosted', apiUrl: endpoint, bankId, retainTags: tags,
    sessionContext: model ? ['mental_model:' + model] : [], autoInject: 'recall', autoInjectEveryTurns: 1,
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
      await writeFile(transcript_path + '.tmp', transcript(messages, prepare), { mode: 0o600 })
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
      const reply = query ? await hook('claude-hook', 'UserPromptSubmit', prepare(query))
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
        const result = await client.callTool({ name: 'hindsight_reflect', arguments: { query: prepare(query) } },
          undefined, { timeout: 60000 })
        return result.isError ? '' : result.content[0]?.text || ''
      } finally {
        await client.close()
      }
    },
  }
}
