import assert from 'node:assert/strict'
import { test } from 'node:test'
import { takenMessages } from '../lib/turn-record.js'

const input = (content, client_msg_id) => ({ type: 'USER_INPUT', source: 'USER_EXPLICIT', content, client_msg_id })
const one = { id: 'one', text: 'Look at the logs' }, two = { id: 'two', text: 'Then the tests' }
const settled = { settled: true }

for (const [what, sent, recorded, options, want] of [
  ['an empty record of an idle Antigravity: it never took the message', [one], [], settled, ['unread']],
  ['the same while it is still busy, or its record is behind', [one], [], {}, ['unknown']],
  ['recorded with its id', [one], [input('anything', 'one')], {}, ['read']],
  ['recorded without an id, by its words', [one], [input('Look at the logs')], {}, ['read']],
  ['recorded with other line breaks', [{ text: 'Look\r\nat the logs' }], [input('Look\nat the logs')], { before: [], settled: true }, ['read']],
  ['a long one, recorded without its middle', [{ text: `Look ${'at '.repeat(50)}the logs` }], [input('Look at \n<truncated 120 bytes>\nat the logs')], { before: [], settled: true }, ['read']],
  ['a message without words, and an input that nobody knows', [{ text: '' }], [input('typed somewhere else')], { before: [], settled: true }, ['unknown']],
  ['a short message, and an input that only has it in the middle', [{ text: 'ok' }], [input('is this ok now')], { before: [], settled: true }, ['unknown']],
  ['an input that reads like something else: it can be this one or not', [one], [input('photo 1')], { before: [], settled: true }, ['unknown']],
  ['recorded with its quote, after a turn that was cut with all of its messages recorded', [one], [input('Look at the logs\n\nContent of a quote')], { before: [], work: 'maybe', settled: true }, ['read']],
  ['the same when a message of the turn before is not recorded yet', [two], [input('Then the tests\n\nContent of a quote')], { before: [one], settled: true }, ['unknown']],
  ['the same when nobody knows what is still to come', [one], [input('Look at the logs\n\nContent of a quote')], settled, ['unknown']],
  ['the first of two is recorded', [one, two], [input('Look at the logs')], settled, ['read', 'unread']],
  ['only the second of two is recorded', [one, two], [input('Then the tests')], settled, ['unread', 'read']],
  ['a turn that worked', [one], [], { work: 'sure' }, ['read']],
  ['the same with a message that joined it', [one, two], [], { work: 'sure', settled: true }, ['read', 'unread']],
  ['work right after a cut can be the turn before', [one], [], { work: 'maybe', settled: true }, ['unknown']],
  ['the late record of the message before', [two], [input('Look at the logs')], { before: [one], settled: true }, ['unread']],
  ['the late record of the message before, with its id', [two], [input('x', 'one')], { before: [one], settled: true }, ['unread']],
  ['both are recorded', [two], [input('Look at the logs'), input('Then the tests')], { before: [one] }, ['read']],
  ['the same words twice, one record: nobody can say whose', [{ text: 'Go on' }], [input('Go on')], { before: [{ text: 'Go on' }], settled: true }, ['unknown']],
  ['the same words twice, both recorded', [{ text: 'Go on' }], [input('Go on'), input('Go on')], { before: [{ text: 'Go on' }] }, ['read']],
  ['the same words twice, none recorded', [{ text: 'Go on' }], [], { before: [{ text: 'Go on' }], settled: true }, ['unread']],
  ['nothing went out', [], [input('typed in the terminal')], settled, []],
]) {
  test(`taken: ${what}`, () => assert.deepEqual(takenMessages(sent, recorded, options), want))
}

test('taken: whatever the record misses, one that it has is never sent again, and none is given up before it is settled', () => {
  let seed = 11
  const next = n => (seed = seed * 48271 % 2147483647) % n
  const texts = ['Go on', 'Look at the logs', 'Then the tests', 'Stop there']
  for (let round = 0; round < 5000; round++) {
    const message = i => ({ text: texts[next(texts.length)], ...next(2) ? { id: `m${round}-${i}` } : {} })
    const before = Array.from({ length: next(3) }, (_, i) => message(i)), sent = Array.from({ length: 1 + next(3) }, (_, i) => message(9 + i))
    const took = sent.map(() => next(2) === 1), late = before.map(() => next(2) === 1)
    const record = message => input(message.text, message.id && next(2) ? message.id : undefined)
    const recorded = [...before.filter((_, i) => late[i]), ...sent.filter((_, i) => took[i])].map(record)
    const settled = next(2) === 1, work = [undefined, 'maybe', 'sure'][next(3)]
    const got = takenMessages(sent, recorded, { before, settled, work })
    assert.equal(got.length, sent.length)
    // A message whose words went out once has one answer. The same words sent twice are told apart only by an id.
    sent.forEach((each, i) => {
      const same = [...before, ...sent].filter(other => other.text === each.text).length > 1
      if (took[i] && !same) assert.equal(got[i], 'read', `round ${round}`)
      if (took[i]) assert.notEqual(settled && !same ? got[i] : 'read', 'unread', `round ${round}`)
      if (!settled) assert.notEqual(got[i], 'unread', `round ${round}`)
      if (!took[i] && !same && settled && !(i === 0 && work)) assert.equal(got[i], 'unread', `round ${round}`)
    })
  }
})
