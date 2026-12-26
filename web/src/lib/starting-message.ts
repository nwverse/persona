// The first message of an Agent being started (views/StartingAgent.tsx), in the parts its page shows: the forwarded
// messages and other contexts in front of it, then the words. What goes out stays the wire text.
import { findLeadingContextBlocks } from "./compatibility";
import { parseUserText, type Context } from "./turns";

/** The contexts a message opens with, in order, and the words after them; a message with none is its words as typed. */
export function startingMessage(text: string): { blocks: Context[]; words: string } {
  if (!findLeadingContextBlocks(text).end) return { blocks: [], words: text };
  const { contexts, text: words } = parseUserText(text);
  return { blocks: contexts, words };
}

/** The context blocks a message opens with, as written; "" for none. */
export const messageLead = (text: string): string => text.slice(0, findLeadingContextBlocks(text).end);

/** What `text` says after `lead`: what a failed start offers to edit. */
export const afterLead = (text: string, lead: string): string =>
  lead && text.startsWith(lead) ? text.slice(lead.length).replace(/^\n{1,2}/, "") : text;

/** `words` behind `lead` again, as a forward is written (lib/context-xml.ts withContexts). */
export const withLead = (lead: string, words: string): string => (lead ? `${lead}\n\n${words}` : words);
