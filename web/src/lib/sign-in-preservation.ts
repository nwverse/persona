// A sign-in layer can expire while the page holds words, attachments or an in-flight send. Reloading immediately is
// safe only when none of that work exists. Owners register a synchronous flush and tell us whether they still hold
// something that must survive; the API's sign-in reload asks here before touching the document. When work remains we
// keep the page alive and show a persistent notice instead. The notice's explicit sign-in action awaits pending disk
// writes and then reloads, so a slow image write cannot lose the payload either.

export interface SignInPreserver {
  /** Persist what can be written synchronously. Called before the reload decision. */
  flush?: () => void;
  /** Whether this owner still has unsent work after its synchronous flush. */
  hasWork: () => boolean;
  /** Asynchronous durability work started by `flush` (for example an IndexedDB image write). */
  pending?: () => Promise<unknown> | undefined;
}

export interface SignInPreservationState {
  required: boolean;
  saving: boolean;
}

const preservers = new Set<SignInPreserver>();
const listeners = new Set<() => void>();
let snapshot: SignInPreservationState = { required: false, saving: false };
let generation = 0;

function publish(next: SignInPreservationState) {
  if (snapshot.required === next.required && snapshot.saving === next.saving) return;
  snapshot = next;
  listeners.forEach((listener) => listener());
}

export function registerSignInPreserver(preserver: SignInPreserver): () => void {
  preservers.add(preserver);
  return () => { preservers.delete(preserver); };
}

export function subscribeSignInPreservation(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function signInPreservationState(): SignInPreservationState {
  return snapshot;
}

export function dismissSignInRequired(): void {
  publish({ required: false, saving: false });
}

/** A successful hub request or a recovered socket can clear the notice without a reload. */
export function noteSignInRecovered(): void {
  dismissSignInRequired();
}

function flushAll(): { work: boolean; pending: Promise<unknown>[] } {
  const all = [...preservers];
  let flushFailed = false;
  // Flush every owner first: one owner's synchronous write (for example the composer saving its debounced text) can
  // become another owner's stored-work signal.
  for (const preserver of all) {
    try {
      preserver.flush?.();
    } catch {
      // A broken storage path is a reason not to reload, not to lose the in-memory payload.
      flushFailed = true;
    }
  }
  let work = flushFailed;
  const pending: Promise<unknown>[] = [];
  for (const preserver of all) {
    try {
      if (preserver.hasWork()) work = true;
    } catch {
      work = true;
    }
    try {
      const write = preserver.pending?.();
      if (write) pending.push(write);
    } catch {
      work = true;
    }
  }
  return { work, pending };
}

/** Flushes every owner and returns true only when an immediate document reload cannot lose local work. */
export function preserveForSignInReload(): boolean {
  const { work, pending } = flushAll();
  if (!work) return true;
  const epoch = ++generation;
  publish({ required: true, saving: pending.length > 0 });
  if (pending.length) {
    void Promise.allSettled(pending).then(() => {
      if (epoch === generation) publish({ required: true, saving: false });
    });
  }
  return false;
}

/** For the notice's explicit action: finish durable writes before the caller reloads. */
export async function finishSignInPreservation(): Promise<void> {
  const { pending } = flushAll();
  if (pending.length) await Promise.allSettled(pending);
  publish({ required: true, saving: false });
}

/** Test isolation: remove registrations started by a module's previous test environment. */
export function resetSignInPreservationForTests(): void {
  preservers.clear();
  generation++;
  snapshot = { required: false, saving: false };
  listeners.clear();
}
