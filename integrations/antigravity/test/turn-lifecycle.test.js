import assert from 'node:assert/strict'
import { test } from 'node:test'
import { hasForegroundWork, joinedTurnFailure, selectForegroundCompletion } from '../lib/turn-lifecycle.js'

const NOW = 1_900_000_000_000
const REPLY = 'The foreground reply is complete.'
const TASK_ID = '11111111-2222-4333-8444-555555555555/task-1'
const iso = ms => new Date(ms).toISOString()

function runningToolFixture({ plannerStatus = 'DONE', results = [], reply = true, callCount = 1 } = {}) {
  const calls = Array.from({ length: callCount }, () => ({ name: 'run_command', args: { CommandLine: 'example-check' } }))
  const turn = {
    streamingText: REPLY,
    foregroundAt: NOW - 10_000,
    activeThoughtStep: null,
    pendingThought: '',
    liveSteps: [{ step_index: 11, type: 'PLANNER_RESPONSE', status: 'RUNNING', tool_calls: calls }],
    exportedBaseMax: 9,
    exportBranch: '',
    inputCount: 1,
  }
  const steps = [
    { step_index: 10, type: 'USER_INPUT', status: 'DONE', content: 'check', created_at: iso(NOW - 59_000) },
    { step_index: 11, type: 'PLANNER_RESPONSE', status: plannerStatus, created_at: iso(NOW - 30_000), tool_calls: calls },
    ...results,
  ]
  if (reply) steps.push({ step_index: 12 + callCount, type: 'PLANNER_RESPONSE', status: 'DONE', content: REPLY, created_at: iso(NOW - 20_000) })
  const exported = { history: 'test-history', branch: '', steps }
  const options = {
    now: NOW,
    graceMs: 5_000,
    quietMs: 0,
    since: NOW - 60_000,
    tasks: () => ({ runningAll: [{ started_at: iso(NOW - 5_000) }] }),
  }
  return { turn, exported, options }
}

function backgroundResult(stepIndex = 12) {
  return backgroundResultAt(stepIndex, 'RUNNING')
}

function backgroundResultAt(stepIndex, status) {
  return {
    step_index: stepIndex,
    type: 'GENERIC',
    status,
    created_at: iso(NOW - 25_000),
    content: `Tool is running as a background task with task id: ${TASK_ID}`,
  }
}

function completion(fx) {
  return selectForegroundCompletion(fx.turn, fx.exported, fx.options)
}

test('a backgrounded tool and later completed reply do not count as foreground work', () => {
  const fx = runningToolFixture({ results: [backgroundResult()] })
  assert.equal(hasForegroundWork(fx.turn, fx.exported), false)
  assert.equal(completion(fx)?.index, 13)
})

test('a genuine foreground tool keeps completion blocked without full export evidence', () => {
  const runningResult = { step_index: 12, type: 'GENERIC', status: 'RUNNING', content: 'Still running in the foreground' }
  for (const fx of [
    runningToolFixture({ plannerStatus: 'RUNNING', results: [backgroundResult()] }),
    runningToolFixture({ results: [] }),
    runningToolFixture({ results: [runningResult] }),
    runningToolFixture({ results: [backgroundResult()], reply: false }),
  ]) {
    assert.equal(hasForegroundWork(fx.turn, fx.exported), true)
    assert.equal(completion(fx), undefined)
  }
  const withoutExport = runningToolFixture({ results: [backgroundResult()] })
  assert.equal(hasForegroundWork(withoutExport.turn), true)
})

test('a running foreground sibling keeps a parallel tool step blocked', () => {
  const foregroundResult = { step_index: 13, type: 'GENERIC', status: 'RUNNING', content: 'Sibling still running' }
  for (const results of [[backgroundResult(12)], [backgroundResult(12), foregroundResult]]) {
    const fx = runningToolFixture({ callCount: 2, results })
    assert.equal(hasForegroundWork(fx.turn, fx.exported), true)
    assert.equal(completion(fx), undefined)
  }
})

test('a pending or queued background result notice does not count as foreground work', () => {
  for (const status of ['PENDING', 'IN_PROGRESS', 'QUEUED']) {
    const fx = runningToolFixture({ results: [backgroundResultAt(12, status)] })
    assert.equal(hasForegroundWork(fx.turn, fx.exported), false, status)
    assert.equal(completion(fx)?.index, 13, status)
  }
})

// Which record says that a turn with a joined message is over (#41373). at: minutes; the error is dated 30.
test('the record of a failed joined turn has all its messages and nothing newer than the error', () => {
  const record = steps => steps.map(([type, at], step_index) => ({ step_index, type, status: 'DONE', content: type,
    source: type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', created_at: new Date(Date.UTC(2026, 0, 5, 10, at)).toISOString() }))
  const U = at => ['USER_INPUT', at], P = at => ['PLANNER_RESPONSE', at], E = at => ['ERROR_MESSAGE', at], S = at => ['SYSTEM_MESSAGE', at]
  const over = (steps, { base = -1, inputs = 0, sent = 2, first = inputs + 1, ...turn } = {}) => !!joinedTurnFailure({
    exportedBaseMax: base, exportBaseInputs: inputs, initialInputOrdinal: first, inputCount: inputs + sent, exportBranch: '',
    foregroundAt: 0, streamingText: '', activeThoughtStep: null, pendingThought: '', liveSteps: [], ...turn,
  }, { branch: '', history: '', steps: record(steps) })
  assert.equal(over([U(1), P(2), E(30), U(10)]), true, 'recorded behind the error')
  assert.equal(over([U(1), P(2), U(10), P(11), E(30)]), true, 'recorded before it')
  assert.equal(over([U(1), E(20), P(21), E(30), U(10), S(31)]), true, 'after a retry, with a system message at the end')
  assert.equal(over([U(1), P(2), E(30)]), false, 'the message is not there yet')
  assert.equal(over([U(1), P(2), E(30), U(30)]), false, 'in the same second as the error')
  assert.equal(over([U(1), P(2), E(30), U(31)]), false, 'newer than the error')
  assert.equal(over([U(1), P(2), E(30), U(10), P(31)]), false, 'work behind the error')
  assert.equal(over([U(1), P(2), U(10), P(11)]), false, 'no error')
  assert.equal(over([U(1), P(2), E(30)], { sent: 1 }), false, 'no message joined')
  const before = [U(1), P(2)]
  assert.equal(over([...before, U(3), E(30), U(10)], { base: 1, inputs: 1 }), true, 'after an earlier turn')
  assert.equal(over([...before, E(30), U(10)], { base: 1, inputs: 1 }), false, 'its own first message is missing')
  // The message of the turn before was still missing when this one started: three are to come.
  const late = { base: 1, inputs: 1, sent: 3, first: 3 }
  assert.equal(over([...before, U(3), P(4), U(5), E(30)], late), false, 'the joined one is missing')
  assert.equal(over([...before, U(3), P(4), U(5), E(30), U(10)], late), true, 'all three are there')
  for (const state of [{ cancelled: true }, { failed: true }, { pendingDetach: true }, { compaction: {} }, { bgSettledIndex: 2 }, { exportBranch: 'other' }]) {
    assert.equal(over([U(1), P(2), E(30), U(10)], state), false, JSON.stringify(state))
  }
})
