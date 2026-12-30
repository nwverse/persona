// Answers to Desktop cards as Desktop 2.43.1 takes them: while a step waits for the user, the whole turn is still
// running, on the trajectory and on the conversation alike, and a call it ignores answers {} like one it takes.
import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createDesktopRuntime } from '../lib/desktop.js'

const ID = '11111111-2222-4333-8444-555555555555', SESSION = 'desktop-agy-' + ID, STEP = 2, TRAJ = 'native-trajectory'
const WAITING = 'CORTEX_STEP_STATUS_WAITING', DONE = 'CORTEX_STEP_STATUS_DONE'
const QUESTION = 'Which color?'
const permission = { requestedInteraction: { permission: { resource: { action: 'command', target: 'curl example.com' }, actionDescription: 'Fetch it' } } }
const question = { requestedInteraction: { askQuestion: { questions: [{ question: QUESTION, options: [{ id: '1', text: 'Blue' }, { id: '2', text: 'Red' }] }] } } }
const plan = { requestedInteraction: { approvalInteraction: {} },
  metadata: { toolCall: { name: 'write_to_file', argumentsJson: '{"ArtifactMetadata":{"RequestFeedback":true},"CodeContent":"Review the plan."}' } } }

async function desktop(t, request, opts = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-answers-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const d = { traj: 'CASCADE_RUN_STATUS_RUNNING', conv: 'RUN_STATE_RUNNING', step: { ...request, status: WAITING },
    updated: new Date().toISOString(), takes: true, onHandle: undefined, onSteps: undefined, handled: [], replies: [], logs: [], ...opts }
  const node = await startFakeNode(t, { strict: true })
  node.resolve = card => new Promise(resolve => d.replies.push({ card, answer: resolve }))
  const row = () => ({ stepIndex: STEP, step: d.step })
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 20, pollMs: 20,
    interruptPollMs: 10, interruptTimeoutMs: 60, log: m => d.logs.push(m), discover: async () => ({}),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: { [ID]: { trajectoryId: TRAJ, status: d.traj, stepCount: 3,
        lastModifiedTime: d.updated, ...(d.step.status === WAITING ? { waitingSteps: [row()] } : {}) } } }
      if (method === 'GetCascadeTrajectorySteps') {
        await d.onSteps?.()
        return { steps: [0, 1].map(stepIndex => ({ stepIndex, step: { status: DONE } })).concat(row()).slice(params.stepOffset) }
      }
      if (method === 'HandleCascadeUserInteraction') {
        d.handled.push(params)
        await d.onHandle?.()
        if (d.takes) d.step = { ...request, status: DONE }
      }
      return {}
    },
    conversationCall: async (_, method) => {
      const conversation = { id: ID, annotations: { title: 'Cards' }, state: { runState: d.conv, updateTime: d.updated } }
      return method === 'GetConversation' ? { conversation } : method === 'ListConversations' ? { conversations: [conversation] } : {}
    } })
  t.after(() => runtime.stop())
  await runtime.start()
  d.card = async n => {
    await until(`card ${n}`, () => d.replies.length >= n)
    return d.replies[n - 1]
  }
  d.settled = async cards => {
    await delay(200) // ten list polls: a card that comes back would be here
    assert.equal(d.replies.length, cards)
  }
  d.node = node
  return d
}
const sent = answer => [{ cascadeId: ID, interaction: { trajectoryId: TRAJ, stepIndex: STEP, ...answer } }]

for (const [name, request, reply, answer] of [
  ['an allow', permission, { allow: true }, { permission: { allow: true, scope: 'PERMISSION_SCOPE_ONCE' } }],
  ['a deny', permission, { allow: false }, { permission: { allow: false, scope: 'PERMISSION_SCOPE_ONCE' } }],
  ['a chosen option', question, { answers: { [QUESTION]: 'Blue' } }, { askQuestion: { responses: [{ question: QUESTION, selectedOptionIds: ['1'] }] } }],
  ['an approved plan', plan, { approve: true }, { approvalInteraction: { confirm: true } }],
  ['a rejected plan', plan, { approve: false }, { approvalInteraction: { confirm: false } }],
]) {
  test(`${name} reaches a Desktop turn that waits and still runs, and the card shows once`, async t => {
    const d = await desktop(t, request)
    const { card, answer: give } = await d.card(1)
    assert.equal(card.reason ?? card.terminal_only, undefined)
    give(reply)
    await until('delivered', () => d.handled.length)
    await d.settled(1)
    assert.deepEqual(d.handled, sent(answer))
  })
}

test('an answer Desktop accepts and ignores is reported on a card to read, and nothing is sent again', async t => {
  const d = await desktop(t, permission, { takes: false })
  ;(await d.card(1)).answer({ allow: false })
  const { card, answer } = await d.card(2)
  assert.equal(card.terminal_only, true)
  assert.ok(card.reason)
  assert.notEqual(card.id, d.replies[0].card.id)
  assert.equal(d.node.last('runtime.sessions').sessions[0].status, 'blocked')
  answer({ allow: true }) // the hub refuses one on such a card; the companion sends none either
  await d.settled(2)
  assert.deepEqual(d.handled, sent({ permission: { allow: false, scope: 'PERMISSION_SCOPE_ONCE' } }))
})

for (const [name, request, reply, says] of [
  ['permission', permission, () => ({ allow: true }), card => card.reason],
  ['plan', plan, () => ({ approve: true }), card => card.plan.endsWith('\n\nReview the plan.') && card.plan],
  ['question', question, card => ({ answers: { [card.questions[0].question]: 'Red' } }), card => card.questions[0].question.endsWith('\n' + QUESTION) && card.questions[0].question],
]) {
  test(`a ${name} answer that cannot be sent is asked once more, saying so, then only to read`, async t => {
    const d = await desktop(t, request, { onHandle: () => { throw new Error('HTTP 500') } })
    const first = await d.card(1)
    first.answer(reply(first.card))
    const again = await d.card(2)
    assert.ok(says(again.card))
    assert.equal(again.card.terminal_only, undefined)
    again.answer(reply(again.card))
    const last = await d.card(3)
    assert.equal(last.card.terminal_only, true)
    assert.ok(says(last.card))
    assert.notEqual(says(last.card), says(again.card))
    await d.settled(3)
    assert.equal(d.handled.length, 2)
    assert.deepEqual(d.handled[0], d.handled[1])
    assert.equal(d.logs.filter(line => line.includes('was not delivered')).length, 2)
  })
}

test('a second try that arrives ends it', async t => {
  let calls = 0
  const d = await desktop(t, permission, { onHandle: () => { if (++calls === 1) throw new Error('HTTP 500') } })
  ;(await d.card(1)).answer({ allow: false })
  ;(await d.card(2)).answer({ allow: false })
  await until('delivered', () => d.step.status === DONE)
  await d.settled(2)
  assert.ok(d.handled.every(call => call.interaction.permission.allow === false))
})

for (const [name, change] of [
  ['the conversation is being cancelled', d => { d.conv = 'RUN_STATE_CANCELLING' }],
  ['the trajectory is being cancelled', d => { d.traj = 'CASCADE_RUN_STATUS_CANCELING' }],
  ['the step asks for something else', d => { d.step = { ...d.step, requestedInteraction: { permission: { resource: { action: 'command', target: 'rm -rf /' } } } } }],
  ['the step has moved on', d => { d.step = { ...d.step, status: 'CORTEX_STEP_STATUS_RUNNING' } }],
]) {
  test(`an allow is not sent when ${name} before it is checked`, async t => {
    const d = await desktop(t, permission)
    const { answer } = await d.card(1)
    change(d)
    answer({ allow: true })
    await delay(150)
    assert.deepEqual(d.handled, [])
  })
}

test('an allow is not sent when the step changes while it is checked', async t => {
  const d = await desktop(t, permission)
  const { answer } = await d.card(1)
  let reads = 0
  d.onSteps = () => { if (++reads === 2) d.step = { ...d.step, requestedInteraction: { permission: { resource: { action: 'command', target: 'rm -rf /' } } } } }
  answer({ allow: true })
  const next = await d.card(2)
  assert.equal(next.card.tool_input.target, 'rm -rf /')
  assert.equal(next.card.reason, undefined) // another request: nothing of it was answered
  assert.deepEqual(d.handled, [])
})

test('a card seen while the turn was at rest takes no answer once the turn runs', async t => {
  const d = await desktop(t, permission, { traj: 'CASCADE_RUN_STATUS_IDLE', conv: 'RUN_STATE_IDLE' })
  const { answer } = await d.card(1)
  d.traj = 'CASCADE_RUN_STATUS_RUNNING'
  d.conv = 'RUN_STATE_RUNNING'
  answer({ allow: true })
  await delay(150)
  assert.deepEqual(d.handled, [])
})
