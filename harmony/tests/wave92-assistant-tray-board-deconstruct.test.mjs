import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { foldRunningTaskIds } from '../entry/src/main/ets/core/AssistantCardText.ts';
import { DecisionEvidenceRetryTracker } from '../entry/src/main/ets/core/DecisionEvidenceState.ts';

const read = path => readFileSync(new URL(`../entry/src/main/ets/${path}.ets`, import.meta.url), 'utf8');
const cards = read('components/AssistantCards');
const panel = read('components/AssistantTrayPanel');
const board = read('components/AssistantTaskBoard');

function member(source, name) {
  const match = source.match(new RegExp(`^  (?:private |@Builder )?${name}\\([^]*?^  }`, 'm'));
  assert.ok(match, `missing ${name}`);
  return match[0].replace('@Builder ', '');
}

test('Wave 92: only the host owns native actions and sheets; typed slots delegate both ways', () => {
  for (const [name, source, limit] of [['AssistantCards', cards, 3500], ['Index', read('pages/Index'), 6800],
    ['Conversation', read('components/Conversation'), 6500]]) {
    assert.ok(source.trimEnd().split('\n').length < limit, `${name} must stay below ${limit} lines`);
  }
  for (const [name, source, render, layout] of [
    ['AssistantTaskBoard', board, 'renderTaskBoard', ['taskBoard', 'boardBucketsOrder', 'boardSectionTitle']],
    ['AssistantTrayPanel', panel, 'renderTrayPanel', ['trayList', 'taskRow', 'trayTodoExpanded', 'trayTodoVerifyBody',
      'trayTodoDecisionBody', 'trayProgressStepsBody', 'trayDecisionMenu', 'decisionVisualEvidenceSection',
      'decisionInlineImagesSection', 'enlargedImageSheetBuilder']]
  ]) {
    assert.match(source, new RegExp(`@ComponentV2\\s+export struct ${name}\\s*\\{`));
    assert.match(member(cards, render), new RegExp(`${name}\\(\\{`));
    assert.doesNotMatch(source, /\b(?:Button|MenuItem)\s*\(|\.onClick\(/);
    for (const method of layout) {
      member(source, method);
      assert.doesNotMatch(cards, new RegExp(`(?:@Builder|private) ${method}\\(`));
    }
    for (const [, slot] of source.matchAll(/@BuilderParam (\w+):/g)) {
      assert.match(source, new RegExp(`this\\.${slot}\\(`));
      assert.match(cards, new RegExp(`\\b${slot}: \\(`));
    }
  }
  assert.match(cards, /if \(this\.trayOpen\) this\.renderTrayPanel\(\)/);
  assert.match(cards, /bindSheet\(\$\$this\.boardOpen,\s*this\.renderTaskBoard\(\)/);
  assert.match(cards, /bindSheet\(\$\$this\.images\.enlargedImageOpen,\s*this\.renderTrayImage\(\)/);
});

test('Wave 92: board, tray, decision, verification and dock hooks retain their owners and multiplicity', () => {
  const hooks = source => [...source.matchAll(/\.id\('((?:tasks-board|action-tray|chat\.tasks|tray[.-])[^']*)'/g)]
    .map(match => match[1]).sort();
  assert.deepEqual(hooks(board), ['tasks-board', 'tasks-board.section.']);
  assert.deepEqual(hooks(panel), [
    'action-tray.title', 'action-tray.summary-status', 'action-tray.summary-card', 'action-tray.empty',
    'action-tray.todo-expanded.', 'action-tray.rows', 'chat.tasks.time.', 'chat.tasks.group.', 'chat.tasks.tray',
    'tray.decision.image_viewer', 'tray.decision.visual_evidence.', 'tray.decision.pending.', 'tray.decision.outcome.',
    'tray.decision.outcome.', 'tray.decision.question.', 'tray.decision.detail.', 'tray.decision.follow_up.',
    'tray.decision.blocker.', 'tray.decision.blocked_banner.', 'tray.decision.reply_input.', 'tray.decision.reply_unsure.',
    'tray.verify.recheck.', 'tray.verify.summary.', 'tray.verify.return_input.'
  ].sort());
  assert.deepEqual(hooks(cards), [
    'tasks-board-close', 'tasks-board.', 'action-tray.board', 'action-tray.close', 'action-tray.step.',
    'action-tray.open-task.', 'action-tray.open-task.', 'tray-accept-all', 'tray.plan.start', 'tray.plan.edit',
    'chat.tasks.', 'chat.tasks.', 'chat.tasks.question.', 'chat.tasks.summary', 'chat.tasks.summary.new', 'chat.tasks.edge_fade',
    'tray.decision.visual.', 'tray.decision.inline_img.', 'tray.decision.image_viewer.close', 'tray.decision.restore.',
    'tray.decision.blocked_resend.', 'tray.decision.blocked_dismiss.', 'tray.decision.blocked_terminal.',
    'tray.decision.more.', 'tray.decision.option.', 'tray.decision.other.', 'tray.decision.more.',
    'tray.decision.reply_cancel.', 'tray.decision.reply_check.', 'tray.decision.reply_send.', 'tray.verify.criterion.',
    'tray.verify.return_cancel.', 'tray.verify.return_submit.', 'tray.verify.details.', 'tray.verify.return.', 'tray.verify.pass.'
  ].sort());
  assert.match(cards, /\.id\(this\.markDoneArmedId === entry\.id \? 'action-tray\.mark-done\.confirm' : 'action-tray\.mark-done'\)/);
  assert.match(panel, /\.id\('chat\.tasks\.time\.' \+ entry\.kind \+ '\.' \+ entry\.id\)/);
});

test('Wave 92: Done can scroll a full gap clear of the fade without moving Needs or Progress', () => {
  const strip = member(cards, 'taskDock');
  const tokens = read('design/Tokens');
  const vp = name => Number(tokens.match(new RegExp(`readonly ${name}: number = (\\d+);`))?.[1]);
  assert.equal(vp('fine'), 4);
  assert.equal(vp('spaceXl'), 24);
  assert.ok(vp('gap') >= 8);
  assert.match(strip, /Scroll\(\) \{[^]*?Row\(\{space:8\}\)[^]*?ForEach\(\['needs','progress','verify','parked','review','done'\]/);
  assert.match(strip, /if \(bucket==='needs' \|\| bucket==='progress' \|\|/);
  assert.match(strip, /\.constraintSize\(\{minHeight:32\}\)\.flexShrink\(0\)\.padding\(\{left:11,right:9,top:5,bottom:5\}\)/);
  assert.doesNotMatch(strip.slice(strip.indexOf('Text(this.trayLabel(bucket))'), strip.indexOf('.constraintSize({minHeight:32})')), /\.(?:width|maxLines|textOverflow|clip)\(/);
  assert.match(strip, /\.responseRegion\(\{x:0,y:-6,width:'100%',height:44\}\)\.accessibilitySelected/);
  assert.match(strip, /this\.openTray\(bucket\); \}\)\.id\('chat\.tasks\.'\+bucket\)/);
  assert.match(strip, /\.padding\(\{ left: Tokens\.fine, right: Tokens\.spaceXl \+ Tokens\.gap, top: 2, bottom: 3 \}\)\s*\}\.scrollable\(ScrollDirection\.Horizontal\)\.scrollBar\(BarState\.Off\)\.width\('100%'\)\.align\(Alignment\.Start\)/);
  assert.match(strip, /Row\(\)\s*\.width\(Tokens\.spaceXl\)[^]*?\.hitTestBehavior\(HitTestMode\.None\)\s*\.accessibilityLevel\('no'\)\s*\.id\('chat\.tasks\.edge_fade'\)/);
});

// Run production builders, replacing ArkUI containers with blocks and recording modifier chains.
// Keep the actual ForEach filters, keys, host slot closures and click handlers intact.
function component(source, names, bindings) {
  const methods = names.map(name => member(source, name)).join('\n')
    .replace(/^( +)Button\(\{[^\n]+?\}\) \{(.*?)\}$/gm, '$1Button(() => {$2})')
    .replace(/^( +)Button\(\{[^\n]+?\}\) \{\n([^]*?)^\1\}/gm, '$1Button(() => {\n$2$1})')
    .replace(/\b(?:Column|Row|Stack|Scroll)\([^)]*?\) \{|\bFlex\(\{[^]*?\}\) \{/g, '{')
    .replace(/\}(\s*)\.(width|layoutWeight|constraintSize)\(/g, '}; node()$1.$2(');
  const code = stripTypeScriptTypes(`class View {\n${methods}\n}`);
  return new (new Function(...Object.keys(bindings), `return ${code}`)(...Object.values(bindings)))();
}

function harness() {
  const buttons = new Map(), labels = [], keys = [], rows = [], areas = [], cardsShown = [];
  function node(record = {}) {
    const chain = new Proxy({}, { get: (_, name) => value => {
      if (name === 'id' && record.button) buttons.set(value, record);
      if (name === 'onAreaChange') areas.push(value);
      record[name] = value;
      return chain;
    }});
    return chain;
  }
  const ui = {
    node, Blank: node, Row: node, Divider: node, SymbolGlyph: () => node(), $r: key => key,
    Button: content => { content(); return node({ button: true }); },
    Text: label => { labels.push(label); return node(); }, tr: key => key,
    Tokens: node(), PhoneStyle: node(), Motion: node(), ButtonStyles: node(), Haptics: node(),
    Colors: {}, Color: {}, FontWeight: {}, TextAlign: {}, Alignment: {}, HorizontalAlign: {}, BlurStyle: {}, BarState: {},
    ForEach: (items, render, key) => items.forEach((item, i) => { keys.push(key(item, i)); render(item, i); }),
    boardRowContent: row => rows.push({ row }),
    needsTimeTint: tone => tone,
    trayRowContent: (row, env, state, detail, note, time, expandable, expanded) =>
      rows.push({ row, detail, note, expandable, expanded }),
    summaryTrayHeaderText: title => title, summaryTrayTitle: () => 'Summary', summaryEntryCount: () => 1,
    summaryEnvelopeItem: view => view, AssistantViewCard: props => cardsShown.push(props), PinnedProgressActionStrip: () => {}
  };
  const taskBoard = component(board, ['taskBoard', 'boardBucketsOrder', 'boardSectionTitle'], ui);
  const tray = component(panel, ['trayList', 'trayEmptyText', 'taskRow', 'trayDetail', 'rowNote',
    'isTrayRowExpandableInPlace'], ui);
  const host = component(cards, ['renderTrayPanel', 'renderTaskBoard', 'boardCloseButton', 'boardRowButton',
    'openBoardRow', 'trayRowButton', 'activateTray', 'visibleTrayRows', 'runningFoldedResult'], {
    ...ui, foldRunningTaskIds, allFeedTodos: () => [], Wire: { text: (data, key) => data[key] || '' },
    AssistantTaskBoard: props => Object.assign(taskBoard, props), AssistantTrayPanel: props => Object.assign(tray, props)
  });
  Object.assign(host, {
    boardRows: [], trayRows: [], feed: {}, active: true, trayOpen: true, boardOpen: true, expandedEntry: '',
    trayOwner: 'a', trayScope: () => 'a', trayHeight: () => 180, trayCount: () => 1, trayTitleHasCount: () => false,
    trayLabel: bucket => bucket, headerButtons() {}, images: { prefetchDecisionImages() {} },
    supersededInfoForTodo: () => ({ text: 'Updated' }), rowState: () => 'Ready', rowStepsFor: () => ({ opens: true })
  });
  function renderBoard() { host.renderTaskBoard(); taskBoard.environment = {}; taskBoard.taskBoard(); }
  function renderTray() { host.renderTrayPanel(); tray.environment = {}; tray.trayList(); }
  return { host, tray, renderBoard, renderTray, buttons, labels, keys, rows, areas, cardsShown };
}

function task(bucket, id, kind = 'todo') {
  return { bucket, id, kind, title: id, note: 'Note', status: 'open', data: { id }, key: () => `${kind}:${id}` };
}

test('Wave 92: the board regroups live rows, falls back from Progress and resolves retained taps against the current owner', () => {
  const { host, renderBoard, buttons, labels, rows, keys } = harness();
  renderBoard();
  assert.deepEqual(labels, ['task', 'tray_empty_tasks', 'tray_empty_tasks_detail']);
  const working = task('working', 'w'), needs = task('needs', 'n'), done = task('done', 'd');
  host.boardRows = [done, working, needs];
  host.boardBucketFilter = 'progress';
  renderBoard();
  assert.deepEqual(rows.map(item => item.row), [working]);
  assert.ok(keys.includes('0:todo:w:w:Note:open'));
  host.boardRows = [done, needs];
  renderBoard();
  assert.deepEqual(rows.map(item => item.row), [working, needs, done]);
  assert.ok(labels.includes('needs_you · 1'));
  const tap = buttons.get('tasks-board.todo.n').onClick;
  const current = { kind: 'todo', id: 'fresh' }, opened = [];
  host.boardRows = [{ ...needs, resource: current }];
  host.onOpenTodo = row => opened.push(row);
  host.trayOwner = 'b'; tap();
  assert.deepEqual(opened, []);
  host.trayOwner = 'a'; tap();
  assert.deepEqual(opened, [current]);
  assert.equal(host.boardOpen, false);
  host.boardOpen = true; buttons.get('tasks-board-close').onClick();
  assert.equal(host.boardOpen, false);
});

test('Wave 92: retained tray getters follow state, row expansion and summary replace one another, and sizing returns to the dock', () => {
  const { host, tray, renderTray, rows, buttons, areas, cardsShown } = harness();
  const calls = [];
  tray.trayTodoExpanded = row => calls.push(row.bucket);
  tray.trayProgressStepsBody = (row, steps) => calls.push([row.id, steps.opens]);
  host.message = data => calls.push(data.id);
  host.renderPlan = (data, summary, pinned) => calls.push([data.id, summary, pinned]);
  host.pinnedPlanActions = (row, owner) => calls.push([row.id, owner]);
  const plan = task('needs', 'p', 'plan'), needs = task('needs', 'n');
  host.trayRows = [needs, task('verify', 'v'), task('progress', 'w'), task('needs', 'm', 'message'), plan];
  host.trayBucket = 'needs'; renderTray();
  assert.deepEqual(rows.map(item => item.row.id), ['n', 'm', 'p']);
  const retained = rows[0], button = buttons.get('chat.tasks.todo.n');
  assert.equal(button.accessibilityText, 'n、Ready、Updated');
  assert.equal(retained.expanded(), false);
  button.onClick();
  host.rowState = () => 'Changed';
  assert.equal(retained.detail(), 'Changed');
  assert.equal(retained.expanded(), true);
  areas.at(-1)({}, { height: '120' });
  assert.equal(host.trayContentHeight, 120);
  for (const row of host.trayRows) {
    host.trayBucket = row.bucket; host.expandedEntry = row.key(); renderTray();
  }
  host.pinnedTrayPlan = plan; renderTray();
  assert.deepEqual(calls, ['needs', 'verify', ['w', true], 'm', ['p', false, false], ['p', false, true], ['p', 'a']]);
  rows.length = 0;
  host.pinnedTrayPlan = undefined; host.trayBucket = 'summary'; host.summaryProgressView = () => ({ id: 'current' });
  renderTray();
  assert.equal(cardsShown[0].cardKey, 'current');
  assert.equal(cardsShown[0].active, true);
  assert.equal(rows.length, 0, 'summary must not render task rows');
  const owner = tray.trayOwner;
  assert.equal(tray.trayIsCurrent(owner), true);
  host.trayOpen = false;
  assert.equal(tray.trayIsCurrent(owner), false);
  host.trayOpen = true; host.trayOwner = 'b'; host.trayScope = () => 'b';
  assert.equal(tray.trayIsCurrent(owner), false, 'a retired panel cannot act for the new owner');
});

test('Wave 92: the host folds running children but keeps independent progress rows and live step affordances', () => {
  const { host, renderTray, rows } = harness();
  const root = task('progress', 'parent'), child = task('progress', 'child'), agent = task('progress', 'session', 'agent');
  child.data.part_of = root.id;
  host.trayBucket = 'progress';
  host.trayRows = [root, child, agent];
  renderTray();
  assert.deepEqual(rows.map(item => item.row), [root, agent]);
  assert.equal(rows[0].expandable(), true);
  host.rowStepsFor = () => ({ opens: false });
  assert.equal(rows[0].expandable(), false);
});

test('Wave 92: retiring the image viewer releases pixels and a late failure cannot poison a replacement request', async () => {
  const source = panel.match(/export class TrayDecisionImages \{[^]*?^\}/m)[0].replace('export ', '').replaceAll('@Trace ', '');
  const Images = new Function('DecisionEvidenceRetryTracker', 'Haptics', `return ${stripTypeScriptTypes(source)}`)(
    DecisionEvidenceRetryTracker, { selection() {} });
  const pending = [];
  let scope = 'first', releases = 0;
  const feed = { fetchDecisionVisualImageResult: () => new Promise(resolve => pending.push(resolve)) };
  const images = new Images(() => feed, () => '', () => scope, () => true);
  const shot = { imageUrl: 'evidence', previewUrl: '', label: 'Image', caption: '' };
  images.ensureVisualShotLoaded('t', shot);
  images.decisionImagePixels.other = { release() { releases++; } };
  images.previewVisualShot('t', { ...shot, previewUrl: 'preview' });
  assert.equal(images.enlargedImageOpen, true);
  scope = 'second'; images.releaseDecisionImages();
  assert.equal(releases, 1);
  assert.equal(images.enlargedImageOpen, false);
  images.ensureVisualShotLoaded('t', shot);
  pending[0]({ status: 404, permanent: true });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(images.visualShotFailed('t', shot), false);
  pending[1]({ status: 404, permanent: true });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(images.visualShotFailed('t', shot), true);
});
