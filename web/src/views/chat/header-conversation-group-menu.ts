import { conversationGroupMenuItems } from "../ConversationRowMenu";

export { groupHoldText } from "../../lib/conversation-group-hold";

// The header already has a parent row. Inline Move to group and keep its single New group action.
export function headerGroupItems(...args: Parameters<typeof conversationGroupMenuItems>) {
  const items = conversationGroupMenuItems(...args);
  const move = items.find(item => item.key === "group-move");
  if (!Array.isArray(move?.children)) return items;
  return [...move.children, ...items.filter(item => item.key === "group-out")];
}
