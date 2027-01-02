// Deterministic property test for how the queue journal confirms a /compact whose input the export leaves out.
//
// A seeded PRNG drives the real journal through sends, native steps that show up late or out of turn, restarts and
// reconciles. A reference model says after every reconcile which messages went in: each such command needs a finished
// checkpoint of its own, and nothing else may take one. A failing trace is shrunk before it is reported. Time is a mocked
// clock that only the actions advance. The minimized cases are in queue-handoff.test.js ("only a finished checkpoint
// after the dispatch…" and "one checkpoint confirms one unexported /compact…").
//
// Run one seed:  PROPERTY_SEED=42 node --test test/queued-compaction-property.test.js

import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { createQueuedInputs } from '../lib/queued-inputs.js'

const SESSION = '22222222-3333-4444-8555-666666666666'
const START = Date.parse('2026-01-01T00:00:00.400Z')
const SEEDS = process.env.PROPERTY_SEED ? [Number(process.env.PROPERTY_SEED)] : Array.from({ length: 100 }, (_, i) => i + 1)

// mulberry32
function prng(seed) {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) | 0
    let t = Math.imul(a ^ (a >>> 15), 1 | a)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

// Every action stands alone, so that any part of a trace is a trace: nth picks among what there is when it runs.
function genTrace(seed) {
  const rng = prng(seed), below = n => Math.floor(rng() * n), chance = p => rng() < p
  // late: the export shows the step only after a later 'show'. age: how long before now it is dated.
  const step = () => ({ late: chance(0.35), age: [0, 0, 0, 300, 2_000, 60_000][below(6)], wholeSecond: chance(0.5) })
  const kinds = [
    [5, () => ({ k: 'send', what: 'compact' })],
    [1, () => ({ k: 'send', what: 'exported compact' })],
    [2, () => ({ k: 'send', what: 'plain' })],
    [5, () => ({ k: 'checkpoint', status: chance(0.7) ? 'DONE' : 'RUNNING', ...step() })],
    [2, () => ({ k: 'finish', nth: below(4) })],
    [2, () => ({ k: 'echo', nth: below(4), ...step() })],
    [1, () => ({ k: 'other input', ...step() })],
    [1, () => ({ k: 'reply', ...step() })],
    [3, () => ({ k: 'show', nth: below(4) })],
    [3, () => ({ k: 'tick', ms: [1, 250, 700, 5_000][below(4)] })],
    [1, () => ({ k: 'restart' })],
    [5, () => ({ k: 'reconcile' })],
  ]
  const total = kinds.reduce((sum, [weight]) => sum + weight, 0)
  return Array.from({ length: 12 + below(30) }, () => {
    let at = rng() * total
    return kinds.find(([weight]) => (at -= weight) < 0)[1]()
  })
}

// The model. A step is dated to the second or the millisecond, so a date counts as after the dispatch at its own precision.
const notBefore = (step, at) => step.created >= (step.created % 1_000 ? at : Math.floor(at / 1_000) * 1_000)
const pending = world => world.sent.filter(message => !message.confirmed)

/** What one reconcile has to confirm, oldest message first. */
function confirmByModel(world, seen) {
  const shown = world.steps.filter(step => !step.late)
  for (const message of pending(world)) {
    if (message.what !== 'plain') {
      // Any exported input after the place of the dispatch, whatever its date, may be what the checkpoints behind it are about.
      const since = shown.filter(step => step.index > message.after)
      const barrier = Math.min(...since.filter(step => step.type === 'USER_INPUT').map(step => step.index))
      const finished = since.filter(step => step.type === 'CHECKPOINT' && step.status === 'DONE' && notBefore(step, message.at))
      const reachable = finished.filter(step => step.index < barrier), free = reachable.filter(step => !step.owner)
      if (finished.length > reachable.length) seen.behindInput++
      if (reachable.some(step => step.owner && step.ownerPass === world.pass)) seen.takenInPass++
      if (reachable.some(step => step.owner && step.ownerPass < world.pass)) seen.takenByReceipt++
      if (free.length) {
        const own = free.reduce((a, b) => a.index < b.index ? a : b)
        Object.assign(own, { owner: message.id, ownerPass: world.pass })
        message.confirmed = 'checkpoint'
        seen.byCheckpoint++
        continue
      }
    }
    if (shown.some(step => step.echoOf === message.id)) {
      message.confirmed = 'echo'
      seen.byEcho++
    }
  }
  world.pass++
}

async function replay(trace, clock, seen) {
  clock.setTime(START)
  const dir = mkdtempSync(join(tmpdir(), 'queued-compaction-'))
  const brain = join(dir, 'brain', SESSION)
  mkdirSync(join(brain, '.system_generated', 'logs'), { recursive: true })
  const open = () => createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const world = { sent: [], steps: [], pass: 1 }
  let q = open()

  const add = (type, { late = false, age = 0, wholeSecond = false }, rest) => {
    const at = Date.now() - age
    world.steps.push({ type, late, created: wholeSecond ? Math.floor(at / 1_000) * 1_000 : at, index: world.steps.length + 1, status: 'DONE', ...rest })
  }
  const exported = () => world.steps.filter(step => !step.late).map(step => ({
    type: step.type, source: step.type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'SYSTEM', status: step.status, step_index: step.index,
    created_at: new Date(step.created).toISOString(), ...(step.content ? { content: step.content } : {}),
  }))
  const verify = when => {
    for (const message of world.sent) {
      assert.equal(q.lookup(SESSION, message.id), message.confirmed ? 'confirmed' : 'uncertain', `${message.id} ${when}`)
    }
  }
  const reconcile = async () => {
    await q.reconcile(SESSION, exported(), () => false)
    confirmByModel(world, seen)
    verify(`after reconcile ${world.pass - 1}`)
  }

  const run = {
    send({ what }) {
      const id = `${what.replace(' ', '-')}-${world.sent.length + 1}`
      const text = what === 'compact' ? '/compact' : what === 'plain' ? `Message ${id}` : `/compact keep ${id}`
      const shown = world.steps.filter(step => !step.late), after = shown.at(-1)?.index ?? 0
      const input = { text, images: [], clientMsgId: id }
      q.replace(SESSION, [], [input])
      q.dispatch(SESSION, input, shown.filter(step => step.type === 'USER_INPUT').length + pending(world).length + 1, after)
      world.sent.push({ id, what, text, after, at: Date.now() })
    },
    checkpoint({ status, ...step }) { add('CHECKPOINT', step, { status }) },
    finish({ nth }) {
      const running = world.steps.filter(step => step.status === 'RUNNING')
      if (running.length) running[nth % running.length].status = 'DONE'
    },
    echo({ nth, late, wholeSecond }) {
      const silent = world.sent.filter(message => message.what !== 'compact' && !world.steps.some(step => step.echoOf === message.id))
      if (!silent.length) return
      const message = silent[nth % silent.length]
      add('USER_INPUT', { late, wholeSecond, age: Date.now() - message.at }, { echoOf: message.id, content: message.text })
    },
    'other input'(step) { add('USER_INPUT', step, { content: `Typed elsewhere ${world.steps.length}` }) },
    reply(step) { add('PLANNER_RESPONSE', step, { content: 'Done.' }) },
    show({ nth }) {
      const late = world.steps.filter(step => step.late)
      if (late.length) late[nth % late.length].late = false
    },
    tick({ ms }) { clock.tick(ms) },
    restart() {
      q = open()
      q.restore(SESSION)
      verify('after a restart')
    },
    reconcile,
  }
  try {
    for (const action of trace) await run[action.k](action)
    await reconcile()
    // The export catches up. What was confirmed stays so, and the journal keeps one checkpoint for each command.
    for (const step of world.steps) step.late = false
    await reconcile()
    run.restart()
    await reconcile()
    const journals = readdirSync(brain).filter(name => name.startsWith('.persona-queue-'))
    const receipts = journals.flatMap(name => JSON.parse(readFileSync(join(brain, name), 'utf8')).receipts ?? [])
    const digests = receipts.filter(({ echo }) => echo?.ordinal === Number.MAX_SAFE_INTEGER).map(({ echo }) => echo.digest)
    assert.equal(digests.length, world.sent.filter(message => message.confirmed === 'checkpoint').length, 'receipts of checkpoints')
    assert.equal(new Set(digests).size, digests.length, 'two commands have one checkpoint')
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
}

/** Drops ever smaller parts of a failing trace as long as the rest still fails. */
async function shrink(trace, fails) {
  for (let size = trace.length >> 1; size; size >>= 1) {
    for (let at = 0; at < trace.length;) {
      const rest = trace.toSpliced(at, size)
      if (await fails(rest)) trace = rest
      else at += size
    }
  }
  return trace
}

test('each unexported /compact is confirmed by one checkpoint of its own, and by nothing else', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: START })
  const counters = () => ({ byCheckpoint: 0, byEcho: 0, behindInput: 0, takenInPass: 0, takenByReceipt: 0 })
  const seen = counters()
  const failure = trace => replay(trace, t.mock.timers, counters()).then(() => undefined, error => error)
  for (const seed of SEEDS) {
    const trace = genTrace(seed)
    try {
      await replay(trace, t.mock.timers, seen)
    } catch {
      const least = await shrink(trace, failure)
      assert.fail(`PROPERTY_SEED=${seed}: ${(await failure(least))?.message}\n${least.map(action => JSON.stringify(action)).join('\n')}`)
    }
  }
  // The traces reach each rule, not only the plain case.
  if (!process.env.PROPERTY_SEED) for (const [rule, times] of Object.entries(seen)) assert.ok(times >= 20, `${rule} came up ${times} times`)
  t.diagnostic(JSON.stringify(seen))
})
