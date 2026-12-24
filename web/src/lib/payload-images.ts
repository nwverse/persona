// Durable image payloads for recovery records whose words live in localStorage: in-flight outbox pictures and
// comment images attached to an unsent quote. localStorage deliberately keeps only the image count; this small
// IndexedDB store keeps the base64 pictures across a real document reload. Every record is deleted with the message
// or quote it belongs to. A failed write is remembered and reported to sign-in preservation so an explicit reload
// cannot silently discard the only durable copy.

import { BASE } from "./base";

export interface PayloadImage {
  mime: string;
  data: string;
}

interface ImageRecord {
  namespace: string;
  id: string;
  updatedAt: number;
  images: PayloadImage[];
}

const STORE = "images";
const DATABASE = `persona.payloadImages:${encodeURIComponent(BASE)}`;
let connection: Promise<IDBDatabase> | undefined;
const tails = new Map<string, Promise<void>>();
const failedRecords = new Map<string, unknown>();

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
      // A later schema change or an unexpected close must not leave every later write aimed at a dead connection.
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

/** Resolves only after the transaction commits (including readwrite durability), never at request.onsuccess. */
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

export function savePayloadImages(namespace: string, id: string, images: readonly PayloadImage[]): Promise<void> {
  if (!images.length) return deletePayloadImages(namespace, id);
  return enqueue(namespace, id, async () => {
    const record: ImageRecord = {
      namespace,
      id,
      updatedAt: Date.now(),
      images: images.map((image) => ({ ...image })),
    };
    await transaction("readwrite", (store, done) => {
      const request = store.put(record);
      request.onsuccess = () => done(undefined);
    });
  });
}

async function deletePayloadImagesNow(namespace: string, id: string): Promise<void> {
  await transaction("readwrite", (store, done) => {
    const request = store.delete([namespace, id]);
    request.onsuccess = () => done(undefined);
  });
}

export function deletePayloadImages(namespace: string, id: string): Promise<void> {
  failedRecords.delete(recordKey(namespace, id));
  return enqueue(namespace, id, () => deletePayloadImagesNow(namespace, id), false);
}

/** Reads after any queued write for the same record, so a flush followed by a reload observes the latest payload. */
export async function readPayloadImages<T extends PayloadImage = PayloadImage>(namespace: string, id: string): Promise<T[] | undefined> {
  const key = recordKey(namespace, id);
  const pending = tails.get(key);
  if (pending) await pending;
  try {
    const record = await transaction<ImageRecord | undefined>("readonly", (store, done) => {
      const request = store.get([namespace, id]);
      request.onsuccess = () => done(request.result as ImageRecord | undefined);
    });
    return record?.images?.length ? record.images.map((image) => ({ ...image })) as T[] : undefined;
  } catch {
    return undefined;
  }
}

/** Deletes one exact namespace (a conversation's quote images), never a prefix shared by sibling conversations. */
export async function deletePayloadImageNamespace(namespace: string): Promise<void> {
  await flushPayloadImages();
  for (const key of [...failedRecords.keys()]) {
    try {
      const parsed: unknown = JSON.parse(key);
      if (Array.isArray(parsed) && parsed[0] === namespace) failedRecords.delete(key);
    } catch {
      // Ignore an unrecognised diagnostics key.
    }
  }
  try {
    await transaction("readwrite", (store, done) => {
      const request = store.openCursor();
      request.onsuccess = () => {
        const cursor = request.result;
        if (!cursor) { done(undefined); return; }
        const record = cursor.value as ImageRecord;
        if (record.namespace === namespace) cursor.delete();
        cursor.continue();
      };
    });
  } catch {
    // Storage may be unavailable; the record is already absent from this page's memory.
  }
}

/** Waits for every queued write and returns false when any record is still failed. */
export async function flushPayloadImages(): Promise<boolean> {
  await Promise.allSettled([...tails.values()]);
  return failedRecords.size === 0;
}

export function payloadImageWriteFailureCount(): number {
  return failedRecords.size;
}

/** Credential changes drop every private image payload. Durable text/metadata may still recover as lost-image records. */
export async function clearPayloadImages(): Promise<void> {
  await flushPayloadImages();
  failedRecords.clear();
  try {
    await transaction("readwrite", (store, done) => {
      const request = store.clear();
      request.onsuccess = () => done(undefined);
    });
  } catch {
    // No database or blocked storage: there is nothing this call can remove.
  }
}

export async function resetPayloadImagesForTests(): Promise<void> {
  await flushPayloadImages();
  try {
    if (connection) {
      const db = await connection;
      connection = undefined;
      db.close();
    }
  } catch { /* no open database */ }
  connection = undefined;
  tails.clear();
  failedRecords.clear();
}
