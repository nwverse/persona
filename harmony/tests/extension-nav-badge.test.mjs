// Show badge in navigation (#53043): the production directory of extension pages and the production settings model, with
// the two places that draw them, against a hub whose answers each test holds back as it needs.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { testFixture } from './support/test-resources.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (!context.parentURL?.endsWith('.ets')) return next(specifier, context);
    if (specifier === './ClientModel') return { url: 'nav-badge:client', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'nav-badge:transport', shortCircuit: true };
    return specifier.startsWith('.') ? resolveArkTSImport(specifier, context.parentURL) : next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'nav-badge:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'nav-badge:transport') return { format: 'module', source: 'export class HttpFailure extends Error { constructor(fields) { super(); Object.assign(this, fields); } }', shortCircuit: true };
    if (!url.endsWith('.ets')) return next(url, context);
    return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '')), shortCircuit: true };
  }
});
const { chooseNavBadge, dropNavBadge, endNavBadgeRead, navBadgeOff, navBadgeSaving, takeNavBadge } = await import('../entry/src/main/ets/core/ExtensionNavBadge.ts');
const { ExtensionNavigation } = await import('../entry/src/main/ets/models/ExtensionNavigation.ets');
const { ManagementModel, ManagementRow } = await import('../entry/src/main/ets/models/ManagementModel.ets');
const { toastCenter } = await import('../entry/src/main/ets/models/ToastCenter.ets');
const { HttpFailure } = await import('nav-badge:transport');
const createDirectory = testFixture(ExtensionNavigation, directory => directory.dispose());

const LIST = '/api/v1/extensions/-/ui?placement=nav_page';
const DETAILS = '/api/v1/extensions/calendar/-/';
const SAVE = '/api/v1/extensions/calendar/-/nav-badge';
const page = (extension, id, text) => ({ extension, id, title: id, placement: 'nav_page', badge: { text } });
const event = (extension, id, text, off) => ({ type: 'extension_ui', extension, id, badge: text ? { text } : null, ...off === undefined ? {} : { badge_off: off } });
const settled = () => new Promise(resolve => setImmediate(resolve));
// For a save whose page is there all along: it shows the error itself, and the app is not asked to.
const onPage = [() => true, error => assert.fail(`told by the app: ${error}`)];
const TEXT = Object.fromEntries(JSON.parse(readFileSync(new URL('../entry/src/main/resources/en_US/element/string.json', import.meta.url), 'utf8')).string.map(({ name, value }) => [name, value]));
const FAILED = { true: "Couldn't turn on the navigation badge", false: "Couldn't turn off the navigation badge" };

// What the app itself said, in the toast that outlives every page, since this was last asked.
const said = [], show = toastCenter.show;
toastCenter.show = function (...args) { show.apply(this, args); said.push(this.current.message); };
const told = () => { toastCenter.dismiss(); return said.splice(0); };

// `f.hold(path)` keeps the next request to that path waiting for `.resolve()` or `.reject()`; others answer at once with
// what the hub has then. Every fixture is another hub, as preferences are shared by everything in one process.
let hubs = 0;
function fixture() {
  let connection = 1, retired = false;
  const handlers = new Set(), held = [], f = { calls: [], off: new Set(), places: [page('calendar', 'agenda', '12'), page('calendar', 'invites', '2'), page('tracker', 'open', '1')] };
  f.list = () => ({ ui: f.places.map(place => f.off.has(place.extension) ? { ...place, badge_off: true } : { ...place }) });
  f.details = () => ({ id: 'calendar', config: { days: '7' }, form: { fields: [{ name: 'days' }] }, nav_badge: !f.off.has('calendar') });
  f.hold = path => { const gate = Promise.withResolvers(); held.push({ path, gate }); return gate; };
  const answer = (path, body) => {
    if (path === SAVE) { f.off[body.enabled ? 'delete' : 'add']('calendar'); return f.details(); }
    return path === LIST ? f.list() : path === DETAILS ? f.details() : { extensions: [{ id: 'calendar', name: 'Calendar' }] };
  };
  f.client = {
    connected: true, viewerRole: 'full', features: ['extension_ui_slots'], profile: { id: `hub-${++hubs}`, manager: 'assistant' },
    scope: () => JSON.stringify([f.client.profile.id, f.client.profile.manager]),
    connectionGeneration: () => connection, owns: (generation, scope) => !retired && generation === connection && scope === f.client.scope(),
    observeEvents: handler => { handlers.add(handler); return () => handlers.delete(handler); },
    repo: () => {
      if (!f.client.connected) throw Error('offline');
      return { call: async (path, method = 'GET', body = {}, _operation, admit, _ack, _seen, _empty, _bytes, headers) => {
        if (admit && !admit()) throw Error('request_updated');
        f.calls.push({ path, method, body, headers, hub: f.client.scope() });
        const index = held.findIndex(item => item.path === path);
        return index < 0 ? answer(path, body) : held.splice(index, 1)[0].gate.promise;
      } };
    }
  };
  f.count = path => f.calls.filter(call => call.path === path).length;
  f.event = data => { for (const handler of handlers) handler(JSON.stringify(data), data.type); };
  f.disconnect = () => { connection++; f.client.connected = false; };
  f.signOut = () => { f.disconnect(); f.client.profile = { id: '', manager: '' }; };
  f.retire = () => { f.disconnect(); retired = true; };
  f.switchTo = manager => { connection++; f.client.profile = { ...f.client.profile, manager }; };
  f.directory = createDirectory();
  f.follow = async () => { f.directory.bind(f.client); await f.directory.refresh(); };
  f.open = async () => {
    const settings = new ManagementModel();
    await settings.load('extensions', f.client);
    await settings.openExtension(f.client, new ManagementRow('calendar'));
    return settings;
  };
  return f;
}
const shown = f => Object.fromEntries(f.directory.entries.map(entry => [`${entry.extensionId}/${entry.uiId}`, entry.navigationBadge()]));
const ON = { 'calendar/agenda': '12', 'calendar/invites': '2', 'tracker/open': '1' };
const OFF = { 'calendar/agenda': '', 'calendar/invites': '', 'tracker/open': '1' };
async function opened(on = true) {
  const f = fixture();
  if (!on) f.off.add('calendar');
  await f.follow();
  f.settings = await f.open();
  f.expect = (on, message) => {
    assert.deepEqual(shown(f), on ? ON : OFF, message);
    assert.equal(f.settings.extensionNavBadgeOn(), on, message);
  };
  f.expect(on);
  return f;
}
// Taps the switch through the page that draws it: `page` is that page, there and on top until a test says otherwise.
async function tapped(f, on) {
  const page = { mounted: true, active: true }, save = f.hold(SAVE);
  all(drawSwitch(f.settings, f.client, page), 'Toggle')[0].onChange(on);
  await settled();
  assert.deepEqual(shown(f), on ? ON : OFF);
  return { page, save };
}

for (const item of JSON.parse(readFileSync(new URL('../../spec/fixtures/navigation/extension-badges.json', import.meta.url), 'utf8')).cases) {
  test(`navigation shows the badges of the shared case ${item.name}`, async () => {
    const f = fixture();
    f.places = item.input.places;
    await f.follow();
    for (const data of item.input.events ?? []) f.event(data);
    assert.deepEqual(shown(f), item.expected.entries);
    for (const entry of f.directory.entries) {
      const badge = item.expected.entries[`${entry.extensionId}/${entry.uiId}`];
      assert.equal(entry.navigationLabel(), badge ? `${entry.title}, ${badge}` : entry.title);
    }
    assert.equal(f.count(LIST), 1, 'an event is not a reason to read the list');
  });
}

test('events during a list read win over it, and a busy badge never keeps the list from arriving', async () => {
  const f = fixture();
  await f.follow();
  for (const round of ['20', '21', '22']) {
    const read = f.hold(LIST), refreshing = f.directory.refresh(false), before = f.list();
    before.ui[0].title = `Agenda ${round}`;
    f.event(event('calendar', 'agenda', round, true));
    f.event(event('tracker', 'new', round, false));
    read.resolve({ ui: [...before.ui, page('tracker', 'new', '1')] });
    await refreshing;
    assert.deepEqual(shown(f), { ...OFF, 'tracker/new': round });
    assert.equal(f.directory.entries[0].title, `Agenda ${round}`);
    assert.equal(f.directory.entries[0].badge, round, 'the badge itself keeps updating while it is off');
  }
  f.event(event('calendar', 'agenda', '', true));
  f.off.add('calendar');
  const read = f.hold(LIST), refreshing = f.directory.refresh(), before = f.list();
  f.event(event('calendar', 'invites', '', false));
  read.resolve(before);
  await refreshing;
  assert.deepEqual(shown(f), { 'calendar/agenda': '12', 'calendar/invites': '', 'tracker/open': '1' }, 'also while the pages cannot be opened');
  assert.equal(f.count(LIST), 5);
});

test('only the assistant on screen changes, whichever assistant an event is about', async () => {
  const f = fixture();
  await f.follow();
  f.event({ ...event('calendar', 'agenda', '99', true), manager: 'other' });
  assert.deepEqual(shown(f), ON);
  f.switchTo('other');
  await f.follow();
  assert.deepEqual(shown(f), ON);
  f.event({ ...event('calendar', 'agenda', '12', true), manager: 'other' });
  assert.deepEqual(shown(f), OFF);
  f.switchTo('assistant');
  await f.follow();
  assert.deepEqual(shown(f), ON);
});

test('reconnecting and reading the list again never bring a turned-off badge back', async () => {
  const f = fixture();
  f.off.add('calendar');
  await f.follow();
  f.disconnect();
  f.directory.connectionChanged();
  assert.deepEqual(shown(f), OFF);
  f.client.connected = true;
  f.directory.connectionChanged();
  assert.deepEqual(shown(f), OFF, 'while the list is being read');
  await settled();
  assert.deepEqual(shown(f), OFF);
});

test('the switch is there only when the hub says the preference', async () => {
  const f = fixture();
  await f.follow();
  for (const nav_badge of [undefined, null, 'true']) {
    f.details = () => ({ id: 'calendar', nav_badge });
    const settings = await f.open();
    assert.equal(settings.extensionNavBadge, undefined);
    assert.equal(drawSwitch(settings, f.client).children.length, 0);
    assert.equal(await settings.setExtensionNavBadge(f.client, false, ...onPage), false);
  }
  assert.equal(f.count(SAVE), 0);
  assert.deepEqual(shown(f), ON);
  f.details = () => ({ id: 'calendar', nav_badge: true });
  const settings = await f.open();
  assert.equal(drawSwitch(settings, f.client).children.length, 1);
  await settings.load('extensions', f.client);
  assert.equal(drawSwitch(settings, f.client).children.length, 0);
});

test('a tap shows at once everywhere, and the list read after the reply decides', async () => {
  const f = await opened(), otherWindow = await f.open(), details = f.count(DETAILS);
  f.settings.changeInput(f.settings.extensionConfigFields, 'days', '14');
  for (const on of [false, true]) {
    const save = f.hold(SAVE), read = f.hold(LIST), reads = f.count(LIST), saving = f.settings.setExtensionNavBadge(f.client, on, ...onPage);
    f.expect(on, 'before the reply');
    assert.equal(f.settings.extensionNavBadgeSaving(), true);
    assert.equal(await f.settings.setExtensionNavBadge(f.client, !on, ...onPage), false, 'one save at a time');
    assert.deepEqual([otherWindow.extensionNavBadgeOn(), otherWindow.extensionNavBadgeSaving()], [on, true]);
    assert.equal(await otherWindow.setExtensionNavBadge(f.client, !on, ...onPage), false, 'from every window');
    f.off[on ? 'delete' : 'add']('calendar');
    save.resolve(f.details());
    await settled();
    f.expect(on, 'while the list is read');
    assert.equal(f.settings.extensionNavBadgeSaving(), false);
    assert.equal(f.count(LIST), reads + 1);
    read.resolve(f.list());
    assert.equal(await saving, true);
    f.expect(on, 'afterwards');
    const put = f.calls.filter(call => call.path === SAVE).at(-1);
    assert.deepEqual([put.method, put.body, put.headers['X-Persona-Manager']], ['PUT', { enabled: on }, 'assistant']);
  }
  assert.equal(f.count(SAVE), 2);
  assert.equal(f.count(DETAILS), details, 'the details are not read again');
  assert.equal(f.settings.extensionConfigFields[0].value, '14', 'so what the owner was typing is kept');
});

test('a save that fails puts both back and says so', async () => {
  const failures = {
    'an error': (f, save) => save.reject(Error('boom')),
    'a reply without the preference': (f, save) => save.resolve({ id: 'calendar' }),
    'a dropped connection': (f, save) => { f.disconnect(); save.reject(Error('offline')); }
  };
  for (const [name, fail] of Object.entries(failures)) {
    for (const on of [false, true]) {
      const f = fixture();
      if (on) f.off.add('calendar');
      await f.follow();
      const settings = await f.open(), save = f.hold(SAVE), reads = f.count(LIST), saving = settings.setExtensionNavBadge(f.client, on, ...onPage);
      assert.deepEqual(shown(f), on ? ON : OFF);
      fail(f, save);
      assert.equal(await saving, false);
      assert.deepEqual(shown(f), on ? OFF : ON, name);
      assert.equal(settings.extensionNavBadgeOn(), !on, name);
      assert.equal(settings.error, on ? 'extension_nav_badge_on_failed' : 'extension_nav_badge_off_failed');
      assert.equal(f.count(LIST), reads);
    }
  }
  const f = await opened();
  f.client.connected = false;
  assert.equal(await f.settings.setExtensionNavBadge(f.client, false, ...onPage), false);
  f.expect(true, 'offline');
  assert.equal(f.settings.error, 'extension_nav_badge_off_failed');
});

test('a save that fails after its page has gone is told by the app, once, and one that succeeds is not', async () => {
  const ways = {
    'it was left': (_f, page) => { page.mounted = false; },
    'another page covers it': (_f, page) => { page.active = false; },
    'it was left and opened again': async (f, page) => { page.mounted = false; f.settings = await f.open(); }
  };
  for (const [name, leave] of Object.entries(ways)) {
    for (const on of [false, true]) {
      const f = await opened(!on), failing = await tapped(f, on);
      await leave(f, failing.page);
      f.expect(on, name);
      failing.save.reject(Error('timeout'));
      await settled();
      f.expect(!on, name);
      assert.deepEqual([told(), f.settings.error], [[FAILED[on]], ''], name);

      const saving = await tapped(f, on);
      await leave(f, saving.page);
      f.off[on ? 'delete' : 'add']('calendar');
      saving.save.resolve(f.details());
      await settled();
      f.expect(on, name);
      assert.deepEqual(told(), [], name);
    }
  }
  const f = await opened(), { save } = await tapped(f, false), list = f.hold('/api/v1/extensions');
  const again = f.settings.load('extensions', f.client).then(() => f.settings.openExtension(f.client, new ManagementRow('calendar')));
  save.reject(Error('timeout'));
  await settled();
  list.resolve({ extensions: [] });
  await again;
  assert.deepEqual([told(), f.settings.error], [[FAILED[false]], ''], 'a page that is loading again would lose it');

  const changed = await opened(), failing = await tapped(changed, false), other = fixture().client;
  await changed.settings.load('extensions', other);
  await changed.settings.openExtension(other, new ManagementRow('calendar'));
  failing.save.reject(Error('timeout'));
  await settled();
  assert.deepEqual([told(), changed.settings.error], [[FAILED[false]], ''], 'the page is about the extension of another assistant by now');
});

test('while its page is there, a failed save shows on that page alone', async () => {
  for (const on of [false, true]) {
    for (const drop of [false, true]) {
      const f = await opened(!on), { save } = await tapped(f, on);
      if (drop) f.disconnect();
      save.reject(Error('timeout'));
      await settled();
      f.expect(!on);
      assert.deepEqual([TEXT[f.settings.error], told()], [FAILED[on], []]);
    }
  }
});

test('a save that fails after a change of hub or assistant, or after signing out, is not told', async () => {
  const changes = {
    'another assistant': f => f.switchTo('other'),
    'signed out': f => f.signOut(),
    'a page of another assistant, whose client went with the hub': f => f.retire()
  };
  for (const [name, change] of Object.entries(changes)) {
    for (const mounted of [false, true]) {
      const f = await opened(), { page, save } = await tapped(f, false);
      page.mounted = mounted;
      change(f);
      save.reject(Error('offline'));
      await settled();
      assert.deepEqual([f.settings.error, told()], ['', []], name);
    }
  }
});

test('a save with an unknown result says so, as the switches beside it do', async () => {
  const f = await opened(), unknown = () => new HttpFailure({ resultUnknown: true });
  const beside = await f.open(), enabled = f.hold('/api/v1/extensions/calendar/-/enabled'), disabling = beside.setExtensionEnabled(f.client, new ManagementRow('calendar'), false);
  enabled.reject(unknown());
  await disabling;
  const here = await tapped(f, false);
  here.save.reject(unknown());
  await settled();
  f.expect(true);
  assert.deepEqual([f.settings.error, TEXT[f.settings.error], told()], [beside.error, 'Result pending verification', []]);
  const gone = await tapped(f, false);
  gone.page.mounted = false;
  gone.save.reject(unknown());
  await settled();
  assert.deepEqual(told(), ['Result pending verification']);
});

test('when a later save fails, an earlier one that nothing has settled shows again', async () => {
  const words = {
    event: f => f.event(event('calendar', 'invites', '2', false)),
    list: f => f.directory.refresh(false),
    details: async f => { f.settings = await f.open(); }
  };
  for (const [word, say] of Object.entries(words)) {
    for (const during of [false, true]) {
      const f = await opened(), read = f.hold(LIST), first = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
      await settled();
      read.reject(Error('network'));
      await first;
      const save = f.hold(SAVE), second = f.settings.setExtensionNavBadge(f.client, true, ...onPage);
      f.expect(true);
      f.off.delete('calendar');
      if (during) await say(f);
      save.reject(Error('network'));
      assert.equal(await second, false);
      f.expect(during, during ? `the hub said otherwise meanwhile (${word})` : 'the hub took the first');
      if (!during) await say(f);
      f.expect(true, `the next ${word}`);
    }
  }
  const f = await opened();
  for (const on of [false, true, false]) {
    const read = f.hold(LIST), saving = f.settings.setExtensionNavBadge(f.client, on, ...onPage);
    await settled();
    f.expect(on, 'a later save that the hub took replaces it');
    read.reject(Error('network'));
    await saving;
    f.expect(on);
  }
});

test('the old preference, repeated in an event or a read from before the save, does not undo it', async () => {
  for (const late of [false, true]) {
    const f = await opened(), list = f.hold(LIST), polling = f.directory.refresh(false), details = f.hold(DETAILS), opening = f.open();
    await settled();
    const before = [f.list(), f.details()], save = f.hold(SAVE), read = f.hold(LIST), saving = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
    f.event(event('calendar', 'agenda', '13', false));
    f.expect(false, 'during the save');
    assert.equal(f.directory.entries[0].badge, '13');
    f.event(event('calendar', 'agenda', '12', false));
    f.off.add('calendar');
    save.resolve(f.details());
    await settled();
    f.event(event('calendar', 'agenda', '12', false));
    f.expect(false, 'an event sent before the save may come after its reply');
    const earlier = async () => {
      list.resolve(before[0]);
      details.resolve(before[1]);
      await polling;
      assert.equal((await opening).extensionNavBadgeOn(), false);
      f.expect(false, 'the reads that began before the save');
    };
    if (!late) await earlier();
    f.event(event('calendar', 'agenda', '12', true));
    read.resolve(f.list());
    await saving;
    if (late) await earlier();
    f.expect(false, 'afterwards');
  }
});

test('another device that changes it during the save has the last word', async () => {
  const f = await opened(), save = f.hold(SAVE), read = f.hold(LIST), reply = { ...f.details(), nav_badge: false };
  const saving = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
  f.event(event('calendar', 'agenda', '12', true));
  f.event(event('calendar', 'agenda', '12', false));
  save.resolve(reply);
  await settled();
  f.expect(false, 'the tap still shows while the list is read');
  read.resolve(f.list());
  assert.equal(await saving, true);
  f.expect(true, 'the reply was older than that event');

  const second = f.hold(SAVE), failing = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
  f.event(event('calendar', 'agenda', '12', true));
  second.reject(Error('boom'));
  assert.equal(await failing, false);
  f.expect(false, 'what shows after a failure is what the events said, not what showed before the tap');

  f.event(event('calendar', 'agenda', '12', false));
  const third = f.hold(LIST), during = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
  await settled();
  f.event(event('calendar', 'agenda', '12', false));
  third.resolve({ ui: f.places.map(place => ({ ...place, badge_off: place.extension === 'calendar' })) });
  await during;
  f.expect(true, 'an event during the read is replayed on it');
});

test('when the read after a save does not say, the tap shows until the hub does', async () => {
  const silences = {
    'it failed': (_f, read) => read.reject(Error('boom')),
    'the extension has stopped': (_f, read) => read.resolve({ ui: [page('tracker', 'open', '1')] }),
    'it is from an earlier connection': (f, read) => { f.disconnect(); f.client.connected = true; read.resolve({ ui: f.places }); }
  };
  for (const [why, silence] of Object.entries(silences)) {
    for (const word of ['event', 'list', 'details']) {
      const f = await opened(), read = f.hold(LIST), saving = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
      await settled();
      silence(f, read);
      assert.equal(await saving, true);
      f.expect(false, why);
      f.event(event('calendar', 'agenda', '12'));
      f.expect(false, 'an older hub says nothing about it in an event');
      f.off.delete('calendar');
      if (word === 'event') f.event(event('calendar', 'invites', '2', false));
      else if (word === 'list') await f.directory.refresh(false);
      else f.settings = await f.open();
      f.expect(true, `the next ${word}`);
    }
  }
});

test('an earlier save that ends late cannot end a later tap', async () => {
  for (const end of [read => read.reject(Error('boom')), (read, f) => read.resolve(f.list())]) {
    const f = await opened(), read = f.hold(LIST), first = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
    await settled();
    const save = f.hold(SAVE), second = f.settings.setExtensionNavBadge(f.client, true, ...onPage);
    f.expect(true);
    end(read, f);
    await first;
    f.expect(true, 'the first save is over, the second is not');
    f.event(event('calendar', 'agenda', '12', true));
    f.expect(true);
    save.reject(Error('boom'));
    assert.equal(await second, false);
    f.expect(false, 'the hub has it off since the first');
  }
  const f = await opened(), early = f.hold(LIST), first = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
  await settled();
  const read = f.hold(LIST), second = f.settings.setExtensionNavBadge(f.client, true, ...onPage);
  await settled();
  early.reject(Error('boom'));
  await first;
  f.event(event('calendar', 'agenda', '12', true));
  f.expect(true, 'the event of the first save comes while the second is read back');
  read.resolve(f.list());
  await second;

  const preference = { saidOff: true, saidAt: 0, choice: undefined, taken: undefined }, earlier = chooseNavBadge(preference, true);
  takeNavBadge(preference, earlier);
  assert.ok(chooseNavBadge(preference, false) > earlier);
  for (const late of [takeNavBadge, endNavBadgeRead, dropNavBadge]) {
    late(preference, earlier);
    assert.deepEqual([navBadgeOff(preference), navBadgeSaving(preference)], [false, true], late.name);
  }
});

test('an answer that comes after a switch to another assistant stays with its own', async () => {
  const f = await opened(), save = f.hold(SAVE), saving = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
  f.switchTo('other');
  await f.follow();
  const settings = await f.open(), calls = f.calls.length;
  save.resolve({ ...f.details(), nav_badge: false });
  assert.equal(await saving, true);
  assert.deepEqual(shown(f), ON);
  assert.equal(settings.extensionNavBadgeOn(), true);
  assert.equal(f.calls.length, calls, 'nothing is asked of the other assistant for it');
  f.event({ ...event('calendar', 'agenda', '12', true), manager: 'other' });
  assert.deepEqual(shown(f), OFF);

  f.switchTo('assistant');
  await f.follow();
  assert.deepEqual(shown(f), ON, 'the first assistant has its own list');

  const failing = f.hold(SAVE), first = await f.open(), refused = first.setExtensionNavBadge(f.client, false, ...onPage);
  f.switchTo('other');
  failing.reject(Error('boom'));
  assert.equal(await refused, false);
  assert.equal(first.error, '', 'an error of one assistant is not shown for another');
});

test('the settings of another assistant leave the same extension in this navigation alone', async () => {
  const f = await opened(), other = fixture();
  other.client.profile = { ...f.client.profile, manager: 'other' };
  const settings = await other.open();
  assert.equal(await settings.setExtensionNavBadge(other.client, false, ...onPage), true);
  assert.equal(settings.extensionNavBadgeOn(), false);
  assert.ok(other.calls.every(call => call.headers['X-Persona-Manager'] === 'other'));
  f.expect(true);
});

test('a save still settles after its page has closed', async () => {
  for (const ok of [true, false]) {
    const f = await opened(), save = f.hold(SAVE);
    let mounted = true;
    f.settings.setAdmission(() => mounted);
    const saving = f.settings.setExtensionNavBadge(f.client, false, ...onPage);
    mounted = false;
    f.off[ok ? 'add' : 'delete']('calendar');
    if (ok) save.resolve(f.details()); else save.reject(Error('boom'));
    assert.equal(await saving, ok);
    assert.deepEqual(shown(f), ok ? OFF : ON);
    assert.equal((await f.open()).extensionNavBadgeSaving(), false);
  }
});

// Runs the component code itself: ArkUI blocks become calls that record what would be drawn.
function draw(source, self, scope, parents = [{ children: [] }]) {
  for (let match; (match = /\b(ListItem|Row|Column)\(((?:[^()]|\([^()]*\))*)\) \{/.exec(source));) {
    let end = match.index + match[0].length;
    for (let depth = 1; depth; end++) depth += source[end] === '{' ? 1 : source[end] === '}' ? -1 : 0;
    source = `${source.slice(0, match.index)}${match[1]}(() => {${source.slice(match.index + match[0].length, end - 1)}})${source.slice(end)}`;
  }
  const component = name => (...args) => {
    const node = { name, args, children: [] };
    parents.at(-1).children.push(node);
    if (typeof args[0] === 'function') { parents.push(node); args[0](); parents.pop(); }
    const attributes = new Proxy(node, { get: (_node, key) => (...values) => { node[key] = values[0]; return attributes; } });
    return attributes;
  };
  const any = new Proxy(() => any, { get: (_any, key) => key === Symbol.toPrimitive ? () => 0 : any });
  const names = { ListItem: component('ListItem'), Row: component('Row'), Column: component('Column'), Text: component('Text'), Toggle: component('Toggle'),
    SymbolGlyph: component('SymbolGlyph'), Tokens: any, Colors: any, PhoneStyle: any, FontWeight: any, HorizontalAlign: any, VerticalAlign: any, TextOverflow: any,
    ToggleType: any, $r: any, extensionIcon: any, tr: key => key, ...scope };
  new Function(...Object.keys(names), 'return ' + stripTypeScriptTypes(`(function () {${source}})`))(...Object.values(names)).call(self);
  return parents[0];
}
const component = name => readFileSync(new URL(`../entry/src/main/ets/components/${name}.ets`, import.meta.url), 'utf8');
const all = (node, name) => node.children.flatMap(child => [...child.name === name ? [child] : [], ...all(child, name)]);
function drawSwitch(settings, model, page = {}) {
  const source = component('SettingsPage'), start = source.indexOf('if (this.management.extensionNavBadge !== undefined) ListItem() {\n');
  const section = component('settings/ExtensionNavBadgeSection'), build = section.indexOf('build() {\n') + 9, parents = [{ children: [] }];
  assert.ok(start > 0 && build > 9);
  return draw(source.slice(start, source.indexOf('\n      }.margin(', start) + 8), Object.assign(page, { management: settings, model }), {
    ExtensionNavBadgeSection: given => draw(section.slice(build, section.lastIndexOf('\n  }\n}')), { ...given, env: { fontScale: 1 } },
      { toastCenter, trError: key => TEXT[key] }, parents)
  }, parents);
}
function drawRow(directory, entry) {
  const source = component('ExtensionNavigationPage'), start = source.indexOf('ListItem() {'), end = source.indexOf('\n        }).key(', start);
  assert.ok(start > 0 && end > start);
  const [item] = draw(source.slice(start, end), { directory, env: {}, isCompact: () => true }, { row: { item: entry } }).children;
  return { drawn: all(item, 'Text').map(text => text.args[0]), spoken: item.accessibilityText, enabled: item.enabled };
}

test('a row in navigation draws and speaks the badge only while it counts', async () => {
  const f = await opened(), [agenda] = f.directory.entries;
  assert.deepEqual(drawRow(f.directory, agenda), { drawn: ['agenda', '12'], spoken: 'agenda, 12', enabled: true });
  f.event(event('calendar', 'invites', '2', true));
  assert.deepEqual(drawRow(f.directory, agenda), { drawn: ['agenda'], spoken: 'agenda', enabled: true }, 'still listed, still opens');
  f.event(event('calendar', 'agenda', 'New', false));
  assert.deepEqual(drawRow(f.directory, agenda), { drawn: ['agenda', 'New'], spoken: 'agenda, New', enabled: true });
});

test('the row in settings switches the badge, and waits for a save, a connection and a full-access device', async () => {
  const f = await opened(), toggle = () => all(drawSwitch(f.settings, f.client), 'Toggle')[0];
  const row = drawSwitch(f.settings, f.client);
  assert.deepEqual(all(row, 'Text').map(text => text.args[0]), ['extension_nav_badge_title', 'extension_nav_badge_detail']);
  assert.deepEqual([toggle().args[0].isOn, toggle().enabled, toggle().accessibilityText], [true, true, 'extension_nav_badge_title']);
  toggle().onChange(true);
  assert.equal(f.count(SAVE), 0, 'redrawing the switch is not a tap');

  const save = f.hold(SAVE);
  toggle().onChange(false);
  assert.deepEqual([toggle().args[0].isOn, toggle().enabled], [false, false]);
  assert.deepEqual(shown(f), OFF);
  save.reject(Error('boom'));
  await settled();
  assert.deepEqual([toggle().args[0].isOn, toggle().enabled], [true, true]);

  for (const viewerRole of ['answer_only', 'read_only']) {
    f.client.viewerRole = viewerRole;
    assert.equal(toggle().enabled, false);
  }
  f.client.viewerRole = 'full';
  f.client.connected = false;
  assert.equal(toggle().enabled, false);
  assert.match(component('SettingsPage'), /this\.extensionTrustSection\(\)\n\s+if \(this\.management\.extensionNavBadge !== undefined\) ListItem\(\) \{[^]{0,240}?\n\s+\}\.margin\(.*\)\n\s+if \(this\.management\.error\) ListItem\(\)/,
    'beside the other switches of the extension, with this page\'s error right below');
});
