import { RemoteNotificationExtensionAbility, pushCommon } from '@kit.PushKit';
import { parsePushPayload } from '../platform/NativePushKit';

/**
 * Lightweight child-process extension for Push Kit remote notifications.
 * Strictly obeys Push Kit RemoteNotificationExtensionAbility constraints:
 * finishes well within 10s and never calls notification, widget, window, or live-view APIs.
 */
export default class PersonaRemoteNotificationAbility extends RemoteNotificationExtensionAbility {
  async onReceiveMessage(
    remoteNotificationInfo: pushCommon.RemoteNotificationInfo
  ): Promise<pushCommon.RemoteNotificationContent> {
    const parsed = parsePushPayload('DEFAULT', remoteNotificationInfo);
    const title = parsed.title || 'Persona';
    const text = parsed.body || 'Open Persona for the latest update.';
    const params: Record<string, Object> = {};
    if (parsed.profile) params['profile'] = parsed.profile;
    if (parsed.manager) params['manager'] = parsed.manager;
    if (parsed.machine) params['machine'] = parsed.machine;
    if (parsed.session) params['session'] = parsed.session;
    const content: pushCommon.RemoteNotificationContent = {
      title: title.slice(0, 120),
      text: text.slice(0, 256),
      wantAgent: {
        abilityName: 'EntryAbility',
        parameters: params
      }
    };
    return content;
  }

  onDestroy(): void {
    // No persistent resources held in the lightweight child process.
  }
}
