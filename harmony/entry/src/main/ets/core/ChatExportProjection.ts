import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectChatExportOrFallback } from './CoreProjections.ts';
import { stripHubUrlCredentialsInText } from './HubUrlScrub.ts';
import type { ChatExportMessageInput, ChatExportResult } from './ChatExport.ts';

const documents = new BackgroundProjection();
const separator = '\n\n---\n\n';

export function bindChatExportCore(worker: ProjectionWorker | undefined): void { documents.bind(worker); }
export function clearChatExportCore(): void { documents.clear(); }

interface ExportStyle {
  header: string;
  title: string;
  userSpeaker: string;
  assistantSpeaker: string;
  includeTimestamps: boolean;
  includeWorkSteps: boolean;
  limit: number;
}

// The sheet exports already flattened text, not tool envelopes. Only send the visible, scrubbed
// transcript. Never transfer hidden work, real message IDs, computer names or other message fields.
function transcript(messages: readonly ChatExportMessageInput[], style: ExportStyle,
  stamp: (ms: number | undefined) => string): Record<string, string>[] | undefined {
  const items: Record<string, string>[] = [];
  let remaining = 32768;
  for (const message of messages) {
    if (message.role === 'work' && !style.includeWorkSteps) continue;
    if ((message.role !== 'user' && message.role !== 'assistant') || message.speaker || typeof message.text !== 'string') return undefined;
    remaining -= message.text.length;
    if (remaining < 0) return undefined;
    const text = stripHubUrlCredentialsInText(message.text).replace(/\r\n?/g, '\n').trim();
    if (!text) continue;
    // The native writer coalesces adjacent assistant items. The sheet does not.
    if (message.role === 'assistant' && items.length && items[items.length - 1]['role'] === 'assistant') return undefined;
    items.push({ 'id': String(items.length), 'role': message.role, 'kind': 'text', 'text': text,
      'ts': style.includeTimestamps ? stamp(message.at) : '' });
  }
  return items;
}

function nativeHeader(style: ExportStyle): string {
  return `# ${style.title}\n\n- Agent: ${style.assistantSpeaker}\n\n`;
}

function render(document: string, style: ExportStyle, count: number): ChatExportResult | undefined {
  const prefix = nativeHeader(style);
  if (typeof document !== 'string' || !document.startsWith(prefix + '## ') || !document.endsWith('\n')) return undefined;
  const sections = document.slice(prefix.length, -1).split('\n\n## ');
  if (sections.length !== count) return undefined;
  return { markdown: style.header + separator + sections.join(separator + '## '),
    messageCount: count, workStepCount: 0, truncatedCount: 0 };
}

export function projectedChatExport(messages: readonly ChatExportMessageInput[], style: ExportStyle,
  stamp: (ms: number | undefined) => string, pureTS: () => ChatExportResult): ChatExportResult {
  if (!documents.enabled || !messages.length || messages.length > 128 || !Number.isSafeInteger(style.limit) ||
    style.limit < 1 || style.header.length > 2048 || style.userSpeaker.length > 128 || style.assistantSpeaker.length > 128) return pureTS();
  const items = transcript(messages, style, stamp);
  if (!items || !items.length) return pureTS();
  const meta: Record<string, string> = { 'title': style.title, 'agent': style.assistantSpeaker };
  const words: Record<string, string> = { 'you': style.userSpeaker, 'agent': 'Agent', 'persona': '', 'from': '',
    'computer': '', 'folder': '', 'exported': '', 'thinking': '', 'input': '', 'result': '', 'error': '',
    'image': '', 'visualization': '', 'cut': '', 'cutUnknown': '', 'partial': '' };
  const request: Record<string, Object> = { 'meta': meta, 'words': words, 'time': 'formatted', 'items': items,
    'work': false, 'partial': false };
  const input = JSON.stringify(request);
  // Truncation belongs to the sheet. A smaller limit must never hit a previous untruncated answer.
  const key = String(style.limit) + ':' + input;
  if (key.length > 65536) return pureTS();
  return projectChatExportOrFallback(key, (raw: string) => render(JSON.parse(raw) as string, style, items.length),
    (): ChatExportResult => {
      const local = pureTS();
      if (!documents.canSubmit || local.truncatedCount || local.workStepCount || local.messageCount !== items.length ||
        local.markdown.length > 65536) return local;
      // The two exporters use different headers and separators. Require a lossless round trip AND
      // byte-for-byte native equality. Ambiguous headings, fence repairs and recovery text stay local.
      const sections = local.markdown.slice(style.header.length + separator.length).split(separator);
      if (sections.length !== items.length) return local;
      const expected = nativeHeader(style) + sections.join('\n\n') + '\n';
      if (render(expected, style, items.length)?.markdown === local.markdown) documents.read(input, JSON.stringify(expected), key);
      return local;
    }, documents);
}
