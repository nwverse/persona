import { effectiveConversationPins } from '../core/ConversationPins';
import type { ConversationPin } from '../core/ConversationPins';
import {
  AllChatGroup,
  allAssistantChatGroups,
  assistantChatSource,
  orderedSidebarRecents,
  ScheduledChatOrigins,
  SidebarChats
} from './AssistantRecentChats';
import { ResourceRow, Wire } from './Wire';

function isAside(data: Record<string, Object>): boolean {
  return Wire.text(data, 'origin').trim() === 'aside';
}

/**
 * Unified 2-section sidebar projection (`Pinned` + `Recent`).
 * Omits any standalone Directions section (`directions = []`), merges all effective
 * pinned conversations (including legacy leaders) into `pinned`, and places all other
 * open conversations in `recent`.
 */
export function orthogonalSidebarChats(
  conversations: ResourceRow[],
  main: string,
  mainMachine: string,
  options: Record<string, Object>,
  history: ScheduledChatOrigins,
  group: string,
  manager: string,
  order: readonly string[] = [],
  runningIds?: ReadonlySet<string>,
  groupedIds?: ReadonlySet<string>,
  limit?: number
): SidebarChats {
  const result = new SidebarChats();
  const background = Wire.text(options, 'background_supervisor');
  const pinEntries = effectiveConversationPins(options, groupedIds);
  const pinnedById = new Map<string, ConversationPin>();
  for (const pin of pinEntries) pinnedById.set(pin.conversation_id, pin);
  const showScheduled = Wire.bool(options, 'recent_task_chats');
  const pinnedRows = new Map<string, ResourceRow>();
  for (const row of conversations) {
    const id = row.session || row.id;
    if (!id || (row.group && row.group !== group) || (row.manager && row.manager !== manager) ||
      (id === main && (!mainMachine || row.machine === mainMachine))) continue;
    const data = row.readData();
    if (Wire.bool(data, 'archived') || isAside(data)) continue;
    const pin = pinnedById.get(id);
    if (pin && id !== main && id !== background) {
      const existing = pinnedRows.get(id);
      if (!existing || (pin.machine_id && row.machine === pin.machine_id && existing.machine !== pin.machine_id)) {
        pinnedRows.set(id, row);
      }
      continue;
    }
    if (!showScheduled && (id === background || assistantChatSource(row, history) === 'task')) continue;
    result.recent.push(row);
  }
  for (const pin of pinEntries) {
    const row = pinnedRows.get(pin.conversation_id);
    if (row) {
      result.pinned.push(row);
      pinnedRows.delete(pin.conversation_id);
    }
  }
  result.recent = orderedSidebarRecents(result.recent, order, runningIds, limit);
  return result;
}

/**
 * All Chats filter groups without the retired standalone Directions filter chip.
 */
export function orthogonalAllAssistantChatGroups(
  conversations: ResourceRow[],
  main: string,
  mainMachine: string,
  group: string,
  manager: string,
  supportsOrigin: boolean,
  history: ScheduledChatOrigins,
  order: readonly string[] = []
): AllChatGroup[] {
  return allAssistantChatGroups(conversations, main, mainMachine, group, manager, supportsOrigin, history, order);
}
