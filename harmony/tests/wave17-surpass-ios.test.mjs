import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  buildReadAloudBody,
  detectSpeechLocale,
  sanitizeMarkdownForSpeech,
  splitSpeechChunks
} from '../entry/src/main/ets/core/ReplySpeechText.ts';
import {
  isQuickShortcutId,
  parseShortcutWant,
  resolveShortcutRoute,
  shouldShowPendingApprovalsShortcut
} from '../entry/src/main/ets/core/NativeShortcuts.ts';
import {
  HAND_PREFERENCE_MODES,
  handAlignedEdge,
  normalizeHandPreferenceMode,
  resolveEffectiveHandSide,
  resolveOperatingHandStatus
} from '../entry/src/main/ets/core/HandPreference.ts';
import {
  buildConversationSharePayload,
  buildShareTextPayload,
  containsSensitiveShareData
} from '../entry/src/main/ets/core/HarmonySharePayload.ts';

test('ReplySpeechText strips code fences, URLs, tables, and Markdown syntax into natural chunks across zh/en/ja', () => {
  const markdown = [
    '### 发布检查总结',
    '',
    '请先查看 [发布单](https://example.com/release/42) 并确认 **核心测试** 通过。',
    '',
    '```ts',
    'const secret = "should_not_be_spoken";',
    'console.log(secret);',
    '```',
    '',
    '| 区域 | 状态 |',
    '| --- | --- |',
    '| 主机测试 | 通过 |',
    '| 代码审查 | 待确认 |',
    '',
    '- 阅读 https://internal.example.com/very/long/url/that/should/be/omitted 后确认。',
    '> 注意：不要跳过签名校验。'
  ].join('\n');

  const clean = sanitizeMarkdownForSpeech(markdown);
  assert.equal(clean.includes('should_not_be_spoken'), false);
  assert.equal(clean.includes('https://'), false);
  assert.equal(clean.includes('---'), false);
  assert.equal(clean.includes('**'), false);
  assert.ok(clean.includes('发布检查总结'));
  assert.ok(clean.includes('发布单'));
  assert.ok(clean.includes('主机测试, 通过'));
  assert.ok(clean.includes('注意：不要跳过签名校验。'));

  assert.equal(detectSpeechLocale('Please review the release notes.'), 'en-US');
  assert.equal(detectSpeechLocale('请确认发布清单是否完成。'), 'zh-CN');
  assert.equal(detectSpeechLocale('リリースノートを確認してください。'), 'ja-JP');

  const longProse = Array.from({ length: 12 }, (_, i) => `Sentence number ${i + 1} verifies chunk boundary splitting.`).join(' ');
  const chunks = splitSpeechChunks(longProse, 120);
  assert.ok(chunks.length >= 3);
  for (const chunk of chunks) {
    assert.ok(chunk.text.length > 0 && chunk.text.length <= 120);
    assert.equal(chunk.locale, 'en-US');
  }

  const bounded = buildReadAloudBody('a'.repeat(500), 100);
  assert.equal(bounded.length, 100);
});

test('NativeShortcuts parses Want parameters and routes all 4 quick shortcuts cleanly', () => {
  assert.equal(parseShortcutWant(undefined), undefined);
  assert.equal(parseShortcutWant({ personaShortcut: 'unknown_id' }), undefined);
  assert.equal(parseShortcutWant({ personaShortcut: 'ask_persona\n' }), undefined);
  assert.equal(isQuickShortcutId('pending_approvals'), true);
  assert.equal(isQuickShortcutId('bad'), false);

  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'ask_persona' })), {
    shortcutId: 'ask_persona',
    dest: 'assistant',
    autoStart: false
  });
  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'pending_approvals' })), {
    shortcutId: 'pending_approvals',
    dest: 'agents',
    autoStart: false
  });
  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'quick_search' })), {
    shortcutId: 'quick_search',
    dest: 'search',
    autoStart: false
  });
  assert.deepEqual(resolveShortcutRoute(parseShortcutWant({ personaShortcut: 'voice_recording' })), {
    shortcutId: 'voice_recording',
    dest: 'recording',
    autoStart: false
  });

  assert.equal(shouldShowPendingApprovalsShortcut(2, true, false), true);
  assert.equal(shouldShowPendingApprovalsShortcut(0, true, false), false);
  assert.equal(shouldShowPendingApprovalsShortcut(2, false, false), false);
  assert.equal(shouldShowPendingApprovalsShortcut(2, true, true), false);
});

test('shortcuts_config.json matches OpenHarmony modulecheck shortcuts.json schema and all 4 string resources exist', () => {
  const schema = JSON.parse(readFileSync(
    '/Applications/DevEco-Studio.app/Contents/sdk/default/openharmony/toolchains/modulecheck/shortcuts.json',
    'utf8'
  ));
  const config = JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/base/profile/shortcuts_config.json', import.meta.url),
    'utf8'
  ));
  const strings = JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/base/element/string.json', import.meta.url),
    'utf8'
  ));
  const stringNames = new Set(strings.string.map((s) => s.name));

  assert.ok(Array.isArray(config.shortcuts));
  assert.deepEqual(
    config.shortcuts.map((s) => s.shortcutId),
    ['ask_persona', 'pending_approvals', 'quick_search', 'voice_recording']
  );

  const allowedShortcutProps = new Set(schema.properties.shortcuts.items.propertyNames.enum);
  const allowedWantProps = new Set(schema.properties.shortcuts.items.properties.wants.items.propertyNames.enum);
  const labelPattern = new RegExp(schema.properties.shortcuts.items.properties.label.pattern);
  const iconPattern = new RegExp(schema.properties.shortcuts.items.properties.icon.pattern);
  const asciiPattern = /^[\x00-\x7F]*$/;

  for (const item of config.shortcuts) {
    for (const key of Object.keys(item)) {
      assert.equal(allowedShortcutProps.has(key), true, `unexpected shortcut property: ${key}`);
    }
    assert.ok(typeof item.shortcutId === 'string' && item.shortcutId.length <= 63);
    assert.match(item.label, labelPattern);
    assert.match(item.icon, iconPattern);
    assert.equal(stringNames.has(item.label.replace('$string:', '')), true, `missing string for ${item.label}`);
    assert.equal(typeof item.visible, 'boolean');
    assert.ok(Array.isArray(item.wants) && item.wants.length === 1);
    const want = item.wants[0];
    for (const key of Object.keys(want)) {
      assert.equal(allowedWantProps.has(key), true, `unexpected want property: ${key}`);
    }
    for (const [k, v] of Object.entries(want.parameters)) {
      assert.equal(asciiPattern.test(k), true);
      assert.equal(typeof v, 'string');
      assert.equal(asciiPattern.test(v), true);
    }
  }

  const moduleJson = JSON.parse(readFileSync(
    new URL('../entry/src/main/module.json5', import.meta.url),
    'utf8'
  ));
  const entry = moduleJson.module.abilities.find((a) => a.name === 'EntryAbility');
  assert.ok(entry.metadata.some((m) => m.name === 'ohos.ability.shortcuts' && m.resource === '$profile:shortcuts_config'));
  const perms = new Set(moduleJson.module.requestPermissions.map((p) => p.name));
  assert.equal(perms.has('ohos.permission.KEEP_BACKGROUND_RUNNING'), true);
  assert.equal(perms.has('ohos.permission.DETECT_GESTURE'), true);
});

test('HandPreference normalizes modes, maps OperatingHandStatus, and resolves edge alignments', () => {
  assert.deepEqual(HAND_PREFERENCE_MODES, ['auto', 'left', 'right']);
  assert.equal(normalizeHandPreferenceMode('left'), 'left');
  assert.equal(normalizeHandPreferenceMode('right'), 'right');
  assert.equal(normalizeHandPreferenceMode('unexpected'), 'auto');

  assert.equal(resolveOperatingHandStatus(1), 'left');
  assert.equal(resolveOperatingHandStatus(2), 'right');
  assert.equal(resolveOperatingHandStatus(0), 'unknown');

  assert.equal(resolveEffectiveHandSide('auto', 'left'), 'left');
  assert.equal(resolveEffectiveHandSide('auto', 'right'), 'right');
  assert.equal(resolveEffectiveHandSide('auto', 'unknown'), 'right');
  assert.equal(resolveEffectiveHandSide('left', 'right'), 'left');
  assert.equal(resolveEffectiveHandSide('right', 'left'), 'right');

  assert.equal(handAlignedEdge('left'), 'start');
  assert.equal(handAlignedEdge('right'), 'end');
});

test('HarmonySharePayload blocks demo conversations, sensitive tokens/credentials, and empty payloads', () => {
  assert.equal(containsSensitiveShareData('Bearer abcdefgh123456'), true);
  assert.equal(containsSensitiveShareData('sk-1234567890abcdef'), true);
  assert.equal(containsSensitiveShareData('https://user:pass@hub.internal/api'), true);
  assert.equal(containsSensitiveShareData('Release summary looks good.'), false);

  assert.equal(buildShareTextPayload('Title', 'Bearer secret_token_12345'), undefined);
  assert.deepEqual(buildShareTextPayload('Release Ops', 'Build passed 42/42', 'https://example.com/ops'), {
    title: 'Release Ops',
    text: 'Build passed 42/42',
    url: 'https://example.com/ops'
  });

  assert.equal(buildConversationSharePayload(true, 'Demo', [{ role: 'assistant', text: 'Hello' }]), undefined);
  assert.equal(buildConversationSharePayload(false, 'Chat', [{ role: 'assistant', text: 'token=super_secret_val' }]), undefined);
  assert.deepEqual(buildConversationSharePayload(false, 'Chat', [{ role: 'assistant', text: 'All tests green.' }]), {
    title: 'Chat',
    text: 'All tests green.',
    url: ''
  });
});

test('Wave 17 NativeUiSmoke selectors all exist literally in ets sources and TestAbility sets 160000 timeout', () => {
  const smoke = readFileSync(new URL('../entry/src/ohosTest/ets/test/NativeUiSmoke.test.ets', import.meta.url), 'utf8');
  const testAbility = readFileSync(new URL('../entry/src/ohosTest/ets/testability/TestAbility.ets', import.meta.url), 'utf8');
  assert.match(testAbility, /fixtureArgument\('uiSmoke'\)\s*===\s*'1'.*'160000'/);

  for (const id of [
    'export.mode.card',
    'chat.export.card.canvas',
    'export.card.theme.dark',
    'export.close',
    'spaces.item.release-ops',
    'spaces.md.edit',
    'spaces.sheet.close',
    'directions.sheet',
    'directions.row.demo-dir-release',
    'directions.filed.demo-agent-review',
    'directions.sheet.close',
    'storage.map.sheet',
    'storage.map.volume',
    'storage.map.close'
  ]) {
    assert.ok(smoke.includes(id), `NativeUiSmoke exercises ${id}`);
  }
});
