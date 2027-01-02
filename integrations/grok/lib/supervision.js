// Grok Build 1.0.122 appends _meta.rules only on creation. A cold load accepts a full
// replacement. Never build one from a user message or from a partial system prompt.
import { execFile } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import { mkdtemp, open, readFile, realpath, rm, rmdir } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { promisify } from 'node:util'
import { RpcError } from '../../runtime-sdk/index.js'
import { GrokAcp } from './acp.js'

const BUILD = 'grok 1.0.122 (6601fc1d2a9d)'
const MARK = '<persona-supervision>'
const BEGIN = '\n\n<human_rules>\n' + MARK + '\n'
const END = '\n</persona-supervision>\n</human_rules>'
const limit = 1024 * 1024
export const refusal = () => new RpcError('Grok could not verify follow-up instructions. Nothing was sent.', 'assistant_supervision_runtime', { delivered: 'none' })
export const fingerprint = (head) => createHash('sha256').update(head).digest('hex')
export const rules = (text) => text ? { rules: MARK + '\n' + text + '\n</persona-supervision>' } : {}
export const render = (base, text) => text ? base + BEGIN + text + END : base
export function requested(params, enabled, assistant) {
  if (!Object.hasOwn(params, 'supervision_instructions')) return undefined
  const text = params.supervision_instructions
  if (typeof text !== 'string' || (text && (!enabled || !assistant || !text.isWellFormed() ||
      text.includes(MARK) || Buffer.byteLength(text) > 128 * 1024))) throw refusal()
  return text
}

export function verifyWorker(info) {
  if (info?._meta?.agentVersion !== '1.0.122' || info._meta.grokShell !== true ||
      !info.agentCapabilities?.loadSession || !info.agentCapabilities.sessionCapabilities?.close) throw refusal()
}

// Read only the first record. Later turns can include arbitrarily large images.
async function firstRecord(dir) {
  const file = await open(join(dir, 'chat_history.jsonl'))
  try {
    const stream = file.createReadStream({ autoClose: false, end: 2 * limit, encoding: 'utf8' })
    let line = ''
    for await (const chunk of stream) {
      line += chunk
      if (line.includes('\n')) break
    }
    return line.split('\n', 1)[0]
  } finally { await file.close() }
}

export async function readHead(dir) {
  try {
    const head = await readFile(join(dir, 'system_prompt.txt'), 'utf8')
    if (!head.trim() || Buffer.byteLength(head) > limit) throw refusal()
    const first = JSON.parse(await firstRecord(dir))
    if (first.type !== 'system' || first.content !== head) throw refusal()
    return head
  } catch { throw refusal() }
}

// The persistence actor can flush chat_history after ACP has already replied.
export async function confirmed(dir, matches) {
  for (const pause of [0, 10, 30, 80, 160, 320, 500]) {
    if (pause) await delay(pause)
    const head = await readHead(dir).catch(() => null)
    if (head && matches(head)) return head
  }
  throw refusal()
}

export async function rejectOrphan(dir) {
  const optional = (error) => { if (error.code !== 'ENOENT') throw refusal(); return '' }
  const system = await readFile(join(dir, 'system_prompt.txt'), 'utf8').catch(optional)
  const first = await firstRecord(dir).catch(optional)
  if (system.includes(MARK) || first.includes(MARK)) throw refusal()
}

export function splitHead(head) {
  const at = head.indexOf(BEGIN)
  if (at < 0 && !head.includes(MARK)) return { base: head, text: '' }
  if (at <= 0 || !head.endsWith(END) || head.indexOf(MARK) !== head.lastIndexOf(MARK)) throw refusal()
  const text = head.slice(at + BEGIN.length, -END.length)
  if (!text) throw refusal()
  return { base: head.slice(0, at), text }
}

// inspect --json reports discovered files, not the system layer used by ACP. Check
// creation, cold replacement and demotion on a throwaway native chat without a prompt.
export async function probe({ bin = 'grok', env }, shutdown) {
  let cwd, dir, client
  const signal = AbortSignal.any([shutdown, AbortSignal.timeout(20_000)])
  const abort = () => { void client?.stop() }
  signal.addEventListener('abort', abort, { once: true })
  const fresh = async () => {
    await client?.stop()
    signal.throwIfAborted()
    client = new GrokAcp({ bin, env, processGroup: true })
    verifyWorker(await client.ready())
  }
  try {
    if (process.platform === 'win32') return false
    const { stdout } = await promisify(execFile)(bin, ['--version'], { env, signal, timeout: 5000, maxBuffer: 4096 })
    if (stdout.trim() !== BUILD) return false
    cwd = await realpath(await mkdtemp(join(tmpdir(), 'grok-policy-')))
    const marker = randomUUID()
    await fresh()
    const { sessionId } = await client.raw('session/new', { cwd, mcpServers: [], _meta: rules(marker) })
    if (!/^[a-f0-9-]{36}$/i.test(sessionId)) return false
    dir = join(env.GROK_HOME, 'sessions', encodeURIComponent(cwd), sessionId)
    const { base, text } = splitHead(await confirmed(dir, (head) => head.endsWith(render('', marker))))
    if (text !== marker) return false
    for (const next of [randomUUID(), '']) {
      await fresh()
      const systemPromptOverride = render(base, next)
      await client.raw('session/load', { cwd, sessionId, mcpServers: [], _meta: { systemPromptOverride } })
      await confirmed(dir, (head) => head === systemPromptOverride)
    }
    await client.raw('session/close', { sessionId })
    return true
  } catch { return false } finally {
    signal.removeEventListener('abort', abort)
    await client?.stop()
    if (dir) {
      await rm(dir, { recursive: true, force: true }).catch(() => {})
      await rmdir(dirname(dir)).catch(() => {})
    }
    if (cwd) await rmdir(cwd).catch(() => {})
  }
}
