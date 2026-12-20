import { InsightIntentEntry, InsightIntentEntryExecutor, insightIntent } from '@kit.AbilityKit';
import { tr } from '../../design/Strings';
import { XiaoYiRuntimeContext } from '../XiaoYiRuntimeContext';
import { PersonaActionResultEntity, errorIntentResult, okIntentResult } from './PersonaIntentEntities';

@InsightIntentEntry({
  intentName: 'ManageMeetingJoin',
  domain: 'ProductivityDomain',
  intentVersion: '1.0.0',
  displayName: 'Manage Meeting Join',
  displayDescription: 'Join or skip a scheduled Persona meeting when unlocked and recording is enabled',
  llmDescription: 'Join or skip a single scheduled meeting occurrence on the connected Persona Hub. Fails closed when the device is locked, when the recording module is disabled, or when the target meeting is ambiguous.',
  keywords: ['Join meeting', 'Skip meeting', '入会', '跳过会议', '会議に参加', '会議をスキップ'],
  abilityName: 'EntryAbility',
  executeMode: [insightIntent.ExecuteMode.UI_ABILITY_BACKGROUND],
  parameters: {
    type: 'object',
    properties: {
      action: { type: 'string', description: 'Action to perform: join or skip' },
      meetingId: { type: 'string', description: 'Optional calendar occurrence event_id' },
      bookingId: { type: 'string', description: 'Optional scheduled booking_id (required for skip)' },
      titleQuery: { type: 'string', description: 'Optional meeting title query when ID is omitted' }
    }
  },
  result: {
    type: 'object',
    properties: {
      entityId: { type: 'string' },
      summary: { type: 'string' },
      status: { type: 'string' },
      deepLinkUri: { type: 'string' }
    }
  }
})
export default class ManageMeetingJoinIntent extends InsightIntentEntryExecutor<PersonaActionResultEntity> {
  action: string = 'join';
  meetingId: string = '';
  bookingId: string = '';
  titleQuery: string = '';

  async onExecute(): Promise<insightIntent.IntentResult<PersonaActionResultEntity>> {
    const hub = XiaoYiRuntimeContext.openHub();
    try {
      const target = (this.meetingId || this.bookingId || this.titleQuery || '').trim();
      const result = await hub.manageMeetingJoin(this.action || 'join', target);
      const key = result.action === 'skip' ? 'xy2_meeting_skipped_receipt' : 'xy2_meeting_joined_receipt';
      const label = result.redacted || !result.title ? '' : result.title;
      const localized = tr(key).replace('{name}', label);
      const summary = localized === key
        ? (result.action === 'skip' ? 'Skipped meeting' + (label ? ': ' + label : '') : 'Joining meeting' + (label ? ': ' + label : ''))
        : localized;
      return okIntentResult(
        'meeting:' + result.meetingId,
        summary,
        'ok',
        result.deepLinkUri
      );
    } catch (error) {
      return errorIntentResult('meeting:error', error as Error, 'persona://open?dest=recording');
    } finally {
      await hub.close();
    }
  }
}
