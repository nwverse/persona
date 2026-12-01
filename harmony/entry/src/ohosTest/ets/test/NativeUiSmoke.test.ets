import { abilityDelegatorRegistry, Component, Driver, MatchPattern, ON } from '@kit.TestKit';
import { describe, expect, it } from '@ohos/hypium';

async function dismissSystemDialogs(driver: Driver): Promise<void> {
  const labels = ['允许', '始终允许', 'Allow', '同意', 'Agree', '确定', 'OK', '知道了'];
  for (let round = 0; round < 3; round++) {
    let dismissed = false;
    for (const label of labels) {
      try {
        const button = await driver.findComponent(ON.text(label));
        if (button) {
          await button.click();
          await driver.delayMs(350);
          dismissed = true;
          break;
        }
      } catch (_) {}
    }
    if (!dismissed) break;
  }
}

async function waitForId(driver: Driver, id: string, timeoutMs: number = 8000): Promise<Component> {
  const found = await driver.waitForComponent(ON.id(id), timeoutMs);
  expect(found !== undefined && found !== null).assertTrue();
  return found;
}

async function waitOrScrollForId(driver: Driver, id: string, timeoutMs: number = 5000): Promise<Component> {
  try {
    const direct = await driver.waitForComponent(ON.id(id), timeoutMs);
    if (direct) return direct;
  } catch (_) {}
  try {
    const scrollers = await driver.findComponents(ON.type('Scroll'));
    if (Array.isArray(scrollers)) {
      for (const scroller of scrollers) {
        try {
          const hit = await scroller.scrollSearch(ON.id(id));
          if (hit) return hit;
        } catch (_) {}
      }
    }
  } catch (_) {}
  const fallback = await driver.waitForComponent(ON.id(id), 2000);
  expect(fallback !== undefined && fallback !== null).assertTrue();
  return fallback;
}

async function openQuickPaletteWithQuery(driver: Driver, query: string): Promise<void> {
  const trigger = await waitForId(driver, 'shell.quick.palette', 8000);
  await trigger.click();
  await waitForId(driver, 'quick.palette.sheet', 6000);
  const search = await waitForId(driver, 'quick.palette.search', 4000);
  if (query.length > 0) {
    await search.inputText(query);
    await driver.delayMs(250);
  }
}

export default function nativeUiSmokeTests(): void {
  describe('NativeUiSmoke', (): void => {
    it('launches_demo_and_exercises_core_flagship_ui_journeys', 0, async (): Promise<void> => {
      const driver = Driver.create();
      const delegator = abilityDelegatorRegistry.getAbilityDelegator();
      const args = abilityDelegatorRegistry.getArguments();

      await delegator.startAbility({
        bundleName: args.bundleName,
        moduleName: 'entry',
        abilityName: 'EntryAbility'
      });
      await driver.delayMs(1200);
      await dismissSystemDialogs(driver);

      // 1. Enter Demo mode if on welcome screen; otherwise verify shell is already active.
      let demoBtn: Component | undefined = undefined;
      try {
        demoBtn = await driver.waitForComponent(ON.id('welcome.demo'), 5000);
      } catch (_) {}
      if (demoBtn) {
        await demoBtn.click();
        await driver.delayMs(1000);
        await dismissSystemDialogs(driver);
      }
      await waitForId(driver, 'shell.quick.palette', 10000);

      // 2. Next-Message Suggestions on Main Demo conversation
      const suggestion0 = await waitOrScrollForId(driver, 'chat.suggestion.0', 8000);
      await suggestion0.click();
      await driver.delayMs(300);

      // 3. Quick Command Palette open + search + close
      await openQuickPaletteWithQuery(driver, '');
      const closePalette = await waitForId(driver, 'quick.palette.close', 4000);
      await closePalette.click();
      await driver.delayMs(350);

      // 4. Token Usage via Quick Command Palette
      await openQuickPaletteWithQuery(driver, 'Token');
      const usageItem = await waitForId(driver, 'quick.palette.item.action:open_token_usage', 5000);
      await usageItem.click();
      await waitForId(driver, 'token.usage.sheet', 6000);
      await waitForId(driver, 'token.usage.summary', 8000);
      const closeUsage = await waitForId(driver, 'token.usage.close', 4000);
      await closeUsage.click();
      await driver.delayMs(350);

      // 5. Starred Messages via Quick Command Palette
      await openQuickPaletteWithQuery(driver, 'Starred');
      const starredItem = await waitForId(driver, 'quick.palette.item.action:open_starred', 5000);
      await starredItem.click();
      await waitForId(driver, 'starred.sheet', 6000);
      await waitOrScrollForId(driver, 'starred.card.demo-star-1', 8000);
      const closeStarred = await waitForId(driver, 'starred.close', 4000);
      await closeStarred.click();
      await driver.delayMs(350);

      // 6. Plan Card controls in demo-agent-review ("Review release checks")
      await openQuickPaletteWithQuery(driver, 'Review release checks');
      const reviewAgent = await driver.waitForComponent(
        ON.id('quick.palette.item.agent:', MatchPattern.STARTS_WITH),
        5000
      );
      expect(reviewAgent !== undefined && reviewAgent !== null).assertTrue();
      await reviewAgent.click();
      await waitForId(driver, 'interaction.task.approve', 8000);
      await waitForId(driver, 'interaction.task.edits', 4000);

      // 7. Todos -> demo-todo-docs detail -> Stage bar & Decisions section
      await openQuickPaletteWithQuery(driver, 'Todos');
      const todosItem = await waitForId(driver, 'quick.palette.item.workspace:todos', 5000);
      await todosItem.click();
      const waitLine = await waitOrScrollForId(driver, 'todo.wait.line.demo-todo-docs', 8000);
      await waitLine.click();
      await waitForId(driver, 'todo.stage', 8000);
      await waitOrScrollForId(driver, 'todo.decisions.section', 8000);

      // 8. Knowledge Recordings -> demo-recording-notes -> Minutes
      await openQuickPaletteWithQuery(driver, 'Knowledge');
      const kbItem = await waitForId(driver, 'quick.palette.item.workspace:knowledge', 5000);
      await kbItem.click();
      const recordingsTab = await waitForId(driver, 'knowledge.kind.recordings', 8000);
      await recordingsTab.click();
      const recordingEntry = await waitOrScrollForId(driver, 'knowledge.entry.recordings.demo-recording-notes', 8000);
      await recordingEntry.click();
      await waitOrScrollForId(driver, 'knowledge.recording.minutes', 8000);
    });
  });
}
