import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { TurnChangedFile, TurnChangeSet } from './WorkPresentation.ts';

const fold = new BackgroundProjection();
const maxItems = 128;

export function bindFoldChangesCore(worker: ProjectionWorker | undefined): void {
  fold.bind(worker);
}

export function clearFoldChangesCore(): void {
  fold.clear();
}

interface Change {
  path: string;
  add: number;
  del: number;
  exact: boolean;
}

interface Changes {
  changes: Change[];
}

/** One synchronous read. Only ordinal file/call IDs and line structure enter the disposable cache.
 * Paths are already resolved by the caller: two different spellings must not be joined by path.Clean. */
export class FoldChangeRun {
  private readonly items: Record<string, Object>[] = [];
  private readonly files = new Map<string, number>();
  private readonly paths: string[] = [];
  private readonly created: boolean[] = [];
  private readonly calls = new Set<string>();
  private remaining: number = 16384;
  private lines: number = 1024;

  static start(length: number): FoldChangeRun | undefined {
    return fold.enabled && length > 0 && length <= maxItems ? new FoldChangeRun() : undefined;
  }

  // Empty text contributes zero lines; a terminal LF on nonempty text adds one empty line in TS.
  // Number equal lines alike so Rust can diff them without retaining source text or terminal newlines.
  private tokens(text: string, ids: Map<string, number>): string {
    if (!text) return '';
    const lines = text.split('\n');
    this.lines -= lines.length;
    if (this.lines < 0) return '';
    return lines.map((line: string): string => {
      if (!ids.has(line)) ids.set(line, ids.size);
      return String(ids.get(line));
    }).join('\n');
  }

  private edit(input: Record<string, Object>): Record<string, Object> | undefined {
    const before = input['old_string'], after = input['new_string'];
    const oldText = typeof before === 'string' ? before : '';
    const newText = typeof after === 'string' ? after : '';
    this.remaining -= oldText.length + newText.length;
    if (this.remaining < 0 || (!oldText && !newText) || input['diff']) return undefined;
    const ids = new Map<string, number>();
    return { 'old_string': this.tokens(oldText, ids), 'new_string': this.tokens(newText, ids) };
  }

  private toolArguments(base: string, input: Record<string, Object>): Record<string, Object> | undefined {
    if (base === 'Write') {
      const content = input['content'];
      if (typeof content !== 'string' || !content || content.length > this.remaining) return undefined;
      this.remaining -= content.length;
      return { 'content': this.tokens(content, new Map<string, number>()) };
    }
    if (base === 'MultiEdit') {
      const edits = input['edits'];
      if (!Array.isArray(edits) || !edits.length || edits.length > maxItems) return undefined;
      const parts: Record<string, Object>[] = [];
      for (const item of edits) {
        if (!item || typeof item !== 'object' || Array.isArray(item)) return undefined;
        const part = this.edit(item as Record<string, Object>);
        if (!part || this.lines < 0) return undefined;
        parts.push(part);
      }
      return { 'edits': parts };
    }
    if (base !== 'Edit') return undefined;
    const diff = input['diff'];
    if (typeof diff !== 'string' || !diff) return this.edit(input);
    if (diff.length > this.remaining || !diff.includes('@@')) return undefined;
    this.remaining -= diff.length;
    const lines = diff.replace(/\r\n?/g, '\n').split('\n');
    this.lines -= lines.length;
    if (this.lines < 0 || !lines.some(line => line.startsWith('@@'))) return undefined;
    const markers = ['diff --git', '@@', '+++', '---', '+', '-'];
    return { 'diff': lines.map(line => markers.find(prefix => line.startsWith(prefix)) ?? ' ').join('\n') };
  }

  add(id: string, base: string, path: string, input: Record<string, Object>): boolean {
    if (!id || id.length > 256 || this.calls.has(id) || !path || path.length > 1024) return false;
    const args = this.toolArguments(base, input);
    if (!args || this.lines < 0) return false;
    if (!this.files.has(path)) {
      this.files.set(path, this.paths.length);
      this.paths.push(path);
      this.created.push(base === 'Write');
    }
    args['file_path'] = String(this.files.get(path));
    const key = String(this.calls.size);
    this.calls.add(id);
    this.items.push({ 'kind': 'tool_use', 'tool_use_id': key, 'tool_name': base, 'tool_input': args });
    this.items.push({ 'kind': 'tool_result', 'tool_use_id': key });
    return true;
  }

  /** A cold read is also an independent oracle. Rust uses a line diff, TS removes a common prefix and
   * suffix. Even a well-shaped native answer must agree byte for byte before it can replace the fold. */
  read(fallback: () => TurnChangeSet | undefined, display: (path: string) => string): TurnChangeSet | undefined {
    if (!this.paths.length) return fallback();
    const request: Record<string, Object> = { 'items': this.items };
    const input = JSON.stringify(request);
    const cached = fold.cached(input);
    if (!cached) {
      const local = fallback();
      if (local && local.files.length === this.paths.length && local.files.every((file, i) =>
        file.path === this.paths[i] && file.created === this.created[i])) {
        const expected: Changes = { changes: local.files.map((file, i): Change => ({
          path: String(i), add: file.additions, del: file.deletions, exact: file.exact
        })) };
        fold.read(input, JSON.stringify(expected));
      }
      return local;
    }
    // Only the exact JSON above is admitted. Restore this call's paths and the first operation's creation flag.
    try {
      const result = JSON.parse(cached) as Changes;
      if (!Array.isArray(result.changes) || result.changes.length !== this.paths.length) return fallback();
      const files: TurnChangedFile[] = [];
      let additions = 0, deletions = 0, exact = true;
      for (const change of result.changes) {
        const index = files.length;
        if (change.path !== String(index) || !Number.isSafeInteger(change.add) || change.add < 0 ||
          !Number.isSafeInteger(change.del) || change.del < 0 || typeof change.exact !== 'boolean') return fallback();
        const path = this.paths[index];
        files.push({ path, shown: display(path), additions: change.add, deletions: change.del,
          exact: change.exact, created: this.created[index] });
        additions += change.add;
        deletions += change.del;
        exact = exact && change.exact;
      }
      return { files, totalAdditions: additions, totalDeletions: deletions, exact: exact && (additions > 0 || deletions > 0) };
    } catch (_) {
      return fallback();
    }
  }
}
