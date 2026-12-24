import assert from 'node:assert/strict'
import { describe, it } from 'node:test'
import { mapToolInput, stepsToItems } from '../lib/map.js'
import { page } from '../../runtime-sdk/index.js'

// Shapes agy 1.5.15 writes for what subagents and background tasks send back (#14625); all text is synthetic.
const AT = '2026-11-24T08:00:00Z'
const PARENT = '00000000-0000-4000-8000-000000000001'
const CHILD = '00000000-0000-4000-8000-000000000002'
const wrap = (inner) => `The following is a <SYSTEM_MESSAGE> not actually sent by the user. It is provided by the system as important information to pay attention to.\n\n<SYSTEM_MESSAGE>\n${inner}\n</SYSTEM_MESSAGE>`
const message = (sender, content, priority = 'MESSAGE_PRIORITY_HIGH') => wrap(`[Message] timestamp=${AT} sender=${sender} priority=${priority} content=${content}`)
const reminder = wrap('Reminder: work efficiently. Batch independent reads.')
const step = (step_index, type, extra = {}) => ({ step_index, type, source: type === 'USER_INPUT' ? 'USER_EXPLICIT' : type === 'SYSTEM_MESSAGE' ? 'SYSTEM' : 'MODEL', status: 'DONE', created_at: AT, ...extra })
const system = (step_index, content) => step(step_index, 'SYSTEM_MESSAGE', { content })
const notices = (items) => items.filter((item) => item.kind === 'notice')

describe('agy SYSTEM_MESSAGE steps', () => {
  it('shows subagent reports, task results and notices, and keeps agy reminders hidden', () => {
    const { items } = stepsToItems([
      step(0, 'USER_INPUT', { content: 'Split the survey.' }),
      step(1, 'PLANNER_RESPONSE', { tool_calls: [{ name: 'invoke_subagent', args: { Role: 'Survey Worker', TypeName: 'self', Prompt: 'Summarize part one.' } }] }),
      system(2, reminder),
      system(3, message('system', `Subagent ${CHILD} has gone idle. This was the subagent's most recent response: Part one is done.\n\nThree findings follow.`)),
      system(4, message(`${PARENT}/task-7`, `Task id "${PARENT}/task-7" finished with result:\nCommand exited with code 2.\n\nCommand output:\nmissing input`)),
      system(5, message(`${PARENT}/task-8`, `Task id "${PARENT}/task-8" was canceled with result:\nTool execution was canceled`, 'MESSAGE_PRIORITY_LOW')),
      system(6, message('system', '[Notice] All your subagents and background tasks have been stopped due to server restart.', 'MESSAGE_PRIORITY_LOW')),
      system(7, message(CHILD, 'Part two is done.\n\n| a | b |')),
      step(8, 'PLANNER_RESPONSE', { content: 'All parts are in.' }),
    ])
    assert.deepEqual(notices(items).map(({ text, task, wake }) => ({ text, task, wake })), [
      { text: '子 Agent 完成 · Part one is done.', task: { kind: 'agent', status: 'completed', title: 'Part one is done.', task_id: CHILD, detail: 'Part one is done.\n\nThree findings follow.' }, wake: undefined },
      { text: 'task-7', task: { kind: 'task', status: 'failed', title: 'task-7', task_id: `${PARENT}/task-7`, exit_code: 2, detail: 'Command exited with code 2.\n\nCommand output:\nmissing input' }, wake: undefined },
      { text: 'task-8', task: { kind: 'task', status: 'stopped', title: 'task-8', task_id: `${PARENT}/task-8`, detail: 'Tool execution was canceled' }, wake: undefined },
      { text: 'All your subagents and background tasks have been stopped due to server restart.', task: undefined, wake: undefined },
      { text: '子 Agent · Part two is done.', task: { kind: 'agent', status: '', title: 'Part two is done.', task_id: CHILD, detail: 'Part two is done.\n\n| a | b |' }, wake: undefined },
    ])
    assert.doesNotMatch(JSON.stringify(items), /Reminder|SYSTEM_MESSAGE/)
  })

  it('keeps the generic wake notice on the resumed step, so an append after the report still carries it', () => {
    const report = message('system', `Subagent ${CHILD} has gone idle. This was the subagent's most recent response: Done.`)
    const base = [step(0, 'USER_INPUT', { content: 'Start a worker.' }), step(1, 'PLANNER_RESPONSE', { content: 'Started; waiting for it.' }), system(2, reminder), system(3, report), system(4, message(CHILD, 'Extra note.'))]
    const before = stepsToItems(base).items
    assert.deepEqual(notices(before).map((item) => [item.task?.title, item.wake]), [['Done.', undefined], ['Extra note.', undefined]])
    const pushed = Math.max(...before.map((item) => item.seq))
    const woken = stepsToItems([...base, step(5, 'PLANNER_RESPONSE', { content: 'The worker finished.' })])
    assert.deepEqual(woken.items.filter((item) => item.seq > pushed).map(({ kind, text, wake }) => [kind, text, wake]), [['notice', '后台任务有更新', true], ['text', 'The worker finished.', undefined]])
    assert.equal(woken.lastText, 'The worker finished.')
  })

  it('cuts a long report on the page and keeps it whole for session.item', () => {
    const long = 'Report line.\n' + 'x'.repeat(30 * 1024)
    const steps = [step(0, 'USER_INPUT', { content: 'go' }), system(1, message(CHILD, long))]
    const [page] = notices(stepsToItems(steps).items)
    assert.equal(page.full_size, Buffer.byteLength(long))
    assert.ok(Buffer.byteLength(page.task.detail) < 25 * 1024)
    const [full] = notices(stepsToItems(steps, { full: true }).items)
    assert.equal(full.task.detail, long)
    assert.equal(full.full_size, undefined)
  })

  it('keeps server-restart notice plain in an idle /compact tail while preserving real task and sub-agent receipts', () => {
    const tWork = '2026-12-20T11:31:25Z'
    const tCompact = '2026-12-20T11:42:41Z'
    const steps = [
      step(0, 'USER_INPUT', { created_at: '2026-12-20T10:21:27Z', content: 'Update the parser module and run tests.' }),
      step(1, 'PLANNER_RESPONSE', { created_at: '2026-12-20T11:31:11Z', content: '', tool_calls: [{ name: 'run_command', args: { CommandLine: 'npm test' } }] }),
      step(2, 'GENERIC', { created_at: '2026-12-20T11:31:23Z', content: 'Created At: 2026-12-20T11:31:23Z\nCompleted At: 2026-12-20T11:31:24Z\nOK' }),
      step(3, 'PLANNER_RESPONSE', { created_at: tWork, content: 'Updated the parser module and verified tests pass.' }),
      step(4, 'USER_INPUT', { created_at: tCompact, content: '<USER_REQUEST>\n/compact\n</USER_REQUEST>' }),
      step(5, 'SYSTEM_MESSAGE', {
        created_at: tCompact,
        content: wrap(`[Message] timestamp=${tCompact} sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart. If you want a subagent to continue working, it needs to be revived by sending it a new message. If resuming work, please check on status and restart as needed.`),
      }),
      step(6, 'CHECKPOINT', {
        source: 'SYSTEM',
        created_at: tCompact,
        input_tokens: 4000,
        cache_read_tokens: 300000,
        content: '# Resuming from a compaction\nSummary of prior completed work.',
      }),
    ]
    const mapped = stepsToItems(steps, { turnEnded: true })
    const paged = page(mapped.items, { turns: 1 }, { history: 'h1', toSeq: steps.length })
    const tail = paged.items.slice(-4)
    assert.equal(tail[0].kind, 'turn_duration')
    assert.equal(tail[0].turn_duration?.source, 'agy_turn_end')
    assert.equal(tail[1].kind, 'notice')
    assert.equal(tail[1].text, '压缩上下文')
    assert.equal(tail[1].task, undefined)
    assert.equal(tail[2].role, 'system')
    assert.equal(tail[2].kind, 'notice')
    assert.match(tail[2].text, /^All your subagents and background tasks have been stopped due to server restart\./)
    assert.equal(tail[2].task, undefined)
    assert.equal(tail[2].wake, undefined)
    assert.equal(tail[3].kind, 'notice')
    assert.equal(tail[3].text, '上下文已压缩')
    assert.equal(tail[3].task, undefined)

    // Background-only server restart variant is also plain notice without task.
    const bgOnly = stepsToItems([
      step(0, 'USER_INPUT', { content: 'Run checks.' }),
      step(1, 'PLANNER_RESPONSE', { content: 'Checks done.' }),
      system(2, message('system', '[Notice] All your background tasks have been stopped due to server restart. Interrupted subagents are being resumed automatically.', 'MESSAGE_PRIORITY_NORMAL')),
    ], { turnEnded: true })
    const [bgNotice] = notices(bgOnly.items)
    assert.equal(bgNotice.task, undefined)
    assert.match(bgNotice.text, /^All your background tasks have been stopped due to server restart\./)

    // Spoofed restart text from a real background task or sub-agent MUST keep its task metadata.
    const spoofed = stepsToItems([
      step(0, 'USER_INPUT', { content: 'Run worker.' }),
      step(1, 'PLANNER_RESPONSE', { content: 'Waiting on worker.' }),
      system(2, message(`${PARENT}/task-1`, '[Notice] All your subagents and background tasks have been stopped due to server restart.')),
      system(3, message('system', `Subagent ${CHILD} has gone idle. This was the subagent's most recent response: All your subagents and background tasks have been stopped due to server restart.`)),
      system(4, message(CHILD, 'All your subagents and background tasks have been stopped due to server restart.')),
    ], { turnEnded: true })
    const spoofedNotices = notices(spoofed.items)
    assert.equal(spoofedNotices.length, 3)
    assert.equal(spoofedNotices[0].task?.kind, 'task')
    assert.equal(spoofedNotices[0].task?.task_id, `${PARENT}/task-1`)
    assert.equal(spoofedNotices[1].task?.kind, 'agent')
    assert.equal(spoofedNotices[1].task?.status, 'completed')
    assert.equal(spoofedNotices[1].task?.task_id, CHILD)
    assert.equal(spoofedNotices[2].task?.kind, 'agent')
    assert.equal(spoofedNotices[2].task?.task_id, CHILD)

    // A restart interrupting an unfinished turn (running background task, no turn_duration) stays open.
    const interrupted = stepsToItems([
      step(0, 'USER_INPUT', { content: 'Start long build.' }),
      step(1, 'PLANNER_RESPONSE', { content: '', tool_calls: [{ name: 'run_command', args: { CommandLine: 'npm run build' } }] }),
      step(2, 'GENERIC', { status: 'RUNNING', content: `Tool is running as a background task with task id: ${PARENT}/task-2` }),
      system(3, message('system', '[Notice] All your subagents and background tasks have been stopped due to server restart.', 'MESSAGE_PRIORITY_LOW')),
    ], { turnEnded: false })
    assert.equal(interrupted.items.some((it) => it.kind === 'turn_duration'), false)
    assert.equal(notices(interrupted.items)[0]?.task, undefined)
  })
})

describe('agy invoke_subagent card', () => {
  it('falls back to Role, TypeName and Prompt', () => {
    assert.deepEqual(mapToolInput('invoke_subagent', { Role: 'Survey Worker', TypeName: 'self', Model: 'inherit', Prompt: 'Summarize part one.' }), { description: 'Survey Worker', prompt: 'Summarize part one.' })
    assert.deepEqual(mapToolInput('invoke_subagent', { TypeName: 'image-generator', Prompt: 'Draw it.' }), { description: 'image-generator', prompt: 'Draw it.' })
    assert.deepEqual(mapToolInput('invoke_subagent', { toolSummary: 'Older shape', Subagents: 'Do it.' }), { description: 'Older shape', prompt: 'Do it.' })
  })
})
