import type { BusinessError } from '@kit.BasicServicesKit';
import { Component, Driver, MatchPattern, ON, On } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';
import { Wire } from '../../../main/ets/models/Wire';
import {
  captureMockHubShot, launchMockHubAbility, mockHubGetJson, mockHubReset, waitForMockHubCondition
} from './MockHubHarness';

const BOARD = 'core_tasks.root';
const REPORT = 'core_tasks.row.todo_demo_report';
const DETAIL = 'core_tasks.detail.scroll';
const REPOSITORIES = 'agents.list.repo';
const CHECKOUT = '/Users/me/code/weather';
const WORKSPACE = CHECKOUT + '/.worktrees/previous-report';
const MACHINE = '/api/v1/machines/macbook';
const TASK = '/api/v1/tasks/todo_demo_report';
const GATE = TASK + '/gates/blk_demo_prep';
const FILE = 'Sources/App/main.swift';

function selector(value: string, container: string, text: boolean): On {
  try {
    const target = text ? ON.text(value, MatchPattern.CONTAINS) : ON.id(value);
    return container ? target.within(ON.id(container)) : target;
  } catch (error) {
    throw new Error('Invalid selector for ' + value + ': ' + (error as Error).message);
  }
}

async function visible(driver: Driver, id: string, container: string = ''): Promise<boolean> {
  try {
    return !!(await driver.findComponent(selector(id, container, false)));
  } catch (error) {
    throw new Error('Cannot inspect ' + id + ': ' + (error as Error).message);
  }
}

// Only scroll the owning list. A sheet can leave another copy of a title on the board behind it.
async function find(driver: Driver, value: string, container: string = '', text: boolean = false,
  scroll: boolean = false, requireEnabled: boolean = false): Promise<Component> {
  let found: Component | undefined = undefined;
  await waitForMockHubCondition(driver, value + ' in ' + container, async (): Promise<boolean> => {
    try {
      const target = selector(value, container, text);
      found = await driver.findComponent(target);
      if (!found && scroll && container) {
        const list = await driver.findComponent(ON.id(container));
        if (list) {
          const bounds = await list.getBounds();
          const offset = Math.floor((bounds.bottom - bounds.top) / 4);
          if (offset > 0) found = await list.scrollSearch(target, true, Math.min(320, offset));
        }
      }
      return !!found && (!requireEnabled || await found.isEnabled());
    } catch (error) {
      // A virtual list may be replaced between the lookup and the scroll.
      if ((error as BusinessError).code === 17000004) return false;
      throw new Error('Cannot find ' + value + ': ' + (error as Error).message);
    }
  });
  if (!found) throw new Error('Missing ' + value);
  return found;
}

async function tap(driver: Driver, value: string, container: string = '', text: boolean = false,
  scroll: boolean = false): Promise<void> {
  try {
    const hit = await find(driver, value, container, text, scroll, true);
    await hit.click();
  } catch (error) {
    throw new Error('Cannot tap ' + value + ': ' + (error as Error).message);
  }
}

async function openSpace(driver: Driver, space: string): Promise<void> {
  await tap(driver, 'shell.quick.palette');
  const sheet = 'quick.palette.sheet';
  const search = await find(driver, 'quick.palette.search', sheet);
  try {
    await search.inputText(space, { paste: true, addition: false });
  } catch (error) {
    throw new Error('Palette input failed: ' + (error as Error).message);
  }
  await tap(driver, 'quick.palette.item.workspace:' + space, sheet);
  await waitForMockHubCondition(driver, 'palette dismissed', async (): Promise<boolean> => !await visible(driver, sheet));
}

async function probe(): Promise<Record<string, Object>> {
  try {
    return await mockHubGetJson('/mock/core-tasks-review');
  } catch (error) {
    throw new Error('Cannot read task review probe: ' + (error as Error).message);
  }
}

function matches(row: Record<string, Object>, method: string, path: string): boolean {
  return Wire.text(row, 'method') === method && Wire.text(row, 'path') === path;
}

async function checkBoard(driver: Driver): Promise<void> {
  await openSpace(driver, 'todos');
  const prep = 'core_tasks.row.todo_demo_prep';
  const release = 'core_tasks.row.todo_demo_release';
  await find(driver, 'Active', 'core_tasks.filter.active', true);
  await find(driver, 'Needs you', 'core_tasks.filter.needs_you', true);
  await find(driver, 'Closed', 'core_tasks.filter.closed', true);
  await find(driver, 'Organize the test data', prep, true);
  await find(driver, 'Idle', prep, true);
  await find(driver, 'Generate the report', REPORT, true);
  await find(driver, 'Waiting', REPORT, true);
  await find(driver, 'Blocked by Organize the test data', REPORT, true);
  await find(driver, 'Release check', release, true);
  await find(driver, 'Waiting for the deploy', release, true);
  await captureMockHubShot(driver, 'w87_core_tasks_board_light');
  await tap(driver, 'core_tasks.filter.needs_you', BOARD);
  await find(driver, 'Nothing needs you right now', BOARD, true);
  await tap(driver, 'core_tasks.filter.closed', BOARD);
  await find(driver, 'No closed Core Tasks', BOARD, true);
  await tap(driver, 'core_tasks.filter.active', BOARD);
  await find(driver, REPORT, BOARD);
}

async function checkDependency(driver: Driver): Promise<void> {
  await openSpace(driver, 'todos');
  await tap(driver, REPORT, BOARD);
  await find(driver, 'Generate the report', DETAIL, true);
  const prerequisite = 'core_tasks.detail.blocker.task.blk_demo_prep';
  await find(driver, prerequisite, DETAIL, false, true);
  await find(driver, 'Organize the test data', prerequisite, true);
  await tap(driver, prerequisite, 'core_tasks.detail.blocked_by');
  await find(driver, 'core_tasks.detail.blocks.task.todo_demo_report', DETAIL, false, true);
  await tap(driver, 'core_tasks.detail.blocks.task.todo_demo_report', 'core_tasks.detail.blocks');
  await find(driver, 'core_tasks.detail.blocker.remove.blk_demo_prep', DETAIL, false, true);
  const reads = Wire.rows(await probe(), 'requests');
  const prepIndex = reads.findIndex(row => matches(row, 'GET', '/api/v1/tasks/todo_demo_prep'));
  expect(prepIndex > 0 && reads.slice(0, prepIndex).some(row => matches(row, 'GET', TASK)) &&
    reads.slice(prepIndex + 1).some(row => matches(row, 'GET', TASK))).assertTrue();
  await tap(driver, 'core_tasks.detail.blocker.remove.blk_demo_prep', DETAIL);
  await waitForMockHubCondition(driver, 'gate removal and detail and board reloads', async (): Promise<boolean> => {
    const rows = Wire.rows(await probe(), 'requests');
    const writes = rows.filter(row => matches(row, 'DELETE', GATE));
    if (!writes.length) return false;
    expect(writes.length).assertEqual(1);
    expect(Wire.text(writes[0], 'manager')).assertEqual('assistant');
    expect(Wire.bool(writes[0], 'empty_object')).assertTrue();
    const after = rows.slice(rows.indexOf(writes[0]) + 1);
    return after.some(row => matches(row, 'GET', TASK)) && after.some(row => matches(row, 'GET', '/api/v1/tasks')) &&
      !await visible(driver, 'core_tasks.detail.blocked_by', DETAIL);
  });
  await find(driver, '空闲', DETAIL, true, true); // i18n-ignore: zh-CN idle badge
  const sheet = await visible(driver, 'core_tasks.detail.close');
  if (sheet) {
    await tap(driver, 'core_tasks.detail.close');
    await waitForMockHubCondition(driver, 'detail closed', async (): Promise<boolean> => !await visible(driver, DETAIL));
  }
  await find(driver, '空闲', REPORT, true); // i18n-ignore: refreshed zh-CN board row
  if (sheet) await tap(driver, REPORT, BOARD);
  await find(driver, 'Twelve hours of rain', DETAIL, true, true);
  await find(driver, '执行轮次：2', DETAIL, true, true); // i18n-ignore: zh-CN rounds summary
  await find(driver, 'core_tasks.detail.link.1', DETAIL, false, true);
  await find(driver, 'Review forecast changes', 'core_tasks.detail.link.0', true);
  await find(driver, 'Forecast report', 'core_tasks.detail.link.1', true);
  await tap(driver, 'core_tasks.detail.link.0', 'core_tasks.detail.link.group');
}

async function checkDiff(driver: Driver): Promise<void> {
  if (await visible(driver, 'core_tasks.detail.close')) await tap(driver, 'core_tasks.detail.close');
  await find(driver, 'chat.title.more');
  await find(driver, 'Twelve hours of rain', '', true);
  await tap(driver, 'chat.title.more');
  await tap(driver, 'workspace.mode.git');
  const files = 'session.git.files';
  await find(driver, 'main.swift', files, true, true);
  await find(driver, 'README.md', files, true, true);
  await tap(driver, 'session.git.' + FILE, files, false, true);
  const patch = 'session.git.patch';
  await find(driver, '@@ -1,3 +1,4 @@', patch, true);
  await find(driver, 'print("Weather: sunny")', patch, true);
  await find(driver, 'let city = CommandLine.arguments.dropFirst()', patch, true);
  const rows = Wire.rows(await probe(), 'requests');
  expect(rows.some(row => {
    const query = Wire.object(row, 'query');
    return matches(row, 'GET', MACHINE + '/git/diff') && Wire.strings(query, 'cwd')[0] === CHECKOUT &&
      Wire.strings(query, 'path')[0] === FILE && Wire.strings(query, 'staged')[0] === '0';
  })).assertTrue();
  await captureMockHubShot(driver, 'w87_core_tasks_detail_review_dark');
}

async function checkReclaim(driver: Driver): Promise<void> {
  await openSpace(driver, 'agents');
  if (!await visible(driver, REPOSITORIES)) {
    await tap(driver, 'agents.grouping.quick');
    await tap(driver, 'agents.grouping.repo');
  }
  await tap(driver, 'Workspace cleanup on MacBook', REPOSITORIES, true, true);
  await find(driver, WORKSPACE, REPOSITORIES, true, true);
  await find(driver, 'Ready to reclaim', REPOSITORIES, true, true);
  await tap(driver, 'Review cleanup', REPOSITORIES, true, true);
  await find(driver, 'Reclaim the workspace at ' + WORKSPACE + '?', REPOSITORIES, true, true);
  const reclaim = MACHINE + '/storage/reclaim';
  const inventory = MACHINE + '/storage/git';
  const preview = await probe();
  const issued = Wire.text(preview, 'preview');
  expect(issued.length > 0).assertTrue();
  const before = Wire.rows(preview, 'requests');
  const previews = before.filter(row => matches(row, 'POST', reclaim));
  expect(previews.length).assertEqual(1);
  expect(before.some(row => matches(row, 'GET', inventory))).assertTrue();
  expect(Wire.bool(Wire.object(previews[0], 'body'), 'dry_run')).assertTrue();
  await tap(driver, 'Reclaim workspace', REPOSITORIES, true, true);
  await find(driver, 'Removal of ' + WORKSPACE + ' confirmed', REPOSITORIES, true, true);
  await find(driver, 'There are no managed workspaces on this computer.', REPOSITORIES, true, true);
  const after = Wire.rows(await probe(), 'requests').slice(before.length);
  const confirmations = after.filter(row => matches(row, 'POST', reclaim));
  expect(confirmations.length).assertEqual(1);
  const body = Wire.object(confirmations[0], 'body');
  expect(Wire.bool(body, 'confirm')).assertTrue();
  const selections = Wire.rows(body, 'selections');
  expect(selections.length).assertEqual(1);
  expect(Wire.text(selections[0], 'resource_id')).assertEqual('87'.repeat(32));
  expect(Wire.text(selections[0], 'preview_token') === issued).assertTrue();
  expect(after.slice(after.indexOf(confirmations[0]) + 1).some(row => matches(row, 'GET', inventory))).assertTrue();
}

export default function coreTasksBoardReviewE2ETests(): void {
  describe('CoreTasksBoardReviewE2E', (): void => {
    it('reviews_the_report_dependency_and_reclaims_the_previewed_workspace', 0, async (): Promise<void> => {
      try {
        const driver = Driver.create();
        await mockHubReset();
        await probe();
        await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
        await checkBoard(driver);
        await launchMockHubAbility({ appearance: 'dark', language: 'zh-CN' });
        await waitForMockHubCondition(driver, 'light board retired', async (): Promise<boolean> => !await visible(driver, BOARD));
        await checkDependency(driver);
        await checkDiff(driver);
        // Re-enter the Assistant without resetting the Hub or relying on the depth of the Git sheet stack.
        await launchMockHubAbility({ appearance: 'light', language: 'en-US' });
        await waitForMockHubCondition(driver, 'dark diff retired', async (): Promise<boolean> => !await visible(driver, 'session.git.patch'));
        await checkReclaim(driver);
      } catch (error) {
        throw new Error('Core Tasks live flow failed: ' + (error as Error).message);
      }
    });
  });
}
