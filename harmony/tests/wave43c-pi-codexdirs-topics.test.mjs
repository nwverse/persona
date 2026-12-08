import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const TESTS_DIR = dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = join(TESTS_DIR, '../..');
const HARMONY_ROOT = join(TESTS_DIR, '..');
const ETS_ROOT = join(HARMONY_ROOT, 'entry/src/main/ets');
const RES_ROOT = join(HARMONY_ROOT, 'entry/src/main/resources');

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const composerIdentityMod = await import('../entry/src/main/ets/core/ComposerIdentity.ts');
const blockedCodexDirsMod = await import('../entry/src/main/ets/core/BlockedCodexDirs.ts');
const startDefaultsMod = await import('../entry/src/main/ets/core/StartDefaults.ts');
const topicsMod = await import('../entry/src/main/ets/core/ConversationTopics.ts');

function readEts(relPath) {
  return readFileSync(join(ETS_ROOT, relPath), 'utf8');
}

function readJson(absPath) {
  return JSON.parse(readFileSync(absPath, 'utf8'));
}

function readResJson(locale, file) {
  return readJson(join(RES_ROOT, locale, 'element', file));
}

// ============================================================================
// 1. Pi Live Model Catalog, Thinking Effort Switching & 42B1 Picker Polish
// ============================================================================

test('ComposerIdentity parses Pi sessions, efforts, models capability, and default permission mode rule', () => {
  const piSession = {
    agent: 'pi',
    agent_label: 'Pi',
    launcher: 'pi',
    model: 'openai/gpt-5',
    effort: 'medium',
    efforts: ['low', 'medium', 'high', 'xhigh', 'low'],
    permission_mode: 'default',
    status: 'idle',
    capabilities: { models: true, modes: true }
  };

  assert.equal(composerIdentityMod.isPiSessionRow(piSession), true);
  assert.deepEqual(composerIdentityMod.parseSessionEfforts(piSession), ['low', 'medium', 'high', 'xhigh']);
  assert.equal(composerIdentityMod.sessionHasModelsCapability(piSession), true);
  assert.equal(composerIdentityMod.isPiEffortSwitchingAllowed(piSession), true);
  assert.deepEqual(composerIdentityMod.piAllowedPermissionModes(false), ['default']);
  assert.deepEqual(composerIdentityMod.piAllowedPermissionModes(true), ['default', 'bypassPermissions']);

  const identity = composerIdentityMod.sessionComposerIdentity(piSession);
  assert.deepEqual(
    { ...identity },
    { agent: 'Pi', model: 'openai/gpt-5', brand: 'pi', effort: 'medium', speed: '' }
  );

  // Non-default permission mode on terminal Pi disallows RPC model/effort switching
  assert.equal(composerIdentityMod.isPiEffortSwitchingAllowed({ ...piSession, permission_mode: 'plan' }), false);
  assert.equal(composerIdentityMod.isPiEffortSwitchingAllowed({ ...piSession, permission_mode: 'bypassPermissions' }), false);
  // Assistant Pi allows bypassPermissions
  assert.equal(
    composerIdentityMod.isPiEffortSwitchingAllowed({ ...piSession, assistant: true, permission_mode: 'bypassPermissions' }),
    true
  );
  // Offline Pi blocks effort switching
  assert.equal(composerIdentityMod.isPiEffortSwitchingAllowed({ ...piSession, status: 'offline' }), false);
});

test('SessionComposerModes deduplicates ComposerIdentity helpers and handles Pi catalog, efforts, modes, and errors', () => {
  const composerModes = readEts('models/SessionComposerModes.ets');
  assert.ok(composerModes.includes('sessionDisplayModel as resolvePreTranscriptDisplayModel'));
  assert.ok(composerModes.includes('shouldSkipPreTranscriptModelPick as shouldSkipPreTranscriptPick'));
  assert.equal(composerModes.includes('function resolvePreTranscriptDisplayModel'), false);
  assert.equal(composerModes.includes('function shouldSkipPreTranscriptPick'), false);

  assert.ok(composerModes.includes('isPiSessionRow('));
  assert.ok(composerModes.includes('isPiEffortSwitchingAllowed('));
  assert.ok(composerModes.includes('piAllowedPermissionModes('));
  assert.ok(composerModes.includes('catalogEntryMatchesModel('));
  assert.ok(composerModes.includes('mapSessionModeSwitchError('));
  assert.ok(composerModes.includes("'pi_mode_busy'"));
  assert.ok(composerModes.includes("'pi_session_not_running'"));
  assert.ok(composerModes.includes("'pi_mode_unsupported'"));
  assert.ok(composerModes.includes("'pi_mode_invalid'"));
});

test('AssistantModelSheet adds enabled gate on fallback and supports Pi effort switching chips', () => {
  const switchModel = readEts('models/AssistantModelSwitch.ets');
  const modelSheet = readEts('components/AssistantModelSheet.ets');

  assert.ok(switchModel.includes('activeEffortsForSheet()'));
  assert.ok(switchModel.includes('canSwitchEffortOnRow('));
  assert.ok(switchModel.includes('chooseEffort('));
  assert.ok(switchModel.includes('mapAssistantSwitchError('));

  // Verify fallback button has .enabled(...this.activeLauncherEligible()) near assistant.model.fallback
  const fbIdx = modelSheet.indexOf(".id('assistant.model.fallback')");
  assert.ok(fbIdx > 0);
  const fbSlice = modelSheet.slice(Math.max(0, fbIdx - 600), fbIdx);
  assert.ok(fbSlice.includes('.enabled(!this.controller.saving && this.activeLauncherEligible())'));

  // Effort chips and Pi default permission mode note
  assert.ok(modelSheet.includes("'assistant.model.effort.' + level"));
  assert.ok(modelSheet.includes("tr('pi_effort_default_mode_required')"));
  assert.ok(modelSheet.includes("id('assistant.model.effort.pi_mode_hint')"));
});

// ============================================================================
// 2. Per-Machine agents.blocked_codex_dirs (#25688, #25789) & 5.8 Time Rule
// ============================================================================

test('BlockedCodexDirs validates patterns, rejects catch-alls including ~/**, and matches multi-level ** globs', () => {
  // Valid patterns
  for (const ok of [
    '~/multica_workspaces_*/**/codex-home/',
    '/opt/codex/*',
    '*workspaces*',
    '~/x/*',
    '~/a/**/b/codex-home'
  ]) {
    const cleaned = blockedCodexDirsMod.cleanCodexDirPattern(ok);
    assert.equal(cleaned.ok, true, `expected valid pattern: ${ok}`);
    assert.equal(blockedCodexDirsMod.validCodexDirPattern(cleaned.pattern), true);
  }

  // Catch-alls & invalid patterns MUST fail
  for (const bad of ['', '   ', 'relative/dir', '*', '**', '/*', '/**', '~', '~/', '~/**', '~/*/**', '~/..', '~/[unclosed', '~/trailing\\']) {
    const cleaned = blockedCodexDirsMod.cleanCodexDirPattern(bad);
    assert.equal(cleaned.ok, false, `expected rejected pattern: ${bad}`);
  }

  // Multi-level ** matching parity with Go dirGlobMatch
  assert.equal(blockedCodexDirsMod.dirGlobMatch('/home/alice/multica_workspaces_*/**/codex-home', '/home/alice/multica_workspaces_1/team/sub/codex-home'), true);
  assert.equal(blockedCodexDirsMod.dirGlobMatch('/home/alice/multica_workspaces_*/**/codex-home', '/home/alice/multica_workspaces_1/codex-home'), true);
  assert.equal(blockedCodexDirsMod.dirGlobMatch('/home/alice/multica_workspaces_*/**/codex-home', '/home/alice/other/codex-home'), false);

  // Parent folder & basename matching via codexDirBlockedBy
  assert.equal(
    blockedCodexDirsMod.codexDirBlockedBy('~/multica_workspaces_demo/org/proj/codex-home/sessions', '/home/alice', ['~/multica_workspaces_*/**/codex-home']),
    '~/multica_workspaces_*/**/codex-home'
  );
  assert.equal(
    blockedCodexDirsMod.codexDirBlockedBy('/tmp/my_workspaces_test/.codex', '/home/alice', ['*workspaces*']),
    '*workspaces*'
  );
});

test('BlockedCodexDirs protects ~/.codex default home and handles block/unblock glob stripping', () => {
  assert.equal(blockedCodexDirsMod.isDefaultCodexDir('~/.codex', '/home/alice'), true);
  assert.equal(blockedCodexDirsMod.isDefaultCodexDir('/home/alice/.codex', '/home/alice'), true);
  assert.equal(blockedCodexDirsMod.isDefaultCodexDir('~/legacy-codex', '/home/alice', '~/legacy-codex'), true);
  assert.equal(blockedCodexDirsMod.isDefaultCodexDir('~/custom-codex', '/home/alice'), false);

  // Attempting to block default ~/.codex is rejected with default_protected
  const defCheck = blockedCodexDirsMod.validateCodexDirPatternInput('~/.codex', [], '/home/alice');
  assert.equal(defCheck.valid, false);
  assert.equal(defCheck.reason, 'default_protected');

  const toggleDef = blockedCodexDirsMod.toggleCodexDirBlocked([], '~/.codex', '/home/alice', true);
  assert.equal(toggleDef.rejectedReason, 'default_protected');
  assert.deepEqual(toggleDef.nextBlocked, []);

  // Even if server payload somehow sets blocked=true on default row, parser keeps default protected
  const parsed = blockedCodexDirsMod.parseBlockedCodexDirsState('m1', {
    home: '/home/alice',
    live: true,
    blocked: ['~/workspaces_*/**/codex-home'],
    dirs: [
      { path: '~/.codex', default: true, blocked: true, source: 'default', running: 2, sessions: 10 },
      { path: '~/workspaces_1/a/codex-home', source: 'found', running: 1, sessions: 3 },
      { path: '~/isolated-codex', source: 'config', running: 0, sessions: 0 }
    ]
  });
  assert.equal(parsed.dirs[0].isDefault, true);
  assert.equal(parsed.dirs[0].blocked, false);
  assert.equal(parsed.dirs[0].blockedBy, '');
  assert.equal(parsed.dirs[1].blocked, true);
  assert.equal(parsed.dirs[1].blockedBy, '~/workspaces_*/**/codex-home');
  assert.equal(parsed.dirs[2].blocked, false);

  // Unblocking ~/workspaces_1/a/codex-home removes the matching glob rule and reports it
  const unblock = blockedCodexDirsMod.toggleCodexDirBlocked(parsed.blocked, parsed.dirs[1].path, parsed.home, false);
  assert.deepEqual(unblock.nextBlocked, []);
  assert.deepEqual(unblock.removedPatterns, ['~/workspaces_*/**/codex-home']);

  assert.equal(blockedCodexDirsMod.codexDirsGetPath('m/1'), '/api/v1/machines/m%2F1/codex-dirs');
  assert.equal(blockedCodexDirsMod.codexDirsBlockedPutPath('m/1'), '/api/v1/machines/m%2F1/codex-dirs/blocked');
  assert.deepEqual(blockedCodexDirsMod.buildBlockedCodexDirsPayload([' ~/a/ ', '', '~/**', '~/a']), { blocked: ['~/a'] });
});

test('MachineDirectory migrates from relativeActivityDate to phoneWhenText (5.8) and wires BlockedCodexDirsSheet cleanly', () => {
  const machineDir = readEts('components/MachineDirectory.ets');
  const adminPage = readEts('components/AdminWorkspacePage.ets');
  const devicePages = readEts('components/PhoneSettingsDevicePages.ets');
  const codexSheet = readEts('components/BlockedCodexDirsSheet.ets');

  // Design System 5.8 Time Rule in MachineDirectory.ets
  assert.equal(machineDir.includes('relativeActivityDate'), false);
  assert.ok(machineDir.includes("import { phoneWhenText } from '../core/PhoneDate';"));
  assert.ok(machineDir.includes('phoneWhenText(stamp, this.chartEnd * 1000, locale)'));

  // BlockedCodexDirsSheet wiring + separate bindSheet sibling rule
  assert.ok(machineDir.includes("import { BlockedCodexDirsSheet } from './BlockedCodexDirsSheet';"));
  assert.ok(machineDir.includes("id('machines.codex_dirs')"));
  assert.ok(machineDir.includes('.bindSheet($$this.codexDirsSheetOpen'));
  assert.ok(adminPage.includes("import { BlockedCodexDirsSheet } from './BlockedCodexDirsSheet';"));
  assert.ok(adminPage.includes("id('admin.engine.codex_dirs')"));
  assert.ok(adminPage.includes('.bindSheet($$this.codexDirsSheetOpen'));
  assert.ok(devicePages.includes("import { BlockedCodexDirsSheet } from './BlockedCodexDirsSheet';"));
  assert.ok(devicePages.includes('settings.hub.codex_dirs'));
  assert.ok(devicePages.includes('.bindSheet($$this.codexDirsSheetOpen'));
  assert.ok(codexSheet.includes('BlockedCodexDirsSheet'));
  assert.ok(codexSheet.includes('entry.isDefault'));
});

// ============================================================================
// 3. start_defaults Per-Direction / Per-Project Matching (#25667)
// ============================================================================

test('StartDefaults resolves direction+project, direction, project, and global fallback with validMatcherID bounds', () => {
  assert.equal(startDefaultsMod.validMatcherID('dir-alpha_1.2:prod'), true);
  assert.equal(startDefaultsMod.validMatcherID('proj_日本語'), true);
  assert.equal(startDefaultsMod.validMatcherID(''), false);
  assert.equal(startDefaultsMod.validMatcherID('dir with spaces'), false);
  assert.equal(startDefaultsMod.validMatcherID('dir/slash'), false);
  assert.equal(startDefaultsMod.validMatcherID('a'.repeat(129)), false);
  assert.equal(startDefaultsMod.validateMatcherIDs(['d1', 'd1']), 'duplicate_matcher_id');
  assert.equal(startDefaultsMod.validateMatcherIDs(Array.from({ length: 17 }, (_, i) => `d${i}`)), 'too_many_entries');

  const rawPolicy = {
    rules: [
      {
        applies_when: { role: 'worker' },
        then: {
          machine_id: 'm-global',
          launcher: 'claude',
          model: 'claude-sonnet-4-6',
          workspace: '~/global-work',
          candidates: [{ name: 'std', launcher: 'claude', model: 'claude-sonnet-4-6', priority: 1, weight: 1 }]
        }
      },
      {
        when: { projects: ['kb-alpha'] },
        then: {
          machine_id: 'm-proj',
          launcher: 'codex',
          model: 'gpt-5',
          workspace: '~/proj-alpha',
          candidates: [{ name: 'fast', launcher: 'codex', model: 'gpt-5', priority: 5, weight: 1 }]
        }
      },
      {
        applies_when: { directions: ['dir-ops'] },
        then: {
          machine_id: 'm-dir',
          launcher: 'pi',
          model: 'openai/gpt-5',
          workspace: '~/ops',
          candidates: [
            { name: 'low-p', launcher: 'claude', model: 'claude-haiku', priority: 1, weight: 10 },
            { name: 'high-p', launcher: 'pi', model: 'openai/gpt-5', effort: 'high', priority: 10, weight: 2 }
          ]
        }
      },
      {
        applies_when: { directions: ['dir-ops'], projects: ['kb-alpha'] },
        then: {
          machine_id: 'm-exact',
          launcher: 'codex',
          model: 'o3',
          workspace: '~/ops-alpha'
        }
      }
    ]
  };

  const policy = startDefaultsMod.parseStartDefaultsPolicy(rawPolicy);
  assert.equal(policy.rules.length, 4);

  // Direction + project beats direction-only, project-only, and global
  const exact = startDefaultsMod.resolveStartDefaults(policy, {
    supervisor: 'leader',
    role: 'worker',
    readonly: false,
    direction: 'dir-ops',
    project: 'kb-alpha'
  });
  assert.equal(exact.scope, 'direction_project');
  assert.equal(exact.machineId, 'm-exact');
  assert.equal(exact.model, 'o3');
  assert.equal(exact.workspace, '~/ops-alpha');

  // Direction-only wins over project-less global and uses highest priority candidate
  const byDir = startDefaultsMod.resolveStartDefaults(policy, {
    supervisor: 'leader',
    role: 'worker',
    readonly: false,
    direction: 'dir-ops',
    project: 'kb-other'
  });
  assert.equal(byDir.scope, 'direction');
  assert.equal(byDir.candidate?.name, 'high-p');
  assert.equal(byDir.model, 'openai/gpt-5');
  assert.equal(byDir.effort, 'high');

  // Project-only via legacy `when` matches
  const byProj = startDefaultsMod.resolveStartDefaults(policy, {
    supervisor: 'main',
    role: 'worker',
    readonly: false,
    direction: '',
    project: 'kb-alpha'
  });
  assert.equal(byProj.scope, 'project');
  assert.equal(byProj.model, 'gpt-5');

  // Unmatched direction/project falls back to global rule
  const fallback = startDefaultsMod.resolveStartDefaults(policy, {
    supervisor: 'main',
    role: 'worker',
    readonly: false,
    direction: 'dir-none',
    project: 'proj-none'
  });
  assert.equal(fallback.scope, 'global');
  assert.equal(fallback.machineId, 'm-global');
  assert.equal(fallback.model, 'claude-sonnet-4-6');

  // Preview request payload includes validated direction/project
  assert.deepEqual(
    startDefaultsMod.buildStartDefaultsPreviewBody({ role: 'worker', direction: 'dir-ops', project: 'kb-alpha' }),
    { task: { role: 'worker', direction: 'dir-ops', project: 'kb-alpha' } }
  );
  assert.equal(startDefaultsMod.startDefaultValueForPickerKind(exact, 'model'), 'o3');
  assert.equal(startDefaultsMod.startDefaultValueForPickerKind(exact, 'workspace'), '~/ops-alpha');
});

test('AgentStartPicker and AgentListPage integrate StartDefaults', () => {
  const picker = readEts('components/AgentStartPicker.ets');
  const agentList = readEts('components/AgentListPage.ets');
  assert.ok(picker.includes('resolveStartDefaults('));
  assert.ok(picker.includes('start_defaults_banner'));
  assert.ok(picker.includes('isMatchedDefaultOption('));
  assert.ok(agentList.includes('START_DEFAULTS_ENDPOINT'));
  assert.ok(agentList.includes('parseStartDefaultsPolicy('));
  assert.ok(agentList.includes('agents.start_defaults.summary'));
});

// ============================================================================
// 4. Conversation Topics Resolution Note (#21132) & 5.8 Time Rule
// ============================================================================

test('ConversationTopics enforces required 240-char resolution note and 5.8 timestamps', () => {
  assert.equal(topicsMod.validTopicResolutionNote(''), false);
  assert.equal(topicsMod.validTopicResolutionNote('   \n '), false);
  assert.equal(topicsMod.validTopicResolutionNote('Merged PR #21132'), true);
  assert.equal(topicsMod.validTopicResolutionNote('x'.repeat(240)), true);
  assert.equal(topicsMod.validTopicResolutionNote('x'.repeat(241)), false);
  assert.equal(topicsMod.normalizeTopicResolutionNote('  ' + 'a'.repeat(260)).length, 240);

  const openWithNote = {
    id: 't1',
    title: 'Topic A',
    status: 'needs_action',
    resolution: 'Fixed upstream',
    sourceItemId: '',
    sourceState: 'unknown',
    targetConversationId: '',
    todoId: '',
    todoState: 'unknown',
    todo: null,
    updatedAt: '2026-12-08T09:00:00Z'
  };
  const openBare = { ...openWithNote, id: 't2', resolution: '   ' };
  const alreadyResolved = { ...openWithNote, id: 't3', status: 'resolved' };

  assert.equal(topicsMod.canResolveTopicDirectly(openWithNote), true);
  assert.equal(topicsMod.canResolveTopicDirectly(openBare), false);
  assert.equal(topicsMod.canResolveTopicDirectly(alreadyResolved), false);

  // 5.8 Time Rule: zero dates omitted, valid dates formatted
  const nowMs = Date.parse('2026-12-08T09:05:00Z');
  assert.equal(topicsMod.formatTopicUpdatedWhen('0001-01-01T00:00:00Z', 'en', nowMs, 'UTC'), '');
  assert.equal(topicsMod.formatTopicUpdatedWhen('1970-01-01T00:00:00Z', 'en', nowMs, 'UTC'), '');
  assert.equal(topicsMod.formatTopicUpdatedWhen('2001-01-01T00:00:00Z', 'en', nowMs, 'UTC'), '');
  assert.ok(topicsMod.formatTopicUpdatedWhen('2026-12-08T09:00:00Z', 'en', nowMs, 'UTC').length > 0);
});

test('ConversationTopicsSection keeps resolve dialog open on failure and enforces required resolution', () => {
  const storeSrc = readEts('models/ConversationTopicsStore.ets');
  const sectionSrc = readEts('components/ConversationTopicsSection.ets');

  assert.ok(storeSrc.includes("topics_resolve_note_required"));
  assert.ok(storeSrc.includes('validTopicResolutionNote('));

  assert.ok(sectionSrc.includes('canResolveTopicDirectly(topic)'));
  assert.ok(sectionSrc.includes('.maxLength(TOPIC_RESOLUTION_MAX_CHARS)'));
  assert.ok(sectionSrc.includes("id('overview.topics.resolve.error')"));
  assert.ok(sectionSrc.includes("id('overview.topics.when.' + topic.id)"));
  // Ensures dialog only closes on ok === true rather than clearing resolvingTopic unconditionally
  const submitIdx = sectionSrc.indexOf("id('overview.topics.resolve.submit')");
  assert.ok(submitIdx > 0);
  const submitSlice = sectionSrc.slice(Math.max(0, submitIdx - 600), submitIdx);
  assert.ok(submitSlice.includes('.then((ok: boolean) =>'));
  assert.ok(submitSlice.includes('if (ok) {'));
});

// ============================================================================
// 5. InboxSourcesWire & spec/fixtures/inbox-sources Parity
// ============================================================================

test('InboxSources aligns with spec/fixtures/inbox-sources/options.json and presence.json without triggering wireguard conflict', () => {
  const src = readEts('models/InboxSources.ets');
  // Must NOT declare InboxSourceChoice or InboxStoredSources (protected by scripts/test/test_wire_schema.py)
  assert.equal(/\b(?:class|interface|type)\s+InboxSourceChoice\b/.test(src), false);
  assert.equal(/\b(?:class|interface|type)\s+InboxStoredSources\b/.test(src), false);

  // Transform InboxSources.ets pure helpers for host execution using Wire shim
  const cleanSrc = stripTypeScriptTypes(src, { mode: 'transform' })
    .replace(/^import .*$/gm, '')
    .replace(/@ObservedV2\s*/g, '')
    .replace(/@Trace\s*/g, '')
    .replace(/^\s*export\s+/gm, '')
    .replace(/HARMONY_VIEW_UI_VERSION/g, '1')
    .replace(/\bWire\./g, '__Wire.');

  const fakeWire = {
    text(obj, key, fallback = '') {
      if (!obj || typeof obj !== 'object') return fallback;
      const v = obj[key];
      return typeof v === 'string' ? v : fallback;
    },
    bool(obj, key, fallback = false) {
      if (!obj || typeof obj !== 'object') return fallback;
      const v = obj[key];
      return typeof v === 'boolean' ? v : fallback;
    },
    has(obj, key) {
      return !!obj && typeof obj === 'object' && Object.prototype.hasOwnProperty.call(obj, key) && obj[key] !== undefined && obj[key] !== null;
    },
    rows(obj, key) {
      if (!obj || typeof obj !== 'object') return [];
      const arr = obj[key];
      return Array.isArray(arr) ? arr.filter((x) => x && typeof x === 'object' && !Array.isArray(x)) : [];
    },
    strings(obj, key) {
      if (!obj || typeof obj !== 'object') return [];
      const arr = obj[key];
      return Array.isArray(arr) ? arr.filter((x) => typeof x === 'string') : [];
    }
  };

  const fn = new Function('__Wire', 'segment', `${cleanSrc}\nreturn { InboxSourceChoiceEntry, InboxStoredSourcesState, parseInboxSourceChoiceEntries, formatInboxSourceChoiceLabel, parseInboxStoredSourcesState, inboxStoredSourceVisibility };`);
  const inboxMod = fn(fakeWire, (s) => encodeURIComponent(s));

  // Replay spec/fixtures/inbox-sources/options.json
  const optionsFixture = readJson(join(REPO_ROOT, 'spec/fixtures/inbox-sources/options.json'));
  assert.equal(optionsFixture.cases.length > 0, true);
  for (const tc of optionsFixture.cases) {
    const entries = inboxMod.parseInboxSourceChoiceEntries(tc.input);
    assert.equal(entries.length, tc.input.source_options.length, `fixture case ${tc.name}`);
    assert.equal(inboxMod.formatInboxSourceChoiceLabel(entries[0]), 'Assistant');
    assert.equal(entries[1].sourceLabel, '定时任务');
    assert.equal(inboxMod.formatInboxSourceChoiceLabel(entries[1]), 'Scheduled Tasks');
    assert.equal(entries[2].source, 'github');
    assert.equal(inboxMod.formatInboxSourceChoiceLabel(entries[2]), 'github');
  }

  // Replay spec/fixtures/inbox-sources/presence.json
  const presenceFixture = readJson(join(REPO_ROOT, 'spec/fixtures/inbox-sources/presence.json'));
  assert.equal(presenceFixture.cases.length, 6);
  for (const tc of presenceFixture.cases) {
    const stored = inboxMod.parseInboxStoredSourcesState(tc.input);
    const vis = inboxMod.inboxStoredSourceVisibility(tc.input.offers, stored);
    assert.deepEqual(vis, tc.expected, `presence fixture case ${tc.name}`);
  }
});

// ============================================================================
// 6. Four-Locale Resource Parity & No Collisions
// ============================================================================

test('wave43c_pi_codexdirs_topics.json has complete 4-locale parity, identical placeholders, and zero duplicates', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const fileName = 'wave43c_pi_codexdirs_topics.json';
  const baseEntries = readResJson('base', fileName).string;
  const baseMap = new Map(baseEntries.map((e) => [e.name, e.value]));
  const baseNames = [...baseMap.keys()].sort();
  assert.ok(baseNames.length >= 40);

  const placeholdersOf = (str) => [...(str.match(/\{[a-zA-Z0-9_]+\}/g) || [])].sort();

  for (const loc of locales) {
    const resPath = join(RES_ROOT, loc, 'element', fileName);
    assert.equal(existsSync(resPath), true, `missing ${loc}/element/${fileName}`);
    const entries = readResJson(loc, fileName).string;
    const locMap = new Map(entries.map((e) => [e.name, e.value]));
    assert.deepEqual([...locMap.keys()].sort(), baseNames, `key mismatch in ${loc}`);

    for (const [k, v] of locMap.entries()) {
      assert.equal(typeof v, 'string');
      assert.ok(v.trim().length > 0, `empty translation for ${loc}:${k}`);
      assert.deepEqual(placeholdersOf(v), placeholdersOf(baseMap.get(k)), `placeholder mismatch for ${loc}:${k}`);
    }

    // Zero duplicate key collisions across all element/*.json files in the locale
    const dir = join(RES_ROOT, loc, 'element');
    const seen = new Map();
    for (const file of readdirSync(dir)) {
      if (!file.endsWith('.json')) continue;
      const doc = readJson(join(dir, file));
      if (!Array.isArray(doc.string)) continue;
      for (const entry of doc.string) {
        if (seen.has(entry.name)) {
          assert.fail(`Duplicate string key ${entry.name} in ${loc}: ${seen.get(entry.name)} vs ${file}`);
        }
        seen.set(entry.name, file);
      }
    }
  }
});
