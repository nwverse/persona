import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const HARMONY_ROOT = path.resolve(__dirname, '..');
const ETS_ROOT = path.join(HARMONY_ROOT, 'entry', 'src', 'main', 'ets');
const RES_ROOT = path.join(HARMONY_ROOT, 'entry', 'src', 'main', 'resources');

const readEts = (rel) => readFileSync(path.join(ETS_ROOT, rel), 'utf8');
const readJson = (rel) => JSON.parse(readFileSync(path.join(RES_ROOT, rel), 'utf8'));

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') {
      return { url: 'w17-stub:transport', shortCircuit: true };
    }
    if (specifier === '../platform/NativeCalendarEvents') {
      return { url: 'w17-stub:calendar', shortCircuit: true };
    }
    if (specifier === '../platform/NativeLiveView') {
      return { url: 'w17-stub:liveview', shortCircuit: true };
    }
    if (specifier === './ClientModel') {
      return { url: 'w17-stub:client', shortCircuit: true };
    }
    if (specifier === './HubRepository') {
      return { url: 'w17-stub:hubrepo', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w17-stub:kit', shortCircuit: true };
    }
    if ((specifier.startsWith('./') || specifier.startsWith('../')) && context.parentURL?.includes('/entry/src/main/ets/')) {
      if (!/\.[a-z0-9]+$/i.test(specifier)) {
        for (const ext of ['.ts', '.ets']) {
          const candidate = new URL(specifier + ext, context.parentURL);
          if (existsSync(candidate)) {
            return { url: candidate.href, shortCircuit: true };
          }
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w17-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false) {
              super(code || 'request_failed');
              this.status = status;
              this.code = code || 'request_failed';
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
            }
          }
        `
      };
    }
    if (url === 'w17-stub:calendar') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const NativeCalendarEvents = {
            hasReadPermission: () => true,
            readEventsChecked: async () => ({ events: [], ok: true }),
            readEvents: async () => []
          };
        `
      };
    }
    if (url === 'w17-stub:liveview') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const nativeLiveView = {
            reserveMeetingRevision: () => 1,
            syncMeetingsFromSchedule: async () => {}
          };
        `
      };
    }
    if (url === 'w17-stub:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'w17-stub:hubrepo') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export class HubRepository {} export function segment(v) { return encodeURIComponent(String(v || "")); }'
      };
    }
    if (url === 'w17-stub:kit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const util = {}; export const common = {}; export const relationalStore = {}; export const preferences = {};'
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(cleaned, { mode: 'transform' })
      };
    }
    return next(url, context);
  }
});

const { HttpFailure } = await import('w17-stub:transport');
const { OverviewModel } = await import('../entry/src/main/ets/models/OverviewModel.ets');
const { TodoWorkspace } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { contrastRatioHex, meetsWcagAA } = await import('../entry/src/main/ets/core/VisualMorphMatrix.ts');

test('Wave 17 P1-01/02/08: OverviewPage drops to single-column at 1.4x+ and allows 2-line ellipsis on KPI titles & status subtitles', () => {
  const src = readEts('components/OverviewPage.ets');

  assert.match(src, /if \(this\.env\.fontScale >= 1\.4 \|\| \(this\.paneWidth > 0 && this\.paneWidth < 360\)\)/);
  assert.doesNotMatch(src, /this\.env\.fontScale >= 2\.0/);

  for (const key of ['overview_tile_computers', 'overview_tile_tokens', 'overview_tile_knowledge', 'overview_tile_calendar']) {
    const pattern = new RegExp(
      `Text\\(tr\\('${key}'\\)\\)[\\s\\S]{0,420}\\.maxLines\\(2\\)[\\s\\S]{0,120}\\.textOverflow\\(\\{\\s*overflow:\\s*TextOverflow\\.Ellipsis\\s*\\}\\)`
    );
    assert.match(src, pattern, `${key} tile title must allow 2 lines with ellipsis`);
  }

  for (const needle of [
    'this\\.fleetStatusText\\(\\)',
    "tr\\('overview_kb_unavailable'\\)",
    "tr\\('resources_tab_usage'\\)",
    "tr\\('overview_calendar_clear'\\)"
  ]) {
    const pattern = new RegExp(
      `Text\\([^\\n]*${needle}[^\\n]*\\)[\\s\\S]{0,420}\\.maxLines\\(2\\)[\\s\\S]{0,120}\\.textOverflow\\(\\{\\s*overflow:\\s*TextOverflow\\.Ellipsis\\s*\\}\\)`
    );
    assert.match(src, pattern, `${needle} subtitle must allow 2 lines with ellipsis`);
  }
});

test('Wave 17 P1-06/P1-1/P1-10: Overview footer is time-of-day neutral across all 4 locales, high-contrast Colors.secondary, and KPI dashes are unified', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  for (const loc of locales) {
    const doc = readJson(`${loc}/element/overview_resources.json`);
    const entry = doc.string.find((s) => s.name === 'overview_readonly_note');
    assert.ok(entry && entry.value.trim().length > 0, `missing overview_readonly_note in ${loc}`);
    assert.doesNotMatch(entry.value, /morning|晨间|朝/i, `${loc} overview_readonly_note must not hardcode morning: ${entry.value}`);
  }

  const overviewSrc = readEts('components/OverviewPage.ets');
  const footerIdx = overviewSrc.indexOf("Text(tr('overview_readonly_note'))");
  assert.ok(footerIdx > 0);
  const footerBlock = overviewSrc.slice(footerIdx, footerIdx + 280);
  assert.match(footerBlock, /\.fontColor\(Colors\.secondary\)/);
  assert.doesNotMatch(footerBlock, /Colors\.tertiary/);

  const kbTile = overviewSrc.slice(overviewSrc.indexOf('@Builder knowledgeTile()'), overviewSrc.indexOf('@Builder calendarTile()'));
  assert.match(kbTile, /Text\('—'\)[\s\S]{0,300}\.fontColor\(Colors\.ink\)/);
  assert.doesNotMatch(kbTile, /Text\('—'\)[\s\S]{0,300}Colors\.tertiary/);

  const resSrc = readEts('components/ResourcesPage.ets');
  const quotaTile = resSrc.slice(resSrc.indexOf('@Builder summaryTileQuota()'), resSrc.indexOf('@Builder sectionSegmentBar()'));
  assert.match(quotaTile, /Text\('—'\)[\s\S]{0,300}\.fontColor\(Colors\.ink\)/);
  assert.doesNotMatch(quotaTile, /Text\('—'\)[\s\S]{0,300}Colors\.tertiary/);
});

test('Wave 17 P1-04/05/07: Todos & Inbox gate empty states on !error, Todos maps 503 assistant_offline, and Overview surfaces offline/unavailable state honestly', async () => {
  // 1. Behavioral: TodoWorkspace maps 503 assistant_offline -> 'assistant_offline'
  assert.equal(TodoWorkspace.errorCodeOf(new HttpFailure(503, 'assistant_offline')), 'assistant_offline');
  assert.equal(TodoWorkspace.errorCodeOf(new HttpFailure(500, 'internal_error')), 'failed');
  assert.equal(TodoWorkspace.errorCodeOf(new HttpFailure(403, 'forbidden')), 'permission_denied');
  assert.equal(TodoWorkspace.errorCodeOf(new HttpFailure(404, 'not_found')), 'todo_gone');
  assert.equal(TodoWorkspace.errorCodeOf(new HttpFailure(409, 'conflict')), 'request_updated');
  assert.equal(TodoWorkspace.errorCodeOf(new Error('offline')), 'offline');

  // 2. All 4 locales define localized 'assistant_offline'
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const doc = readJson(`${loc}/element/string.json`);
    const entry = doc.string.find((s) => s.name === 'assistant_offline');
    assert.ok(entry && entry.value.trim().length > 0, `missing assistant_offline in ${loc}/element/string.json`);
  }

  // 3. TodoWorkspacePage & InboxWorkspacePage gate optimistic empty states behind !this.workspace.error
  const todoPage = readEts('components/TodoWorkspacePage.ets');
  const todoEmptyBlock = todoPage.slice(todoPage.indexOf('if (!this.sectionBindings.length && !this.workspace.loading)'), todoPage.indexOf('.cachedCount(this.model.listCachedCount'));
  assert.match(todoEmptyBlock, /title:\s*this\.workspace\.error\s*\?\s*tr\(this\.workspace\.error\)/);
  assert.match(todoEmptyBlock, /message:\s*this\.workspace\.error\s*\?\s*''/);
  assert.match(todoEmptyBlock, /identity:\s*this\.workspace\.error\s*\?\s*'todos\.error_state'\s*:\s*'todos\.empty'/);
  assert.match(todoPage, /if \(this\.workspace\.error && \(this\.sectionBindings\.length > 0 \|\| this\.workspace\.loading\)\)/);
  assert.match(todoPage, /\.placeholderColor\(Colors\.secondary\)/);

  const inboxPage = readEts('components/InboxWorkspacePage.ets');
  const inboxEmptyBlock = inboxPage.slice(inboxPage.indexOf('if (!this.itemRowBindings.length && !this.workspace.loading)'), inboxPage.indexOf('.cachedCount(5).lanes(this.inboxColumns()'));
  assert.match(inboxEmptyBlock, /title:\s*this\.workspace\.error\s*\?\s*tr\(this\.workspace\.error\)/);
  assert.match(inboxEmptyBlock, /message:\s*this\.workspace\.error\s*\?\s*''/);
  assert.match(inboxEmptyBlock, /identity:\s*this\.workspace\.error\s*\?\s*'inbox\.error_state'\s*:\s*'inbox\.empty'/);
  assert.match(inboxPage, /if \(this\.workspace\.error && \(this\.itemRowBindings\.length > 0 \|\| this\.workspace\.loading\)\)/);

  // 4. Behavioral: OverviewModel tracks disconnected & 503 assistant_offline state cleanly
  const makeMockClient = ({ connected, demo = false, call }) => {
    const client = {
      connected,
      demo,
      profile: { id: 'hub-1', manager: 'main' },
      rosterDefaultId: 'main',
      managers: [],
      features: [],
      todos: [],
      machines: [],
      directoryMachines: [],
      directoryReady: false,
      pendingDecisions: [],
      scope: () => 'hub-1/main',
      connectionGeneration: () => 1,
      owns: () => true,
      isDetached: () => false,
      directoryOwners: () => [client],
      repo: () => ({ call })
    };
    return client;
  };

  const model = new OverviewModel();
  await model.refresh(makeMockClient({ connected: false, call: async () => ({}) }), true);
  assert.equal(model.error, 'offline');

  await model.refresh(makeMockClient({
    connected: true,
    call: async () => { throw new HttpFailure(503, 'assistant_offline'); }
  }), true);
  assert.equal(model.error, 'assistant_offline');

  await model.refresh(makeMockClient({
    connected: true,
    call: async (p) => {
      if (p.startsWith('/api/v1/tasks')) return { tasks: [], counts: { open: 0 } };
      if (p.startsWith('/api/v1/metrics')) return { machines: [] };
      return {};
    }
  }), true);
  assert.equal(model.error, '');

  await model.refresh(makeMockClient({ connected: false, demo: true, call: async () => ({}) }), true);
  assert.equal(model.error, '');

  model.error = 'assistant_offline';
  model.reset();
  assert.equal(model.error, '');

  // 5. OverviewPage surfaces neutral offline banner without unplaced buttons and avoids false clear-day reassurance
  const overviewSrc = readEts('components/OverviewPage.ets');
  assert.match(overviewSrc, /private isOverviewUnavailable\(\):\s*boolean/);
  assert.match(overviewSrc, /\.id\('overview\.offline\.banner'\)/);
  assert.match(overviewSrc, /this\.isOverviewUnavailable\(\) \? tr\('overview_kb_unavailable'\) : tr\('overview_calendar_clear'\)/);
  assert.match(overviewSrc, /this\.isOverviewUnavailable\(\) \? this\.overviewStatusErrorText\(\) : tr\('overview_needs_you_empty'\)/);
  assert.match(overviewSrc, /this\.isOverviewUnavailable\(\) \? this\.overviewStatusErrorText\(\) : tr\('overview_today_empty'\)/);
});

test('Wave 17 P1-03/P1-6/P1-7: Inbox 1.45x filter never erases All under fade mask and search placeholders stay concise', () => {
  const inboxPage = readEts('components/InboxWorkspacePage.ets');
  const choiceBlock = inboxPage.slice(inboxPage.indexOf('private choiceEdgeMetrics()'), inboxPage.indexOf('private chipTouchRegion()'));
  assert.match(choiceBlock, /if \(this\.choices\.length <= 2 \|\| this\.choiceContentW <= this\.choiceViewportW \+ 4\)/);
  assert.match(choiceBlock, /computeHorizontalEdgeFade\(this\.choiceScrollX, this\.choiceContentW, this\.choiceViewportW, 14\)/);
  assert.match(choiceBlock, /\.constraintSize\(\{minWidth:44\}\)/);
  assert.match(choiceBlock, /\.padding\(\{left:4,right:4\}\)/);
  assert.match(inboxPage, /EdgeFadeScroller\(\{\s*fadeColor:\s*Colors\.grouped,\s*fadeEdgeVp:\s*20,\s*identity:\s*'inbox\.sources'\s*\}\)/);

  const kbPage = readEts('components/KnowledgeWorkspacePage.ets');
  assert.match(kbPage, /placeholder:tr\(meetings \? 'phone_record_search' : 'knowledge_search'\)/);
  assert.match(kbPage, /EdgeFadeScroller\(\{\s*fadeColor:\s*Colors\.grouped,\s*fadeEdgeVp:\s*32,\s*identity:\s*'knowledge\.kinds'\s*\}\)/);
  assert.match(kbPage, /\.padding\(\{\s*right:\s*24\s*\}\)/);

  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const doc = readJson(`${loc}/element/string.json`);
    const inboxSearch = doc.string.find((s) => s.name === 'phone_inbox_search');
    assert.ok(inboxSearch && inboxSearch.value.length <= 16, `${loc} phone_inbox_search should be concise: ${inboxSearch?.value}`);
  }
});

test('Wave 17 P1-3/P1-9/P2-2: Settings Dark OLED & Light contrast tokens, distinct Memory/Knowledge icons, and legible chevrons', () => {
  const lightColors = new Map(readJson('base/element/color.json').color.map((c) => [c.name, c.value]));
  const darkColors = new Map(readJson('dark/element/color.json').color.map((c) => [c.name, c.value]));

  // Dark OLED Settings modal hierarchy: #000000 backdrop -> #1C1C1E cards -> #2C2C2E search control
  assert.equal(darkColors.get('persona_sheet_background'), '#000000');
  assert.equal(darkColors.get('persona_sheet_transparent'), '#00000000');
  assert.equal(darkColors.get('persona_sheet_card'), '#1C1C1E');
  assert.equal(darkColors.get('persona_sheet_control'), '#2C2C2E');
  assert.ok(meetsWcagAA(darkColors.get('persona_ink'), darkColors.get('persona_sheet_card'), false));
  assert.ok(meetsWcagAA(darkColors.get('persona_secondary'), darkColors.get('persona_sheet_card'), false));
  assert.ok(meetsWcagAA(darkColors.get('persona_ink'), darkColors.get('persona_sheet_control'), false));
  assert.ok(meetsWcagAA(darkColors.get('persona_secondary'), darkColors.get('persona_sheet_control'), false));

  // Light Settings search fill has visible separation against sheet backdrop (no longer #F3F3F8 on #F2F2F7 = 1.01:1)
  assert.notEqual(lightColors.get('persona_sheet_control'), '#F3F3F8');
  assert.ok(
    contrastRatioHex(lightColors.get('persona_sheet_control'), lightColors.get('persona_sheet_background')) > 1.1,
    'Light persona_sheet_control must separate visibly from persona_sheet_background'
  );
  assert.ok(meetsWcagAA(lightColors.get('persona_ink'), lightColors.get('persona_sheet_control'), false));
  assert.ok(meetsWcagAA(lightColors.get('persona_secondary'), lightColors.get('persona_sheet_control'), false));

  // Distinct Memory vs Knowledge icons in SettingsV2View and SettingsDirectory
  const settingsV2 = readEts('components/SettingsV2View.ets');
  const catIconBlock = settingsV2.slice(settingsV2.indexOf('function categoryIcon('), settingsV2.indexOf('function categoryTint('));
  assert.match(catIconBlock, /case 'memory': return \$r\('sys\.symbol\.lightbulb'\);/);
  assert.match(catIconBlock, /case 'knowledge': return \$r\('sys\.symbol\.book'\);/);

  const entryIconBlock = settingsV2.slice(settingsV2.indexOf('function entryIcon('), settingsV2.indexOf('function entryTint('));
  assert.match(entryIconBlock, /case 'phone_knowledge_selection':\s*return \$r\('sys\.symbol\.book'\);/);
  assert.match(entryIconBlock, /case 'memory':\s*return \$r\('sys\.symbol\.lightbulb'\);/);

  const settingsDir = readEts('components/SettingsDirectory.ets');
  const dirIconBlock = settingsDir.slice(settingsDir.indexOf('function settingIcon('), settingsDir.indexOf('function settingTint('));
  assert.match(dirIconBlock, /case 'phone_knowledge_selection': return \$r\('sys\.symbol\.book'\);/);
  assert.match(dirIconBlock, /case 'memory': return \$r\('sys\.symbol\.lightbulb'\);/);

  // Legible scaled chevrons (no ultra-dim Colors.tertiary) and visible Settings search container border
  const checklistSrc = readEts('components/OnboardingChecklist.ets');
  const checklistRow = checklistSrc.slice(checklistSrc.indexOf('export struct ChecklistSettingsRow'));
  assert.doesNotMatch(checklistRow, /Colors\.tertiary/);
  assert.match(checklistRow, /PhoneStyle\.scaledMetric\(14, 17, this\.env\.fontScale\)/);

  assert.match(settingsV2, /SymbolGlyph\(\$r\('sys\.symbol\.chevron_right'\)\)[\s\S]{0,120}PhoneStyle\.scaledMetric\(14, 17, this\.env\.fontScale\)/);
  assert.match(settingsV2, /\.backgroundColor\(this\.elevated \? Colors\.sheetControl : Colors\.control\)\s*\.border\(\{/);

  const phoneStyle = readEts('design/PhoneStyle.ets');
  const settingsRow = phoneStyle.slice(phoneStyle.indexOf('export struct PhoneSettingsRow'));
  assert.doesNotMatch(settingsRow, /Colors\.tertiary/);
  assert.match(settingsRow, /PhoneStyle\.scaledMetric\(14, 17, this\.env\.fontScale\)/);
});

test('Wave 17 P1-4: Refresh icon retains native sys.symbol.arrow_clockwise contract', () => {
  const iconActions = readEts('design/IconActions.ets');
  const symbols = readEts('design/Symbols.ets');
  assert.match(iconActions, /"refresh"[^\n]*\$r\('sys\.symbol\.arrow_clockwise'\)/);
  assert.match(symbols, /static readonly refresh: Resource = \$r\('sys\.symbol\.arrow_clockwise'\);/);
});
