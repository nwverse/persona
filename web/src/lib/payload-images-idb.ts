import { BASE } from "./base";
import type { PayloadImage } from "./payload-images";

interface ImageRecord {
  namespace: string;
  id: string;
  updatedAt: number;
  images: PayloadImage[];
}

const STORE = "images";
const DATABASE = `persona.payloadImages:${encodeURIComponent(BASE)}`;
let connection: Promise<IDBDatabase> | undefined;

function database(): Promise<IDBDatabase> {
  if (connection) return connection;
  const opening = new Promise<IDBDatabase>((resolve, reject) => {
    if (typeof indexedDB === "undefined") {
      reject(new Error("IndexedDB is unavailable"));
      return;
    }
    const request = indexedDB.open(DATABASE, 1);
    request.onupgradeneeded = () => {
      if (!request.result.objectStoreNames.contains(STORE)) request.result.createObjectStore(STORE, { keyPath: ["namespace", "id"] });
    };
    request.onerror = () => reject(request.error ?? new Error("Image payload database open failed"));
    request.onblocked = () => reject(new Error("Image payload database is blocked"));
    request.onsuccess = () => {
      const db = request.result;
      const invalidate = () => { if (connection === opening) connection = undefined; };
      // A schema change or unexpected close must not leave later writes aimed at a closed connection.
      db.onversionchange = () => { invalidate(); db.close(); };
      db.onclose = invalidate;
      resolve(db);
    };
  }).catch((error) => {
    if (connection === opening) connection = undefined;
    throw error;
  });
  connection = opening;
  return opening;
}

/** Resolve after the transaction commits, including readwrite durability. */
function transaction<T>(mode: IDBTransactionMode, work: (store: IDBObjectStore, done: (value: T) => void) => void): Promise<T> {
  return database().then((db) => new Promise<T>((resolve, reject) => {
    let value: T;
    let settled = false;
    let failed: unknown;
    const fail = (error: unknown) => {
      if (settled) return;
      settled = true;
      reject(error);
    };
    const tx = db.transaction(STORE, mode);
    tx.oncomplete = () => {
      if (settled) return;
      settled = true;
      resolve(value);
    };
    tx.onabort = () => fail(failed ?? tx.error ?? new Error("Image payload transaction aborted"));
    tx.onerror = () => fail(tx.error ?? new Error("Image payload transaction failed"));
    try {
      work(tx.objectStore(STORE), (result) => { value = result; });
    } catch (error) {
      failed = error;
      try { tx.abort(); } catch { /* already aborted */ }
      fail(error);
    }
  }));
}

export function get(namespace: string, id: string): Promise<ImageRecord | undefined> {
  return transaction("readonly", (store, done) => {
    const request = store.get([namespace, id]);
    request.onsuccess = () => done(request.result as ImageRecord | undefined);
  });
}

export function put(record: ImageRecord): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.put(record);
    request.onsuccess = () => done(undefined);
  });
}

export function remove(namespace: string, id: string): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.delete([namespace, id]);
    request.onsuccess = () => done(undefined);
  });
}

export function removeNamespace(namespace: string): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.openCursor();
    request.onsuccess = () => {
      const cursor = request.result;
      if (!cursor) { done(undefined); return; }
      if ((cursor.value as ImageRecord).namespace === namespace) cursor.delete();
      cursor.continue();
    };
  });
}

export function clear(): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.clear();
    request.onsuccess = () => done(undefined);
  });
}

export async function closeForTests(): Promise<void> {
  try {
    (await connection)?.close();
  } catch { /* no open database */ }
  connection = undefined;
}

const tails = new Map<string, Promise<void>>();
const failedRecords = new Map<string, unknown>();

function recordKey(namespace: string, id: string) {
  return JSON.stringify([namespace, id]);
}

function enqueue(namespace: string, id: string, write: () => Promise<void>, recordFailure = true): Promise<void> {
  const key = recordKey(namespace, id);
  const previous = tails.get(key) ?? Promise.resolve();
  const next = previous.catch(() => {}).then(async () => {
    await write();
    failedRecords.delete(key);
  }).catch((error) => {
    // Failed deletes do not block a reload: the record is no longer needed for recovery.
    if (recordFailure) failedRecords.set(key, error);
    else failedRecords.delete(key);
  });
  tails.set(key, next);
  void next.then(() => { if (tails.get(key) === next) tails.delete(key); });
  return next;
}

export function save(namespace: string, id: string, images: readonly PayloadImage[]): Promise<void> {
  if (!images.length) return del(namespace, id);
  return enqueue(namespace, id, () => put({ namespace, id, updatedAt: Date.now(), images: images.map((image) => ({ ...image })) }));
}

export function del(namespace: string, id: string): Promise<void> {
  failedRecords.delete(recordKey(namespace, id));
  return enqueue(namespace, id, () => remove(namespace, id), false);
}

export async function read<T extends PayloadImage = PayloadImage>(namespace: string, id: string): Promise<T[] | undefined> {
  const key = recordKey(namespace, id);
  const pending = tails.get(key);
  if (pending) await pending;
  try {
    const record = await get(namespace, id);
    return record?.images?.length ? record.images.map((image) => ({ ...image })) as T[] : undefined;
  } catch {
    return undefined;
  }
}

export async function delNs(namespace: string): Promise<void> {
  await flush();
  for (const key of [...failedRecords.keys()]) {
    try {
      const parsed: unknown = JSON.parse(key);
      if (Array.isArray(parsed) && parsed[0] === namespace) failedRecords.delete(key);
    } catch {
      // Ignore an unrecognised diagnostics key.
    }
  }
  try {
    await removeNamespace(namespace);
  } catch {
    // Storage may be unavailable; the record is already absent from this page's memory.
  }
}

export async function flush(): Promise<boolean> {
  await Promise.allSettled([...tails.values()]);
  return failedRecords.size === 0;
}

export function failures(): number {
  return failedRecords.size;
}

export async function clearAll(): Promise<void> {
  await flush();
  failedRecords.clear();
  try {
    await clear();
  } catch {
    // No database or blocked storage: there is nothing this call can remove.
  }
}

export async function reset(): Promise<void> {
  await flush();
  await closeForTests();
  tails.clear();
  failedRecords.clear();
}
