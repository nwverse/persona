// Durable image payloads for recovery records whose words live in localStorage: in-flight outbox pictures and
// comment images attached to an unsent quote. localStorage deliberately keeps only the image count; this small
// IndexedDB store keeps the base64 pictures across a real document reload. Every record is deleted with the message
// or quote it belongs to. The browser may refuse storage, in which case callers retain their in-memory copy and mark
// the image as unavailable after a reload rather than silently pretending it was sent.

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
      db.onversionchange = () => db.close();
      resolve(db);
    };
  }).catch((error) => {
    if (connection === opening) connection = undefined;
    throw error;
  });
  connection = opening;
  return opening;
}

function transaction<T>(mode: IDBTransactionMode, work: (store: IDBObjectStore, done: (value: T) => void) => void): Promise<T> {
  return database().then((db) => new Promise<T>((resolve, reject) => {
    let failed: unknown;
    const tx = db.transaction(STORE, mode);
    tx.onabort = () => reject(failed ?? tx.error ?? new Error("Image payload transaction aborted"));
    tx.onerror = () => reject(tx.error ?? new Error("Image payload transaction failed"));
    try {
      work(tx.objectStore(STORE), resolve);
    } catch (error) {
      failed = error;
      try { tx.abort(); } catch { /* already aborted */ }
      reject(error);
    }
  }));
}

function recordKey(namespace: string, id: string) {
  return JSON.stringify([namespace, id]);
}

function enqueue(namespace: string, id: string, write: () => Promise<void>): Promise<void> {
  const key = recordKey(namespace, id);
  const previous = tails.get(key) ?? Promise.resolve();
  const next = previous.catch(() => {}).then(write).catch(() => {});
  tails.set(key, next);
  void next.then(() => { if (tails.get(key) === next) tails.delete(key); });
  return next;
}

export function savePayloadImages(namespace: string, id: string, images: readonly PayloadImage[]): Promise<void> {
  return enqueue(namespace, id, async () => {
    if (!images.length) {
      await deletePayloadImagesNow(namespace, id);
      return;
    }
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
  return enqueue(namespace, id, () => deletePayloadImagesNow(namespace, id));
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

export async function deletePayloadImageNamespace(prefix: string): Promise<void> {
  await flushPayloadImages();
  try {
    await transaction("readwrite", (store, done) => {
      const request = store.openCursor();
      request.onsuccess = () => {
        const cursor = request.result;
        if (!cursor) { done(undefined); return; }
        const record = cursor.value as ImageRecord;
        if (record.namespace.startsWith(prefix)) cursor.delete();
        cursor.continue();
      };
    });
  } catch {
    // Storage may be unavailable; the record is already absent from this page's memory.
  }
}

export async function flushPayloadImages(): Promise<void> {
  await Promise.allSettled([...tails.values()]);
}

/** Credential changes drop every private image payload. Durable text/metadata may still recover as lost-image records. */
export async function clearPayloadImages(): Promise<void> {
  await flushPayloadImages();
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
  try { connection && (await connection).close(); } catch { /* no open database */ }
  connection = undefined;
  tails.clear();
}
