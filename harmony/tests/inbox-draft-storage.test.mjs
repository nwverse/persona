import { localStoreDatabase } from './support/local-store-sqlite.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const clientModel = testFixture(ClientModel, stopClientTimers);
const workspace = testFixture(InboxWorkspace, ws => ws.close());

test('B04 two LocalStore handles on the same database share one live compose draft, another database stays isolated', async t => {
  const open = localStoreDatabase(t);
  const pane = async name => {
    const local = await open(name);
    const client = clientModel(local);
    const repo = { call: async path => path.startsWith('/api/v1/mail/accounts')
      ? { accounts: [{ id: 'inbox-account' }] } : { items: [], sources: [], filters: {} } };
    client.repo = () => repo;
    client.mailModuleAllowed = () => true;
    client.connected = true; client.generation = 1;
    client.profile.id = 'inbox-profile';
    client.profile.manager = 'work';
    const editor = workspace();
    await editor.open(client);
    await editor.openMailCompose();
    assert.equal(editor.mailComposeAccount, 'inbox-account');
    return editor;
  };
  const first = await pane('shared.db'), second = await pane('shared.db'), isolated = await pane('isolated.db');
  first.setMailComposeField('text', 'First window');
  await first.composeWrite;
  assert.equal(first.mailComposeText, 'First window');
  assert.equal(second.mailComposeText, 'First window');
  assert.equal(isolated.mailComposeText, '');
  second.setMailComposeField('text', 'Second window');
  await second.composeWrite;
  assert.equal(first.mailComposeText, 'Second window');
  assert.equal(isolated.mailComposeText, '');
});
