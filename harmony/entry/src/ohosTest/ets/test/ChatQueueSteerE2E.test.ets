import { Component, Driver, MatchPattern, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import { forwardPrefix } from '../../../main/ets/core/ChatForwardWire';
import { Wire } from '../../../main/ets/models/Wire';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const TRANSCRIPT = 'chat.transcript';
const FOLLOW_UP = 'Check the release date';
const QUESTION = 'How is the launch going?';
const DIRECTION = '增长'; // i18n-ignore: MOCK_LEADERS fixture
const HEADING = 'Launch update';
const RESULT = 'Ready for review';
const MARKDOWN = '## ' + HEADING + '\n\n**' + RESULT + '**';

async function requireComponent(driver: Driver, selector: On, label: string): Promise<Component> {
  try {
    const component = await driver.waitForComponent(selector, 12000);
    if (!component) throw new Error('Missing component');
    return component;
  } catch (error) {
    throw new Error('Could not find ' + label + ': ' + (error as Error).message);
  }
}

async function waitForGone(driver: Driver, id: string): Promise<void> {
  await waitForMockHubCondition(driver, id + ' to disappear', async (): Promise<boolean> => {
    try { return (await driver.findComponent(ON.id(id))) == null; }
    catch (error) { throw new Error('Could not check ' + id + ': ' + (error as Error).message); }
  });
}

async function input(driver: Driver, text: string): Promise<void> {
  try {
    const field = ON.id('chat.input').enabled(true);
    await (await requireComponent(driver, field, 'composer')).click();
    const editor = await requireComponent(driver, ON.id('chat.input').focused(true), 'focused composer');
    await editor.inputText(text, { paste: true, addition: false });
    // The empty busy composer has a Stop button with the very same ID as Send.
    await requireComponent(driver, ON.id('chat.input').text(text), 'entered draft');
  } catch (error) {
    throw new Error('Composer input failed: ' + (error as Error).message);
  }
}

async function send(driver: Driver, target: string, count: number): Promise<string> {
  try {
    await (await requireComponent(driver, ON.id('chat.send').enabled(true), 'Send')).click();
    await waitForMockHubCondition(driver, 'message receipt', async (): Promise<boolean> => {
      return Wire.rows(await mockHubGetJson('/mock/sent_to'), 'sent').length >= count;
    });
    const keyboard = await driver.findComponent(ON.id('chat.keyboard'));
    if (keyboard) await keyboard.click();
  } catch (error) {
    throw new Error('Send failed: ' + (error as Error).message);
  }
  const routes = Wire.rows(await mockHubGetJson('/mock/sent_to'), 'sent');
  const posts = Wire.rows(await mockHubGetJson('/mock/sent'), 'sent');
  expect(routes.length).assertEqual(count);
  expect(posts.length).assertEqual(count);
  const route = routes[count - 1], post = posts[count - 1];
  expect(Wire.text(route, 'machine_id') + '/' + Wire.text(route, 'session_id')).assertEqual(target);
  expect(Wire.text(post, 'client_msg_id').length > 0).assertTrue();
  expect(route['client_msg_id']).assertEqual(post['client_msg_id']);
  expect(route['text']).assertEqual(post['text']);
  return Wire.text(post, 'text');
}

async function queueFor(target: string): Promise<string[]> {
  const chats = Wire.rows(await mockHubGetJson('/api/v1/assistant'), 'conversations');
  const chat = chats.find((row: Record<string, Object>) =>
    Wire.text(row, 'machine_id') + '/' + Wire.text(row, 'session_id') === target);
  if (!chat || chat['state'] !== 'working' || chat['queued_relayed'] !== 1) throw new Error('Expected MOCK_PERSONA_QUEUE=1');
  return Wire.strings(chat, 'queued');
}

async function queueAndSteer(driver: Driver, target: string): Promise<void> {
  const seed = await queueFor(target);
  expect(seed.length).assertEqual(3);
  await launchMockHubAbility({ appearance: 'dark', language: 'zh-CN' });
  try {
    await requireComponent(driver, ON.id(TRANSCRIPT), TRANSCRIPT);
    await requireComponent(driver, ON.id('composer.queue.strip'), 'busy queue');
    await input(driver, FOLLOW_UP);
    expect(await send(driver, target, 1)).assertEqual(FOLLOW_UP);
    // Busy Assistant sends join the owner's queue ahead of the read-only relay.
    expect(JSON.stringify(await queueFor(target))).assertEqual(JSON.stringify([seed[0], seed[1], FOLLOW_UP, seed[2]]));
    await requireComponent(driver, ON.text('4 条排队中'), 'updated queue count'); // i18n-ignore
    await (await requireComponent(driver, ON.id('composer.queue.toggle'), 'queue toggle')).click();
    await requireComponent(driver, ON.text(FOLLOW_UP).within(ON.id('composer.queue.list')), 'queued follow-up');
    await requireComponent(driver, ON.text('立即发送'), 'localized Send now'); // i18n-ignore
    await captureMockHubShot(driver, 'w83_chat_queue_steer_dark');
    await (await requireComponent(driver, ON.id('composer.queue.send_now').enabled(true), 'Send now')).click();
    await waitForMockHubCondition(driver, 'owner queue drained', async (): Promise<boolean> => {
      return (await queueFor(target)).length === 1;
    });
    expect((await queueFor(target))[0]).assertEqual(seed[2]);
    await requireComponent(driver, ON.text('1 条排队中'), 'relay only'); // i18n-ignore
    await waitForGone(driver, 'composer.queue.send_now');
    const actions = Wire.strings(await mockHubGetJson('/mock/send_nows'), 'send_nows');
    expect(JSON.stringify(actions)).assertEqual(JSON.stringify([target]));
  } catch (error) {
    throw new Error('Queue and steer failed: ' + (error as Error).message);
  }
}

async function verifyReply(driver: Driver, target: string, statePath: string): Promise<void> {
  const itemsPath = '/api/v1/sessions/' + target + '/items';
  const history = Wire.rows(await mockHubGetJson(itemsPath), 'items');
  const last = history[history.length - 1];
  expect(last['role']).assertEqual('user');
  expect(forwardPrefix(Wire.text(last, 'text')).rest).assertEqual(QUESTION);
  const after = itemsPath + '?after_seq=' + String(Wire.number(last, 'seq'));
  // Hold the first complete Markdown block until it is visible. A final-only client must fail here.
  const stream = '/mock/say?stream=1&steps=2&ms=150&text=' + encodeURIComponent(MARKDOWN);
  await mockHubGetJson(statePath + 'working');
  await mockHubGetJson(stream + '&upto=' + String(HEADING.length + 3));
  try {
    await requireComponent(driver, ON.text(HEADING).within(ON.id(TRANSCRIPT)), 'streamed heading');
    expect((await driver.findComponent(ON.text(RESULT))) == null).assertTrue();
    expect(Wire.rows(await mockHubGetJson(after), 'items').length).assertEqual(0);
    await mockHubGetJson(stream);
    await waitForMockHubCondition(driver, 'committed Markdown reply', async (): Promise<boolean> => {
      const items = Wire.rows(await mockHubGetJson(after), 'items');
      return items.length === 1 && items[0]['role'] === 'assistant' && items[0]['text'] === MARKDOWN;
    });
    await requireComponent(driver, ON.text(RESULT).within(ON.id(TRANSCRIPT)), 'bold reply');
    await mockHubGetJson(statePath + 'idle');
    await waitForGone(driver, 'chat.stream.caret');
    const transcript = await requireComponent(driver, ON.id(TRANSCRIPT), TRANSCRIPT);
    const bounds = await transcript.getBounds();
    let bottom = bounds.top;
    for (const text of [QUESTION, HEADING, RESULT]) {
      const line = await requireComponent(driver, ON.text(text).within(ON.id(TRANSCRIPT)), text);
      const rect = await line.getBounds();
      expect(rect.left >= bounds.left && rect.right <= bounds.right && rect.right > rect.left).assertTrue();
      expect(rect.top >= bottom && rect.bottom > rect.top && rect.bottom <= bounds.bottom).assertTrue();
      bottom = rect.bottom;
    }
    for (const raw of ['## ' + HEADING, '**' + RESULT + '**']) {
      expect((await driver.findComponent(ON.text(raw, MatchPattern.CONTAINS).within(ON.id(TRANSCRIPT)))) == null).assertTrue();
    }
    await captureMockHubShot(driver, 'w83_chat_send_mention_light');
  } catch (error) {
    throw new Error('Streaming Markdown failed: ' + (error as Error).message);
  }
}

async function mentionAndSend(driver: Driver, target: string, statePath: string): Promise<void> {
  const leaders = Wire.rows(await mockHubGetJson('/api/v1/assistant/leaders'), 'leaders');
  const leader = leaders.find((row: Record<string, Object>) => row['name'] === DIRECTION);
  if (!leader) throw new Error('Expected MOCK_LEADERS=1');
  await mockHubGetJson(statePath + 'idle');
  await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
  try {
    await requireComponent(driver, ON.id(TRANSCRIPT), TRANSCRIPT);
    await requireComponent(driver, ON.text('1 queued'), 'English queue after relaunch');
    await input(driver, '@' + DIRECTION);
    await requireComponent(driver, ON.id('mention.menu.group.directions'), 'Directions');
    // Wait for the friendly name, not the provisional conversation title. TestKit may group the row's label.
    const rowId = 'mention.menu.row.0';
    await waitForMockHubCondition(driver, 'named direction', async (): Promise<boolean> => {
      try {
        const title = await driver.findComponent(ON.text(DIRECTION).within(ON.id(rowId)));
        if (title) return true;
        return !!(await driver.findComponent(ON.id(rowId).text('Directions, ' + DIRECTION, MatchPattern.STARTS_WITH)));
      } catch (error) { throw new Error('Direction lookup failed: ' + (error as Error).message); }
    });
    await (await requireComponent(driver, ON.id(rowId), 'direction row')).click();
    await requireComponent(driver, ON.id('chat.context.mention.0'), 'direction chip');
    await input(driver, QUESTION);
    // A Direction is a context source on the current chat, not a reroute to the leader.
    const parsed = forwardPrefix(await send(driver, target, 2));
    expect(parsed.rest).assertEqual(QUESTION);
    expect(parsed.entries.length).assertEqual(1);
    const source = parsed.entries[0];
    expect(source['kind']).assertEqual('context');
    expect(source['title']).assertEqual(DIRECTION);
    expect(source['direction_id']).assertEqual(leader['id']);
    expect(source['conversation_id']).assertEqual(leader['id']);
    expect(source['session_id']).assertEqual(leader['id']);
    expect(source['machine_id']).assertEqual(target.split('/')[0]);
    // History sources come from the echoed transcript item, not the optimistic draft.
    await requireComponent(driver, ON.id('chat.source.direction.0'), 'echoed direction source');
    await requireComponent(driver, ON.text(QUESTION).within(ON.id(TRANSCRIPT)), 'sent question');
  } catch (error) {
    throw new Error('Direction send failed: ' + (error as Error).message);
  }
  await verifyReply(driver, target, statePath);
}

export default function chatQueueSteerE2ETests(): void {
  describe('ChatQueueSteerE2E', (): void => {
    it('queues_and_steers_then_sends_a_direction_and_reads_streaming_markdown', 0, async (): Promise<void> => {
      await mockHubReset();
      const assistant = await mockHubGetJson('/api/v1/assistant');
      const mid = Wire.text(assistant, 'main_machine_id') || Wire.text(assistant, 'machine_id');
      const sid = Wire.text(assistant, 'main');
      const target = mid + '/' + sid;
      const statePath = '/mock/session_state?mid=' + encodeURIComponent(mid) + '&sid=' + encodeURIComponent(sid) + '&state=';
      try {
        const driver = Driver.create();
        await queueAndSteer(driver, target);
        await mentionAndSend(driver, target, statePath);
      } catch (error) {
        throw error as Error;
      }
    });
  });
}
