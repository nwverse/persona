import test from 'node:test';
import assert from 'node:assert/strict';
import { liveConversation as fixture, wire } from './support/live-conversation-host.mjs';

const user = (id = 'u') => ({ id, kind: 'text', role: 'user', text: 'Request ' + id });
const narration = n => ({ id: 'n' + n, kind: 'text', role: 'assistant', text: 'Progress ' + n, narration: true });
const tool = n => ({ id: 't' + n, kind: 'tool_use', role: 'assistant', tool_use_id: 'read-' + n,
  tool_name: 'Read', tool_input: { file_path: 'file-' + n } });
const receipt = n => ({ id: 'r' + n, kind: 'tool_result', role: 'user', tool_use_id: 'read-' + n, text: 'Result ' + n });
const segment = n => [narration(n), tool(n), receipt(n)];
const answer = { id: 'final', kind: 'text', role: 'assistant', text: 'Answer' };

const prose = lines => lines.filter(row => row.message?.role === 'assistant').map(row => row.message.text);
const summaries = lines => lines.filter(row => row.processReply || row.message?.work);
const openedSteps = lines => lines.flatMap(row => row.message?.work?.inspectionSteps?.map(s => [s.id, s.result?.id]) ?? []);
const action = lines => {
  const header = lines.find(row => !!row.processReply);
  assert.ok(header, 'a visible, manually expandable process must own the live calls');
  return header.processReply;
};

for (const [kind, agent] of [['session', 'claude'], ['session', 'codex'], ['conversation', 'claude']]) {
  test(`B26 ${kind}/${agent}: live appended updates share a single summary and only the latest preview`, t => {
    const { render } = fixture(t, kind, agent);
    const items = [user(), ...segment(1)];
    let prior;
    for (let i = 2; i <= 6; i++) {
      items.push(...segment(i));
      const lines = render(items);
      assert.equal(summaries(lines).length, 1, 'a new step must not create a second top-level work row');
      assert.deepEqual(prose(lines), ['Progress ' + i]);
      assert.equal(lines[0].message.text, 'Request u');
      if (prior) assert.equal(summaries(lines)[0].id, prior, 'appending steps must not remount the disclosure');
      prior = summaries(lines)[0].id;
    }
    const withAnswer = render([...items, answer]);
    assert.equal(summaries(withAnswer).length, 1);
    assert.deepEqual(prose(withAnswer), ['Answer']);
    const done = render([...items, answer], false);
    assert.equal(summaries(done).length, 1);
    assert.deepEqual(prose(done), ['Answer']);
  });
}

test('B26 manual open survives append, preserves order, and closing restores one current preview', t => {
  const { render, view } = fixture(t);
  const items = [user(), ...segment(1), ...segment(2)];
  view.toggleProcess(action(render(items)));
  assert.deepEqual(prose(view.lines), ['Progress 1', 'Progress 2']);
  assert.deepEqual(openedSteps(view.lines), [['t1', 'r1'], ['t2', 'r2']]);
  const expanded = render([...items, ...segment(3)]);
  assert.deepEqual(expanded.filter(l => l.message).map(l => l.message.work?.inspectionSteps[0].id || l.message.itemId),
    ['u', 'n1', 't1', 'n2', 't2', 'n3', 't3']);
  view.toggleProcess(action(expanded));
  assert.equal(summaries(view.lines).length, 1);
  assert.deepEqual(prose(view.lines), ['Progress 3']);
  assert.equal(view.openProcesses.length, 0);
});

test('B26 collapsing a live turn never consumes a pending question, failure or later owner message', t => {
  const { render, model } = fixture(t);
  const approval = Object.assign(new wire.Decision(), { id: 'approval', kind: 'question', status: 'open' });
  model.personaQuestions = [approval];
  const error = {id: 'err', kind: 'provider_error', role: 'system', text: 'Unavailable'};
  const rows = [user(), ...segment(1), ...segment(2), error];
  const lines = render(rows);
  assert.ok(lines.some(row => row.decision === approval));
  assert.ok(lines.some(row => row.message?.event?.id === 'err'));
  assert.equal(summaries(lines).length, 1);
  const next = render([...rows, user('next'), ...segment(3), ...segment(4)]);
  assert.deepEqual(next.filter(row => row.message?.role === 'user').map(row => row.message.itemId), ['u', 'next']);
  assert.equal(summaries(next).length, 2);
});

test('B26 reopening settled history retains full narration, calls and result associations', t => {
  const { render, view } = fixture(t);
  const lines = render([user(), ...segment(1), ...segment(2), answer], false);
  assert.deepEqual(prose(lines), ['Answer']);
  assert.equal(summaries(lines).length, 1);
  view.toggleProcess(action(lines));
  assert.deepEqual(prose(view.lines), ['Progress 1', 'Progress 2', 'Answer']);
  assert.deepEqual(openedSteps(view.lines), [['t1', 'r1'], ['t2', 'r2']]);
  view.toggleProcess(action(view.lines));
  assert.deepEqual(prose(view.lines), ['Answer']);
});

test('B26 an explicit opening belongs to its own turn, including a late receipt after the next prompt', t => {
  const { render, view } = fixture(t);
  const first = [user(), ...segment(1), narration(2), tool(2)];
  view.toggleProcess(action(render(first)));
  const next = [...first, user('next'), ...segment(3), ...segment(4)];
  const lines = render([...next, receipt(2)]);
  assert.deepEqual(prose(lines), ['Progress 1', 'Progress 2', 'Progress 4']);
  assert.deepEqual(openedSteps(lines), [['t1', 'r1'], ['t2', 'r2']]);
  assert.equal(lines.filter(l => l.processReply).length, 2);
  view.toggleProcess(action(lines));
  assert.deepEqual(prose(view.lines), ['Progress 2', 'Progress 4']);
  assert.equal(summaries(view.lines).length, 2);
});

test('B26 authoritative prose survives intervening work and an uncommitted stream preview replaces narration', t => {
  const { render, view, model } = fixture(t);
  const rows = [user(), ...segment(1), { ...answer, id: 'body', text: 'Durable' }, ...segment(2)];
  const first = render(rows);
  assert.deepEqual(prose(first), ['Durable', 'Progress 2']);
  model.liveTranscriptText = 'Incoming answer';
  model.publishMessages();
  view.syncTimeline();
  assert.deepEqual(prose(view.lines), ['Durable', 'Incoming answer']);
  assert.equal(summaries(view.lines).length, 1);
  model.liveTranscriptText = '';
  const done = render([...rows, answer], false);
  assert.deepEqual(prose(done), ['Durable', 'Answer']);
  assert.equal(summaries(done).length, 1);
});

test('B26 failed calls have a collapsed indication and retain their evidence when opened', t => {
  const { render, view } = fixture(t);
  const failed = { ...receipt(1), is_error: true, text: 'EIO' };
  const rows = [user(), narration(1), tool(1), failed, ...segment(2)];
  const lines = render(rows);
  const reply = action(lines);
  assert.ok(view.processLabel(reply).includes('work_failure_count'));
  assert.equal(summaries(lines).length, 1);
  view.toggleProcess(reply);
  const failedStep = view.lines.find(l => l.message?.work)?.message.work.inspectionSteps[0];
  assert.equal(failedStep.failed, true);
  assert.equal(failedStep.result.text, 'EIO');
  view.toggleProcess(action(view.lines));
  assert.ok(view.processLabel(action(render([...rows, answer], false))).includes('work_failure_count'));
});

test('B26 a long interleaved turn mounts a bounded number of rows with linear message visits', t => {
  const { render, view, model } = fixture(t);
  function count(size) {
    render([user(), ...Array.from({length: size}, (_, i) => segment(i)).flat()]);
    let reads = 0;
    for (const message of model.messages) {
      for (const field of ['id', 'itemId', 'work']) {
        const value = message[field];
        Object.defineProperty(message, field, {get() { reads++; return value; }, configurable: true});
      }
    }
    view.syncTimeline();
    assert.equal(view.lines.length, 3);
    assert.equal(summaries(view.lines).length, 1);
    assert.deepEqual(prose(view.lines), ['Progress ' + (size - 1)]);
    assert.ok(reads >= size && reads < size * 100, 'unexpected message field reads: ' + reads);
    return reads;
  }
  const small = count(128);
  assert.ok(count(512) < small * 4.4);
});

test('B26 explicit disclosure remains open through settlement and exposes virtualized calls in one tap', t => {
  const { render, view } = fixture(t);
  const rows = [user(), narration(0), ...Array.from({length: 19}, (_, i) => [tool(i), receipt(i)]).flat(), ...segment(20)];
  view.toggleProcess(action(render(rows)));
  assert.deepEqual(view.lines.filter(l => l.workBatch).map(l => l.workBatch.length), [6, 6, 6, 1]);
  const open = action(view.lines).itemId;
  const settled = render([...rows, answer], false);
  assert.equal(action(settled).itemId, open);
  assert.deepEqual(prose(settled), ['Progress 0', 'Progress 20', 'Answer']);
  view.toggleProcess(action(settled));
  assert.deepEqual(prose(view.lines), ['Answer']);
  assert.equal(summaries(view.lines).length, 1);
  assert.equal(view.hiddenProcessAnchors.get('message:n0'), summaries(view.lines)[0].id);
});

test('B26 interrupted archived turns open locally without consuming notices or using the active stream', t => {
  const { render, view } = fixture(t);
  render([user('current'), ...segment(3), ...segment(4)]);
  const interrupted = { id: 'stop', kind: 'notice', role: 'system', text: 'Interrupted' };
  const archive = [user(), ...segment(1), ...segment(2), interrupted].map((row, i) => ({...row, seq: i + 1}));
  view.host.revisions = () => ({ selectedBranchGroupId: 'g', selectedBranchId: 'archive',
    branchView: () => ({ viewing_history: true, visible_items: archive, visible_feed: [] }) });
  view.syncTimeline();
  assert.equal(summaries(view.lines).length, 1);
  assert.deepEqual(prose(view.lines), ['Progress 2']);
  assert.ok(view.lines.some(l => l.message?.event?.id === 'stop'));
  const reply = action(view.lines);
  assert.equal(reply.historical, true);
  view.toggleProcess(reply);
  assert.deepEqual(openedSteps(view.lines), [['t1', 'r1'], ['t2', 'r2']]);
  assert.deepEqual(view.openProcesses, []);
});

test('B26 an in-flight command keeps its title and plain answers do not acquire a disclosure', t => {
  const { render, view } = fixture(t);
  const pending = { ...tool(2), tool_name: 'Bash', tool_input: {description: 'Inspect logs', command: 'ls'} };
  const lines = render([user(), ...segment(1), narration(2), pending]);
  assert.equal(view.processLabel(action(lines)), 'Inspect logs');
  const plain = render([user(), answer], false);
  assert.deepEqual(prose(plain), ['Answer']);
  assert.equal(summaries(plain).length, 0);
});

test('B26 a truncated page starting with an invisible thought does not expose all its narration', t => {
  const { render, view } = fixture(t);
  const hidden = { id: 'private', role: 'assistant', kind: 'thinking', text: 'Internal' };
  const lines = render([hidden, ...segment(1), ...segment(2)]);
  assert.equal(summaries(lines).length, 1);
  assert.deepEqual(prose(lines), ['Progress 2']);
  view.toggleProcess(action(lines));
  assert.deepEqual(prose(view.lines), ['Progress 1', 'Progress 2']);
});

test('B26 unchanged work keeps the same row across stream ticks and retains its reading anchor on completion', t => {
  const { render, model, view } = fixture(t);
  const items = [user(), ...segment(1), ...segment(2)];
  const before = render(items).find(l => l.processReply);
  assert.ok(before, 'a live summary is needed to restore the reading position');
  for (const text of ['A', 'Ans', 'Answer']) {
    model.liveTranscriptText = text;
    model.publishMessages();
    view.syncTimeline();
    assert.strictEqual(view.lines.find(l => l.processReply), before);
  }
  model.liveTranscriptText = '';
  const settled = render([...items, answer], false).find(l => l.processReply);
  assert.equal(view.hiddenProcessAnchors.get(before.readingId) ?? before.readingId, settled.readingId);
});
