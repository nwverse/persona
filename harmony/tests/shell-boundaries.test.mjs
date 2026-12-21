import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const scripts = fileURLToPath(new URL('../scripts/', import.meta.url));
const python = (args, input) => execFileSync('python3', ['-IB', ...args], { cwd: scripts, encoding: 'utf8', input });

function checkTrees(files, before) {
  return JSON.parse(python(['-c', `
import json, sys
sys.path.insert(0, '.')
from shell_boundaries import check
print(json.dumps(list(check(*json.load(sys.stdin)))))
`], JSON.stringify([files, before])));
}

function check(path, current, before = '') {
  return checkTrees({ [path]: current }, { [path]: before });
}

test('all production ArkUI imports and shell mounts respect the shared slot catalog', () => {
  assert.match(python(['shell_boundaries.py']), /0 violations/);
});

test('standalone pages, nested components and Core cannot reach shell internals', () => {
  for (const [path, code, target] of [
    ['pages/Report.ets', "import { Conversation as Chat } from '../components/Conversation.ets'", 'Conversation'],
    ['components/report/View.ets', "import type { ComposerChoice } from '../ConversationComposerTools'", 'ConversationComposerTools'],
    ['components/Feature.ets', "import * as Shell from './sub/../SidebarDirectionEntry'", 'SidebarDirectionEntry'],
    ['features/inbox/Entry.ets', "export { AssistantChatTitle as Title } from '../../components/AssistantChatMarks'", 'AssistantChatMarks'],
    ['modules/index.ts', "export * from '../pages/Index'", 'pages/Index'],
    ['components/Feature.ets', "import './ShellHoverDeck'", 'ShellHoverDeck'],
    ['components/Feature.ets', "const overlay = await import(/* lazy */ './ShellOverlayHost')", 'ShellOverlayHost'],
    ['components/Feature.ets', "import { sidebarGroupColor, SidebarConversationGroups as Groups } from './SidebarConversationGroups'", 'SidebarConversationGroups'],
    ['core/Feature.ts', "import { Report } from '../components/Report'", 'Core cannot import UI'],
    ['components/Conversation.ets', "import { conversationActionLayout as raw } from '../core/ConversationPlacements'", 'ShellHosts']
  ]) {
    assert.ok(check(path, code).some(line => line.includes(target)), code);
  }
});

test('new feature imports, extra mounts and inline menu actions cannot publish shell entries', () => {
  const path = 'pages/Index.ets';
  const before = `import { Reports } from '../components/Reports';
    struct Index {
      @Builder destination() { Reports() }
      @Builder sidebarChats() { Text('Chats') }
    }`;
  for (const code of [
    "import { Sales } from '../pages/Sales';",
    "import { Tool } from '../components/Tool';",
    "import * as Tools from '../components/Tool';"
  ]) assert.ok(check(path, code + before, before).length, code);

  const add = snippet => before.replace("Text('Chats')", snippet);
  assert.match(check(path, add('Reports()'), before).join(), /Reports.*sidebarChats/);
  assert.match(check(path, add("Button('Open').onClick(() => this.openReports())"), before).join(), /openReports/);
  assert.match(check('components/ConversationInteractionHost.ets',
    "struct Chips { @Builder chipMenu() { MenuItem({ content: 'New' }).onClick(() => this.newAction()) } }").join(), /newAction/);
});

test('Core contracts, shared helpers, aliases, comments, copy and layout remain free to change', () => {
  assert.deepEqual(check('components/reports/Page.ets', `
    import { ShellPlacements } from '../../core/ShellHosts';
    import { sidebarGroupColor as color } from '../SidebarConversationGroups';
    const header = new ShellPlacements(read, form).header;
    // import '../ShellOverlayHost'
    /* export * from '../../pages/Index' */
    const prose = "import { Conversation } from '../Conversation'";
    const pattern = /import\\(['"]Conversation/;
  `), []);

  const source = `import { Recent } from '../components/Recent';
    struct Index { @Builder sidebarChats() {
      Recent()
      Button('Help').padding(8).onClick(() => this.openHelp())
    } }`;
  const styled = source.replace('{ Recent }', '{ Recent as Latest }').replace('Recent()', 'Latest()')
    .replace("'Help'", "'Get help'").replace('padding(8)', 'padding(12).fontColor(Colors.ink)');
  assert.deepEqual(check('pages/Index.ets', styled, source), []);
  assert.deepEqual(check('pages/Index.ets', styled.replace('Latest()', ''), source), []);
});

const host = 'components/Conversation.ets';
const child = 'components/ConversationTranscriptList.ets';
const welcome = "import { AssistantWelcome } from './AssistantWelcome';";
const rows = "import { RowCard as Card } from './Rows';";
const edge = "import { ChatEdgeScrubOverlay } from './ChatEdgeScrubOverlay';";
const wire = "import { ConversationTranscriptList } from './ConversationTranscriptList';";
const oldHost = `${welcome} ${rows} ${edge}
  struct Conversation {
    @Builder transcriptList() { AssistantWelcome() Button('More').onClick(() => this.loadMore()) Card() Card() }
    @Builder readingContent() { ChatEdgeScrubOverlay() }
    @Builder messageBody() { Card() }
  }`;
const newHost = `${wire} ${welcome} ${rows}
  struct Conversation {
    @Builder transcriptList() { AssistantWelcome() Button('More').onClick(() => this.loadMore()) }
    @Builder readingPane() { ConversationTranscriptList() }
    @Builder messageBody() { Card() }
  }`;
const newChild = `${rows} ${edge}
  struct ConversationTranscriptList {
    @Builder transcriptList() { Card() Card() }
    @Builder readingContent() { ChatEdgeScrubOverlay() }
  }`;
const baseline = { [host]: oldHost };
const extracted = { [host]: newHost, [child]: newChild };

test('a split conserves original imports and scoped mounts, including shared exports', () => {
  assert.deepEqual(checkTrees(extracted, baseline), []);
  for (const [file, source, match] of [
    [host, newHost.replace('AssistantWelcome()', ''), /loses .*AssistantWelcome.*transcriptList/],
    [host, newHost.replace("Button('More').onClick(() => this.loadMore())", ''), /loses Button loadMore/],
    [host, newHost.replace('transcriptList()', 'build()'), /AssistantWelcome.*build/],
    [host, newHost.replace('messageBody()', 'readingContent()'), /RowCard.*readingContent/],
    [child, newChild.replace('Card() Card()', 'Card()'), /loses .*RowCard.*transcriptList/],
    [child, newChild.replace('Card() Card()', 'Card() Card() Card()'), /new .*RowCard.*transcriptList/],
    [child, newChild.replace('transcriptList()', 'build()'), /RowCard.*build/],
    [child, newChild.replace('readingContent()', 'transcriptList()'), /ChatEdgeScrubOverlay.*transcriptList/],
    [child, newChild.replace("'./Rows'", "'./OtherRows'"), /OtherRows.RowCard/],
    [child, newChild.replace('RowCard as Card', 'Other as Card'), /Rows.Other/],
    [child, newChild.replace('RowCard as Card', 'RowCard as Card, Unused'), /Rows.Unused/],
    [host, newHost + edge, /ChatEdgeScrubOverlay.*import/],
    [child, newChild + welcome, /AssistantWelcome.*import/],
    [host, newHost.replace(wire, `export { ConversationTranscriptList } from './ConversationTranscriptList';`), /directly import/],
    [host, newHost.replace('readingPane()', 'readingContent()'), /one direct ConversationTranscriptList import and one mount in readingPane/],
    [host, newHost.replace('@Builder readingPane', 'readingPane'), /one direct ConversationTranscriptList import and one mount in readingPane/],
    [host, newHost.replace('ConversationTranscriptList()', 'Menu() {} ConversationTranscriptList()'), /not a shell action Menu/],
    [host, newHost.replace('ConversationTranscriptList()', 'ConversationTranscriptList() ConversationTranscriptList()'), /one direct ConversationTranscriptList import/],
    [host, newHost.replace(wire, ''), /one direct ConversationTranscriptList import/],
  ]) {
    assert.match(checkTrees({ ...extracted, [file]: source }, baseline).join('\n'), match, source);
  }
  // A shell-host mount cannot follow ordinary rows into the fragment, even in a namesake builder.
  const movedWelcome = {
    [host]: newHost.replace(welcome, '').replace('AssistantWelcome()', ''),
    [child]: welcome + newChild.replace('Card() Card()', 'AssistantWelcome() Card() Card()'),
  };
  assert.match(checkTrees(movedWelcome, baseline).join('\n'), /Conversation\.ets: split loses .*AssistantWelcome.*transcriptList/);
  // An existing, equally named mount in a *different* builder is not transferable.
  assert.match(checkTrees({ [host]: newHost.replace('Card()', ''), [child]: newChild.replace('Card() Card()', 'Card() Card() Card()') }, baseline).join('\n'), /loses .*RowCard.*messageBody/);
});

test('after extraction both owners ratchet independently; the child never owns actions', () => {
  const changeChild = source => ({ ...extracted, [child]: source });
  // Ordinary removals and alias changes remain legal once the move has been verified.
  assert.deepEqual(checkTrees(changeChild(newChild.replace('Card() Card()', 'Card()')), extracted), []);
  assert.deepEqual(checkTrees(changeChild(newChild.replaceAll('Card()', 'Tile()').replace('as Card', 'as Tile')), extracted), []);
  assert.match(checkTrees({ [host]: newHost + edge, [child]: newChild.replace(edge, '').replace('ChatEdgeScrubOverlay()', '') }, extracted).join('\n'), /Conversation\.ets: new .*ChatEdgeScrubOverlay.*import/);
  const transferred = {
    [host]: newHost.replace('@Builder messageBody() { Card() }', '@Builder messageBody() {}'),
    [child]: newChild.replace('Card() Card()', 'Card() Card() Card()'),
  };
  assert.match(checkTrees(transferred, extracted).join('\n'), /ConversationTranscriptList\.ets: new .*RowCard.*transcriptList/);
  assert.match(checkTrees(changeChild(newChild.replace('RowCard as Card', 'RowCard as Card, Other')), extracted).join('\n'), /Rows.Other.*import/);
  assert.match(checkTrees(changeChild("import { Sales } from '../features/Sales';" + newChild), extracted).join('\n'), /route features\/Sales through Core/);
  assert.match(checkTrees(changeChild("import { conversationActionLayout } from '../core/ConversationPlacements';" + newChild), extracted).join('\n'), /use ShellHosts/);
  assert.match(check('pages/Report.ets', "import { ConversationTranscriptList } from '../components/ConversationTranscriptList';").join('\n'), /only Conversation/);
  for (const [action, match] of [
    ["Button('Close').onClick(() => this.onDismiss())", /keep Button/],
    ['MenuItem({ action: () => this.onClose() })', /keep MenuItem/],
    ['MenuItem({ action: () => this.openReport() })', /page action MenuItem/],
    ['Text().onClick(() => this.openReport())', /page action onClick/],
    ['Menu() { Text() }', /shell action Menu/],
    ["this.menuItems.push('report')", /shell display rule menuItems/],
  ]) {
    const changed = changeChild(newChild.replace('Card() Card()', `Card() Card() ${action}`));
    for (const before of [baseline, extracted, changed]) assert.match(checkTrees(changed, before).join('\n'), match, action);
  }
});
