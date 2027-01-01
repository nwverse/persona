// Durable image payloads for recovery records whose words live in localStorage: in-flight outbox pictures and
// comment images attached to an unsent quote. The queue, failure tracking and IndexedDB store stay in the on-demand
// `payload-images-idb` chunk so pages without pending images keep them off the first screen.

export interface PayloadImage {
  mime: string;
  data: string;
  original_path?: string;
}

type Store = typeof import("./payload-images-idb");
let store: Store | undefined;
let loading: Promise<Store> | undefined;
let pending = Promise.resolve();
let failedLoad = false;

const load = () => (loading ??= import("./payload-images-idb").then(
  (m) => { failedLoad = false; return (store = m); },
  (err) => { loading = undefined; throw err; },
));

function track<T>(work: (m: Store) => Promise<T>, recordLoadFailure = false): Promise<T | undefined> {
  const run = load().then(work, () => {
    if (recordLoadFailure) failedLoad = true;
    return undefined;
  });
  pending = pending.then(() => run.then(() => {}, () => {}));
  return run;
}

export function savePayloadImages(namespace: string, id: string, images: readonly PayloadImage[]): Promise<void> {
  return track((m) => m.save(namespace, id, images), images.length > 0) as Promise<void>;
}

export function deletePayloadImages(namespace: string, id: string): Promise<void> {
  return track((m) => m.del(namespace, id)) as Promise<void>;
}

/** Reads after any queued write for the same record, so a flush followed by a reload observes the latest payload. */
export function readPayloadImages<T extends PayloadImage = PayloadImage>(namespace: string, id: string): Promise<T[] | undefined> {
  return track((m) => m.read<T>(namespace, id));
}

/** Deletes one exact namespace (a conversation's quote images), never a prefix shared by sibling conversations. */
export function deletePayloadImageNamespace(namespace: string): Promise<void> {
  return track((m) => m.delNs(namespace)) as Promise<void>;
}

/** Waits for every queued write and returns false when any record is still failed. */
export async function flushPayloadImages(): Promise<boolean> {
  for (let current = pending; ; current = pending) {
    await current;
    if (current === pending) break;
  }
  return store ? store.flush() : !failedLoad;
}

export function payloadImageWriteFailureCount(): number {
  return (store ? store.failures() : 0) + (failedLoad ? 1 : 0);
}

/** Credential changes drop every private image payload. Durable text/metadata may still recover as lost-image records. */
export function clearPayloadImages(): Promise<void> {
  failedLoad = false;
  return track((m) => m.clearAll()) as Promise<void>;
}

export function resetPayloadImagesForTests(): Promise<void> {
  failedLoad = false;
  return store || loading ? track((m) => m.reset()) as Promise<void> : Promise.resolve();
}
