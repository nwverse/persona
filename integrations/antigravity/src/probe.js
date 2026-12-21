import { closeSync, existsSync, openSync, readdirSync, readSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { RpcError } from '../../runtime-sdk/index.js'
const INCOMPATIBLE = 'agy_incompatible',
  VERIFIED_AGY = '1.5.18',
  NATIVE_PORT_LINE = /random port at (\d+) for HTTP(?:\r?\n|$)/m,
  NATIVE_METHODS = Object.freeze(['GetCascadeTrajectory', 'GetCascadeTrajectorySteps']),
  SUMMARY_COLUMNS = Object.freeze([
    'conversation_id',
    'status',
    'not_fully_idle',
    'killed',
    'step_count',
    'title',
    'workspace_uris',
    'last_modified_time',
  ]),
  STEP_FIELDS = Object.freeze({
    step_index: 'number',
    type: 'string',
    source: 'string',
    status: 'string',
    created_at: 'string',
  }),
  PROBE_CASCADE = '00000000-0000-0000-0000-000000000000',
  TRANSCRIPT_WINDOW = 256 * 1024,
  PROBLEMS = new Set(['incompatible', 'unreachable']),
  result = (surface, state, detail = '') => ({ surface, state, detail })
function nativePortOf(text) {
  const port = Number(NATIVE_PORT_LINE.exec(text || '')?.[1])
  return port > 0 && port <= 65535 ? port : 0
}

function nativeMethodMissing(version, method, status) {
  return Object.assign(
    new Error(
      `agy ${version || '(unknown version)'} no longer serves ${method} on its language server (HTTP ${status})`,
    ),
    { code: INCOMPATIBLE },
  )
}

function probeSummaries(agyDir) {
  const path = join(agyDir, 'conversation_summaries.db')
  if (!existsSync(path)) return result('summaries', 'absent', 'no conversation_summaries.db yet')
  let db
  try {
    db = new DatabaseSync(path, { readOnly: true })
    db.exec('PRAGMA query_only = 1; PRAGMA busy_timeout = 50')
    const columns = new Set(
      db
        .prepare('SELECT name FROM pragma_table_info(?)')
        .all('conversation_summaries')
        .map((row) => row.name),
    )
    if (!columns.size)
      return db.prepare("SELECT count(*) AS n FROM sqlite_master WHERE type = 'table'").get().n
        ? result('summaries', 'incompatible', 'conversation_summaries.db has no conversation_summaries table')
        : result('summaries', 'absent', 'conversation_summaries.db has no tables yet')
    const missing = SUMMARY_COLUMNS.filter((column) => !columns.has(column))
    return missing.length
      ? result('summaries', 'incompatible', `conversation_summaries is missing ${missing.join(', ')}`)
      : result('summaries', 'ok')
  } catch (error) {
    return result(
      'summaries',
      'unverified',
      `conversation_summaries.db unreadable: ${error.errstr || error.code || error.message}`,
    )
  } finally {
    db?.close()
  }
}

function stepProblems(step) {
  return !step || typeof step != 'object' || Array.isArray(step)
    ? ['not an object']
    : Object.entries(STEP_FIELDS)
        .filter(([field, type]) => typeof step[field] !== type)
        .map(([field]) => field)
}

function readWindow(file, size, fromEnd) {
  const length = Math.min(size, TRANSCRIPT_WINDOW),
    buf = Buffer.alloc(length),
    fd = openSync(file, 'r')
  try {
    return buf.subarray(0, readSync(fd, buf, 0, length, fromEnd ? size - length : 0)).toString('utf8')
  } finally {
    closeSync(fd)
  }
}

function edgeLines(file) {
  const { size } = statSync(file),
    head = readWindow(file, size, false),
    tail = size > TRANSCRIPT_WINDOW ? readWindow(file, size, true) : head,
    lines = [],
    firstEnd = head.indexOf('\n')
  firstEnd > 0 && lines.push(head.slice(0, firstEnd))
  const end = tail.lastIndexOf('\n')
  if (end > 0) {
    const complete = tail.slice(0, end),
      lastStart = complete.lastIndexOf('\n')
    if (lastStart >= 0 || size <= TRANSCRIPT_WINDOW) lines.push(complete.slice(lastStart + 1))
  }
  return [...new Set(lines.filter((line) => line.trim()))]
}

function newestTranscript(agyDir) {
  const brain = join(agyDir, 'brain')
  let entries
  try {
    entries = readdirSync(brain, { withFileTypes: true })
  } catch {
    return
  }
  let newest
  for (const entry of entries)
    if (entry.isDirectory())
      for (const name of ['transcript_full.jsonl', 'transcript.jsonl']) {
        const file = join(brain, entry.name, '.system_generated', 'logs', name)
        let info
        try {
          info = statSync(file)
        } catch {
          continue
        }
        info.size > 0 && (!newest || info.mtimeMs > newest.mtimeMs) && (newest = { file, mtimeMs: info.mtimeMs })
        break
      }
  return newest?.file
}

function probeTranscripts(agyDir, file = newestTranscript(agyDir)) {
  if (!file) return result('transcripts', 'absent', 'no transcript exports yet')
  let lines
  try {
    lines = edgeLines(file)
  } catch (error) {
    return result('transcripts', 'unverified', `transcript export unreadable: ${error.code || error.message}`)
  }
  if (!lines.length) return result('transcripts', 'unverified', 'no complete step within 256 KiB of either end')
  for (const line of lines) {
    let step
    try {
      step = JSON.parse(line)
    } catch {
      return result('transcripts', 'incompatible', 'a transcript export line is not JSON')
    }
    const missing = stepProblems(step)
    if (missing.length) return result('transcripts', 'incompatible', `a transcript step lacks ${missing.join(', ')}`)
  }
  return result('transcripts', 'ok')
}

async function probeNative(acp, { waitMs = 20000, pollMs = 250, isStopped = () => false, request } = {}) {
  const deadline = Date.now() + waitMs
  let started = false
  for (;;) {
    if (isStopped()) return result('native', 'unverified', 'the agy process ended before it was probed')
    const text = acp.nativeLog()
    if (nativePortOf(text)) break
    // A background observer must never start session/list. An explicit check can join while we wait.
    if (!started && (!request || request.explicit)) {
      started = true
      await acp.startNative?.()?.catch(() => {})
      continue
    }
    if (Date.now() >= deadline) {
      if (!started) return result('native', 'unverified', 'the native service has not started')
      return text.trim()
        ? result(
            'native',
            'incompatible',
            `agy's log no longer announces its language server port ("random port at N for HTTP")`,
          )
        : result('native', 'unverified', 'agy wrote nothing to its log file')
    }
    await new Promise((resolve) => setTimeout(resolve, pollMs))
  }
  for (const method of NATIVE_METHODS)
    try {
      await acp.nativeRequest(method, { cascadeId: PROBE_CASCADE, disableRehydration: true })
    } catch (error) {
      if (error?.code === 'not_found') continue
      return error?.code === INCOMPATIBLE
        ? result('native', 'incompatible', error.message)
        : isStopped()
          ? result('native', 'unverified', 'the agy process ended before it was probed')
          : result('native', 'unreachable', `${method}: ${error?.message || error}`)
    }
  return result('native', 'ok')
}

function versionAbove(version, reference) {
  const parse = (v) =>
      String(v)
        .split(/[.-]/)
        .slice(0, 3)
        .map((part) => Number.parseInt(part, 10)),
    a = parse(version),
    b = parse(reference)
  if (a.some(Number.isNaN)) return false
  for (let i = 0; i < 3; i++) if ((a[i] || 0) !== (b[i] || 0)) return (a[i] || 0) > (b[i] || 0)
  return false
}

function compatVerdict(version, results) {
  const name = `agy ${version || '(unknown version)'}`,
    problems = results.filter((entry) => PROBLEMS.has(entry.state))
  if (problems.length) {
    const what = problems.map((entry) => `${entry.surface}: ${entry.detail}`).join('; ')
    return {
      version,
      ok: false,
      problems,
      results,
      line: `${name} is not compatible with this Persona Antigravity runtime: ${what}. Update Persona, or keep the agy version that last passed scripts/test/agy-live-smoke.mjs.`,
    }
  }
  const notes = results
    .filter((entry) => entry.state !== 'ok')
    .map((entry) => `${entry.surface} ${entry.state}: ${entry.detail}`)
  if (versionAbove(version, VERIFIED_AGY)) {
    notes.push(`newer than ${VERIFIED_AGY}, the last version scripts/test/agy-live-smoke.mjs passed`)
  }
  return {
    version,
    ok: true,
    problems,
    results,
    line: `${name} compatibility: ${results.map((entry) => `${entry.surface} ${entry.state}`).join(', ')}${notes.length ? ` (${notes.join('; ')})` : ''}`,
  }
}

function incompatibleError(verdict) {
  return new RpcError(verdict.line, INCOMPATIBLE, {
    delivered: 'none',
    version: verdict.version,
    surfaces: verdict.problems.map(({ surface, state, detail }) => ({ surface, state, detail })),
  })
}

function conclusive(verdict) {
  return !!verdict && verdict.results.every((entry) => entry.state === 'ok' || entry.state === 'incompatible')
}

function createCompatProbe({ agyDir, log = () => {}, portWaitMs, pollMs }) {
  let kept,
    keptVersion,
    flight,
    lastLine,
    stopped = false,
    gen = 0
  async function run(acp, request, g) {
    const { version, proc } = request
    const files = [probeSummaries(agyDir), probeTranscripts(agyDir)]
    const native = await probeNative(acp, {
      request,
      waitMs: portWaitMs,
      pollMs,
      isStopped: () => stopped || g !== gen || acp.proc !== proc || (!request.explicit && flight !== request),
    })
    if (stopped || g !== gen || (!request.explicit && flight !== request)) return
    const verdict = compatVerdict(version, [native, ...files])
    if (verdict.line !== lastLine) log(verdict.line)
    lastLine = verdict.line
    if (conclusive(verdict)) {
      kept = verdict
      keptVersion = version
    }
    return verdict
  }
  async function observe(acp, explicit = false) {
    const g = gen
    if (stopped) return
    try {
      await acp.readyPromise
    } catch {
      return
    }
    if (stopped || g !== gen || !acp.proc) return
    const version = acp.agentVersion || ''
    if (kept && keptVersion === version) return kept
    // Never activate a different worker just because it runs the same version.
    if (flight?.version === version && (!explicit || flight.explicit || flight.proc === acp.proc)) {
      if (explicit) flight.explicit = true
      return flight.promise
    }
    const request = { version, explicit, proc: acp.proc }
    flight = request
    request.promise = run(acp, request, g)
      .catch((error) => {
        if (g === gen) log(`agy compatibility probe failed: ${error?.message || error}`)
      })
      .finally(() => {
        if (flight === request) flight = undefined
      })
    return request.promise
  }
  return {
    observe,
    async verdict(acp) {
      await acp.ensureStarted()
      return observe(acp, true)
    },
    currentVerdict() {
      return kept
    },
    reset() {
      gen++
      kept = keptVersion = flight = lastLine = undefined
    },
    stop() {
      gen++
      stopped = true
    },
  }
}
export {
  INCOMPATIBLE,
  NATIVE_METHODS,
  NATIVE_PORT_LINE,
  PROBE_CASCADE,
  STEP_FIELDS,
  SUMMARY_COLUMNS,
  VERIFIED_AGY,
  compatVerdict,
  conclusive,
  createCompatProbe,
  incompatibleError,
  nativeMethodMissing,
  nativePortOf,
  newestTranscript,
  probeNative,
  probeSummaries,
  probeTranscripts,
  stepProblems,
}
