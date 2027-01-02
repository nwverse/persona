import { BackgroundProjection, projectionText } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { TranscriptItem } from './Domain.ts';

const notices = new BackgroundProjection(8);

export function bindInjectedCore(worker: ProjectionWorker | undefined): void { notices.bind(worker); }
export function clearInjectedCore(): void { notices.clear(); }

// Only unmarked, complete text. An app/client message ID, peer sender, wake, structured source,
// injection, clipped body or future delivery field must defeat even a hit for the very same text.
const fields: readonly string[] = ['id', 'seq', 'ts', 'kind', 'role', 'text', 'text_lang'];
function legacyText(item: TranscriptItem): string {
  if (Object.getPrototypeOf(item) !== Object.prototype) return '';
  const text: Object = Object.getOwnPropertyDescriptor(item, 'text')?.value;
  if (typeof text !== 'string' || text.length > 8192 ||
    !(text.startsWith('<persona-context kind="message-source"') || text.startsWith('🔔 ') || text.startsWith('⏰ '))) return '';
  if (Object.getOwnPropertyDescriptor(item, 'kind')?.value !== 'text' ||
    Object.getOwnPropertyDescriptor(item, 'role')?.value !== 'user' || !projectionText(text, 8192)) return '';
  for (const key of Object.getOwnPropertyNames(item)) if (!fields.includes(key)) return '';
  return text;
}

// Accept only a single old, non-owner source block. Never strip a sentinel, parse arbitrary
// metadata, or promote a bare template that the local reader treated as the user's words.
const envelope = /^<persona-context kind="message-source"(?: title="")?>\s*\{"kind":"(notice|patrol|followup)"(?:,"title":"[^"\\<>\u0000-\u001F]*")?(?:,"push":"asked")?\}\s*<\/persona-context>\s*/;
// i18n-ignore: exact legacy protocol templates and wire lines, not display strings.
const taskHeader = /^🔔 任务「(.+)」(做完了|在等用户|被模型服务出错打断了|没开起来)(?:（(.+)）)?$/u;
const taskStates: Record<string, string> = { '做完了': 'done', '在等用户': 'needs', '被模型服务出错打断了': 'interrupted', '没开起来': 'failed' };
const taskLines: Record<string, string> = { 'done': '做完了', 'needs': '在等你', 'interrupted': '被打断了', 'failed': '没开起来' };
const runHeader = /^⏰ (.+)（(你之前安排的跟进|定时任务(?:，每 [^）]+)?)）$/u;

// isAgentInput consumes one bit. Still require the entire legacy notice, including the
// canonical wire line and optional machine/detail, to agree before reusing that bit.
function expectedNotice(text: string, local: boolean): string {
  const prefix = envelope.exec(text);
  if (!!prefix !== local) return '';
  const body = text.slice(prefix ? prefix[0].length : 0).trimEnd();
  const split = body.indexOf('\n');
  const head = split < 0 ? body : body.slice(0, split);
  if (head.length > 512 || /[\u0085\uFEFF]/.test(body)) return '';
  const rest = split < 0 ? '' : body.slice(split + 1);
  // i18n-ignore: legacy hub notification grammar.
  if (head.startsWith('🔔 任务「')) {
    const task = taskHeader.exec(head);
    if (!task || !rest.includes('这是 Persona 的任务通知')) return local ? '' : 'null';
    if (prefix?.[1] !== 'notice') return '';
    const state = taskStates[task[2]];
    const out: Record<string, string> = { 'kind': 'task_notice', 'state': state, 'title': task[1] };
    if (task[3]) out['machine'] = task[3];
    out['line'] = '任务「' + task[1] + '」' + taskLines[state];
    return JSON.stringify(out);
  }
  if (!head.startsWith('⏰ ')) return '';
  const run = runHeader.exec(head);
  if (!run) return local ? '' : 'null';
  const state = run[2] === '你之前安排的跟进' ? 'once' : run[2] === '定时任务' ? 'daily' : 'interval';
  if (prefix?.[1] !== (state === 'once' ? 'followup' : 'patrol')) return '';
  const line = state === 'once' ? '跟进「' + run[1] + '」到时间了' : '定时任务「' + run[1] + '」开始运行';
  const out: Record<string, string> = { 'kind': 'followup', 'state': state, 'title': run[1], 'line': line };
  const separator = body.indexOf('\n\n');
  let detail = separator < 0 ? '' : body.slice(separator + 2).trim();
  const hint = detail.lastIndexOf('\n\n（知识库');
  if (hint >= 0) detail = detail.slice(0, hint).trim();
  else if (detail.startsWith('（知识库')) detail = '';
  if (detail) out['detail'] = detail;
  return JSON.stringify(out);
}

export function projectedLegacyInput(item: TranscriptItem, pureTS: () => boolean): boolean {
  if (!notices.enabled) return pureTS();
  let text: string;
  try { text = legacyText(item); } catch (_) { return pureTS(); }
  if (!text) return pureTS();
  const hit = notices.cached(text);
  if (hit) return hit !== 'null';
  const local = pureTS();
  if (notices.canSubmit) {
    const expected = expectedNotice(text, local);
    if (expected) {
      const request: Record<string, string> = { 'text': text };
      notices.read(JSON.stringify(request), expected, text);
    }
  }
  return local;
}
