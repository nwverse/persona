import { BackgroundProjection, projectionText } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { ExtensionOpenTarget } from './ExtensionLinks.ts';

const pages = new BackgroundProjection(8);

export function bindDeepLinksCore(worker: ProjectionWorker | undefined): void { pages.bind(worker); }
export function clearDeepLinksCore(): void { pages.clear(); }

interface SessionPage { page: 'session'; machine: string; session: string; }
interface TodoPage { page: 'todo'; id: string; }
interface ParsedPage { page: SessionPage | TodoPage; }

function sharedSegment(value: string): boolean {
  // The extension reader decodes once; the page reader also checks nested escapes and C1 controls.
  return !!value.trim() && !/[%\u0080-\u009F]/.test(value);
}

// The extension's task host names a To-do page. It is not a task action, a /widget or /liveview
// route, a composer handoff or a web link. Only the extension parser can admit a new URL.
export function projectedExtensionTarget(raw: string, pureTS: () => ExtensionOpenTarget | undefined): ExtensionOpenTarget | undefined {
  if (!pages.enabled || !projectionText(raw, 4096) || !/^persona:\/\/(session|task)\//.test(raw) ||
    /[?#\s\\\u0000-\u001F\u007F-\u009F]/.test(raw)) return pureTS();
  const hit = pages.cached(raw);
  if (hit) {
    const page = (JSON.parse(hit) as ParsedPage).page;
    return page.page === 'session' ? { kind: 'session', machine: page.machine, session: page.session } :
      { kind: 'task', id: page.id };
  }
  const local = pureTS();
  if (!local || !pages.canSubmit) return local;
  let expected: ParsedPage;
  if (local.kind === 'session') {
    if (!sharedSegment(local.machine) || !sharedSegment(local.session)) return local;
    expected = { page: { page: 'session', machine: local.machine, session: local.session } };
  } else {
    if (!sharedSegment(local.id)) return local;
    expected = { page: { page: 'todo', id: local.id } };
  }
  const request: Record<string, Object> = { 'operation': 'parse', 'url': raw, 'hubs': [] };
  pages.read(JSON.stringify(request), JSON.stringify(expected), raw);
  return local;
}
