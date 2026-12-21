import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const read = path => readFileSync(new URL(`../entry/src/main/ets/${path}.ets`, import.meta.url), 'utf8');
const cards = read('components/AssistantCards');
const plan = read('components/AssistantPlanCard');

function section(source, start, end) {
  const from = source.indexOf(start);
  const to = source.indexOf(end, from + start.length);
  assert.ok(from >= 0 && to > from, `expected ${start} before ${end}`);
  return source.slice(from, to);
}

test('Wave 91: the feed and tray delegate Plan rendering without growing the shells', () => {
  for (const [name, source, limit] of [
    ['AssistantCards', cards, 4800],
    ['Index', read('pages/Index'), 6800],
    ['Conversation', read('components/Conversation'), 6500]
  ]) {
    const lines = source.trimEnd().split('\n').length;
    assert.ok(lines < limit, `${name}: ${lines} lines, expected fewer than ${limit}`);
  }
  assert.match(plan, /@ComponentV2\s+export struct AssistantPlanCard\s*\{/);
  assert.match(cards, /@Builder renderPlan\([^)]*\)\s*\{\s*AssistantPlanCard\(\{/);
  assert.match(cards, /'kind'\) === 'plan'\) this\.renderPlan\(item, !this\.detailOnly, false\)/);
  assert.match(cards, /entry\.kind === 'plan'\) this\.renderPlan\(entry\.data, false, this\.pinnedTrayPlan\?\.id === entry\.id\)/);
  assert.doesNotMatch(cards, /@Builder (?:planCard|planSummary|plannedTask|editTask)\(|this\.feed\.startPlan\(/);
});

test('Wave 91: each Plan hook has one owner, including Wave 82 confirmation, undo and pinned Start', () => {
  const hooks = [
    'assistant.detail.plan.', 'assistant.plan.perm.load', 'assistant.plan.perm.changed', 'assistant.plan.perm.error',
    'assistant.plan.edit', 'assistant.plan.more', 'assistant.plan.start', 'assistant.plan.overlap.open',
    'assistant.plan.task.prerequisites.', 'assistant.plan.task.pipeline.', 'assistant.plan.task.view_covering.',
    'assistant.plan.task.settled.', 'assistant.plan.task.failure.', 'assistant.plan.settled.summary.',
    'assistant.plan.settled.view.', 'plan.task.permission.confirm', 'plan.task.permission.confirm.undo',
    'plan.task.permission.blocked', 'plan.task.permission.blocked.detail', 'assistant.plan.editor.start',
    'tray.plan.start', 'tray.plan.edit', 'assistant.plan.dismiss', 'action-tray.plan-actions',
    'action-tray.step.', 'action-tray.plan-step.', 'action-tray.original.', 'action-tray.row-steps.'
  ];
  for (const hook of hooks) {
    const prefix = `.id('${hook}'`;
    assert.equal(plan.split(prefix).length - 1, 1, hook);
    assert.ok(!cards.includes(prefix), `${hook} still present in the host`);
  }
  // action-tray.open-task. is intentionally used by both non-plan tray rows in AssistantCards and plan tray rows in AssistantPlanCard.
  assert.equal(plan.split(".id('action-tray.open-task.'").length - 1, 1, 'action-tray.open-task. in plan');
  assert.equal(cards.split(".id('action-tray.open-task.'").length - 1, 1, 'action-tray.open-task. in host');
  assert.match(plan, /\.id\('action-tray\.plan-step\.' \+ entry\.id \+ '\.' \+ String\(idx\)\)/);
  assert.match(plan, /\.id\(this\.editorNodeId\)/);
  assert.match(plan, /idPrefix: 'assistant\.plan\.second_opinion\.'/);
  assert.match(plan, /idPrefix: 'assistant\.plan_editor\.second_opinion\.'/);
});

test('Wave 91: blocked and preview labels wrap inside the width left by their controls', () => {
  const actions = section(plan, 'if (!actionsPinned) Row', "Object.keys(Wire.object(this.plan(item), 'suggestion'))");
  assert.doesNotMatch(actions, /Blank\s*\(/);
  const status = section(actions, ".id('assistant.plan.more')", ".id('assistant.plan.start')");
  assert.match(status, /Text\(this\.planAllBlocked\(item\) \? tr\('perm_all_blocked'\)/);
  for (const key of ['perm_all_blocked', 'perm_preview_checking', 'perm_changed_notice',
    'perm_preview_failed', 'perm_unverified_confirmed_status']) {
    const label = plan.match(new RegExp(`Text\\([^\\n]*tr\\('${key}'\\)[^\\n]*(?:\\n\\s*\\.[^\\n]+)*`))?.[0];
    assert.ok(label, `missing ${key} label`);
    assert.match(label, /\.layoutWeight\(1\)/, key);
    assert.match(label, /\.wordBreak\(WordBreak\.BREAK_WORD\)/, key);
    assert.doesNotMatch(label, /\.maxLines\(|\.textOverflow\(/, key);
  }
  const pinned = section(plan, '@Builder pinnedPlanActions', 'PlanTrayActions({');
  assert.match(pinned, /Text\(tr\('perm_all_blocked'\)\)[\s\S]*?\.width\('100%'\)/);
  assert.doesNotMatch(pinned, /Blank\s*\(|\.maxLines\(/);
  assert.match(plan, /Flex\(\{ wrap: FlexWrap\.Wrap[^\n]+\n\s*ForEach\(this\.planTaskExecChoice\(item, index\)!\.allowedModes/);
});
