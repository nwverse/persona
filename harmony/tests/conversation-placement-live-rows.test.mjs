import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function component(name) {
  return readFileSync(new URL('../entry/src/main/ets/components/' + name + '.ets', import.meta.url), 'utf8');
}

function member(source, opening) {
  const start = source.indexOf(opening);
  assert.ok(start >= 0, opening);
  return source.slice(start, source.indexOf('\n  }', start) + 4);
}

test('a retained message footer refreshes the affected row when live content changes', () => {
  const source = component('ConversationMessageFooter');
  assert.match(source, /ForEach\(this\.footerRows,/);
  assert.match(source, /\(row: FooterActionRow\) => row\.key/);
  const renderedRows = member(source, 'get footerRows()');
  const key = member(source, 'private actionKey(');
  const Footer = new Function('translationActionLabel',
    stripTypeScriptTypes('class Footer {\n' + renderedRows + '\n' + key + '\n}') + '\nreturn Footer;')(
    translation => translation.running ? 'Stop' : 'Translate');
  const ids = ['core/message.translate', 'translation-mode', 'translation-read', 'core/message.turn-usage', 'core/message.copy'];
  const footer = Object.assign(new Footer(), {
    actions: ids.map(id => ({ id, label: '', enabled: true })),
    translation: { running: false, visible: true, inPlace: false },
    readingTranslation: false,
    usageLabel: '1,200 tokens',
  });
  const rowKeys = () => footer.footerRows.map(row => row.key);
  const change = (id, update) => {
    const before = rowKeys();
    update();
    const after = rowKeys();
    assert.deepEqual(after.filter((key, index) => key !== before[index]), [after[ids.indexOf(id)]]);
    assert.deepEqual(footer.footerRows.map(row => row.action.id), ids);
  };

  change('core/message.turn-usage', () => { footer.usageLabel = '1,200 tokens · $0.02'; });
  change('translation-mode', () => { footer.translation.inPlace = true; });
  change('translation-read', () => { footer.readingTranslation = true; });
  change('core/message.translate', () => { footer.translation.visible = false; });
  change('core/message.translate', () => { footer.translation.running = true; });
  change('core/message.copy', () => { footer.actions[4] = { ...footer.actions[4], enabled: false }; });
});

test('the compact picker shortens the label but still announces the current model, effort and pending state', () => {
  const chip = component('SessionComposerModeChip');
  const methods = ['level', 'pickerLabel', 'effortLabel', 'description'].map(name => member(chip, 'private ' + name + '('));
  const Picker = new Function('tr', stripTypeScriptTypes('class Picker {\n' + methods.join('\n') + '\n}') + '\nreturn Picker;')(
    key => key === 'model' ? 'Model' : key);
  const picker = Object.assign(new Picker(), { modes: {
    modelName: () => 'Sample model', currentEffort: () => 'high', pendingEffort: () => 'medium',
    pendingSwitch: () => undefined, usesAssistantPicker: () => false,
  } });
  assert.deepEqual([picker.pickerLabel(), picker.effortLabel()], ['Sample model', 'high']);
  assert.equal(picker.description(), 'Sample model high pending medium');
  picker.compact = true;
  assert.deepEqual([picker.pickerLabel(), picker.effortLabel()], ['Model', '']);
  assert.equal(picker.description(), 'Model Sample model high pending medium');
  picker.compact = false;
  picker.modes.modelName = () => '';
  assert.equal(picker.pickerLabel(), '');
  picker.modes.usesAssistantPicker = () => true;
  assert.equal(picker.pickerLabel(), 'Model');
});

test('live composer availability adds and removes only the corresponding pinned tool', () => {
  const source = component('ConversationComposerTools');
  assert.match(source, /ForEach\(this\.visibleTools,/);
  const visibleTools = member(source, 'get visibleTools()');
  const Tools = new Function(stripTypeScriptTypes('class Tools {\n' + visibleTools + '\n}') + '\nreturn Tools;')();
  const [expand, attach, model, dictation, reference] = [
    'core/composer.expand', 'core/composer.open-attachments', 'core/composer.model', 'module/voice/dictation',
    'core/composer.reference-file',
  ];
  const tools = Object.assign(new Tools(), {
    ordered: [expand, attach, model, dictation, reference],
    expandAvailable: false,
    modelAvailable: true,
    dictationAvailable: true,
    showExtraTools: true,
  });
  assert.deepEqual(tools.visibleTools, [attach, model, dictation, reference]);
  tools.dictationAvailable = false;
  assert.deepEqual(tools.visibleTools, [attach, model, reference]);
  tools.expandAvailable = true;
  tools.modelAvailable = false;
  assert.deepEqual(tools.visibleTools, [expand, attach, reference]);
  tools.showExtraTools = false;
  tools.dictationAvailable = true;
  assert.deepEqual(tools.visibleTools, [expand, attach, dictation]);
});
