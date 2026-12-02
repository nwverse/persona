// A meeting's sound kept on this computer until the hub has it (docs/web/web.md "Meetings", Kept sound): one row per
// meeting (what its complete upload needs) and its sound in 1-second chunks, in this browser's IndexedDB. The recorder
// adds every second as it is recorded and drops what the hub's `ack` covers; what is left after a lost link, a closed
// tab or a crash goes up over `PUT …/audio` and is forgotten once the hub has it.
import type { MeetingSource } from "./recorder-audio";

/** What a meeting's complete upload needs when this browser finishes it later. */
export interface KeptMeeting {
  id: string;
  title: string;
  source: MeetingSource;
  /** When it started (ISO). */
  startedAt: string;
  /** Seconds recorded, paused time left out. */
  seconds: number;
  bookmarks: number[];
  language: string;
  /** The recorder ended it (End, or the tab closing); a meeting it never ended was cut off. */
  ended: boolean;
  /** When this row was last written (ms): a meeting still recording writes it every 30 seconds. */
  savedAt: number;
}

/** One second of sound (the last of a meeting may be shorter), from recording second `at`. */
export interface KeptChunk {
  at: number;
  pcm: Int16Array;
}

export interface KeptSound {
  save(m: KeptMeeting): Promise<void>;
  add(id: string, chunk: KeptChunk): Promise<void>;
  /** The chunks kept for `id`, in order. */
  read(id: string): Promise<KeptChunk[]>;
  /** Forgets the chunks that end at or before `before` (seconds). */
  drop(id: string, before: number): Promise<void>;
  /** Forgets the meeting and all its sound. */
  forget(id: string): Promise<void>;
  meetings(): Promise<KeptMeeting[]>;
}

const NAME = "persona-meetings";
const MEETINGS = "meetings";
const SOUND = "sound";

/** The browser's IndexedDB; every call fails where the browser keeps none (then the sound lives in memory only). */
export function browserKeptSound(): KeptSound {
  let connection: Promise<IDBDatabase> | undefined;
  const database = () =>
    (connection ??= new Promise<IDBDatabase>((resolve, reject) => {
      const request = indexedDB.open(NAME, 1);
      request.onupgradeneeded = () => {
        request.result.createObjectStore(MEETINGS, { keyPath: "id" });
        request.result.createObjectStore(SOUND, { keyPath: ["id", "at"] });
      };
      request.onerror = () => reject(request.error);
      request.onblocked = () => reject(new Error("blocked"));
      request.onsuccess = () => {
        const db = request.result;
        db.onversionchange = () => {
          db.close();
          connection = undefined;
        };
        resolve(db);
      };
    }).catch((e: unknown) => {
      connection = undefined;
      throw e;
    }));
  const run = <T>(stores: string[], mode: IDBTransactionMode, work: (tx: IDBTransaction) => IDBRequest<T> | void): Promise<T | undefined> =>
    database().then(
      (db) =>
        new Promise<T | undefined>((resolve, reject) => {
          const tx = db.transaction(stores, mode);
          const req = work(tx);
          tx.oncomplete = () => resolve(req ? req.result : undefined);
          tx.onabort = () => reject(tx.error);
          tx.onerror = () => reject(tx.error);
        }),
    );
  const span = (id: string, before: number) => IDBKeyRange.bound([id, -Infinity], [id, before], false, false);
  return {
    save: (m) => run([MEETINGS], "readwrite", (tx) => void tx.objectStore(MEETINGS).put(m)).then(() => {}),
    add: (id, c) => run([SOUND], "readwrite", (tx) => void tx.objectStore(SOUND).put({ id, at: c.at, pcm: c.pcm.buffer })).then(() => {}),
    read: (id) =>
      run<{ at: number; pcm: ArrayBuffer }[]>([SOUND], "readonly", (tx) => tx.objectStore(SOUND).getAll(span(id, Infinity))).then((rows) =>
        (rows ?? []).map((r) => ({ at: r.at, pcm: new Int16Array(r.pcm) })),
      ),
    // a chunk at `at` ends a second later at most: the ones that end by `before` start at `before - 1` or earlier
    drop: (id, before) => (before < 1 ? Promise.resolve() : run([SOUND], "readwrite", (tx) => void tx.objectStore(SOUND).delete(span(id, before - 1))).then(() => {})),
    forget: (id) =>
      run([MEETINGS, SOUND], "readwrite", (tx) => {
        tx.objectStore(MEETINGS).delete(id);
        tx.objectStore(SOUND).delete(span(id, Infinity));
      }).then(() => {}),
    meetings: () => run<KeptMeeting[]>([MEETINGS], "readonly", (tx) => tx.objectStore(MEETINGS).getAll()).then((m) => m ?? []),
  };
}

/** The kept chunks as contiguous runs of sound, each from its first second; pieces of at most `most` samples. */
export function keptRuns(chunks: KeptChunk[], rate: number, most: number): { at: number; pcm: Int16Array }[] {
  const runs: { at: number; parts: Int16Array[]; samples: number }[] = [];
  for (const c of [...chunks].sort((a, b) => a.at - b.at)) {
    const last = runs.at(-1);
    if (last && Math.abs(last.at + last.samples / rate - c.at) < 0.5 / rate && last.samples + c.pcm.length <= most) {
      last.parts.push(c.pcm);
      last.samples += c.pcm.length;
    } else {
      runs.push({ at: c.at, parts: [c.pcm], samples: c.pcm.length });
    }
  }
  return runs.map((r) => {
    const pcm = new Int16Array(r.samples);
    let o = 0;
    for (const p of r.parts) {
      pcm.set(p, o);
      o += p.length;
    }
    return { at: r.at, pcm };
  });
}

// ── sending it ──────────────────────────────────────────

/** 16 kHz PCM16 mono, the meeting audio's format. */
export const RATE = 16_000;
/** At most 300 seconds a `PUT …/audio` (9.6 MB, under the hub's 10 MiB). */
const MOST = 300 * RATE;

export interface SendDeps {
  kept: KeptSound;
  uploadAudio: (id: string, at: number, pcm: Int16Array) => Promise<{ gaps?: [number, number][] }>;
  upload: (id: string, body: Record<string, unknown>) => Promise<unknown>;
  now: () => number;
}

/** The full-state upload of a meeting recorded in this browser (`PUT /api/v1/recordings/{id}`). */
export function uploadBody(m: KeptMeeting, revision: number, complete: boolean, now: number): Record<string, unknown> {
  return {
    revision, started_at: m.startedAt, duration: m.seconds, language: m.language, device: "computer", title: m.title, kind: "meeting",
    transcription: "hub", attendance: "off", segments: [], bookmarks: m.bookmarks.map((at) => ({ at, label: "" })),
    timeline: { roles: [{ at: 0, attendance: "off" }], speaking: [] },
    complete, ...(complete ? { ended_at: new Date(now).toISOString() } : {}),
  };
}

/** Sends the sound kept for `id` over `PUT …/audio` (only what lies in `only`, when given); the hub keeps none twice.
 *  Settles with the seconds sent; throws the first refusal. */
export async function sendKept(d: SendDeps, id: string, only?: [number, number][]): Promise<number> {
  let sent = 0;
  for (const run of keptRuns(await d.kept.read(id), RATE, MOST)) {
    const end = run.at + run.pcm.length / RATE;
    for (const [from, to] of only ?? [[run.at, end]]) {
      const a = Math.max(from, run.at);
      const b = Math.min(to, end);
      if (b <= a) continue;
      const pcm = run.pcm.subarray(Math.round((a - run.at) * RATE), Math.round((b - run.at) * RATE));
      if (!pcm.length) continue;
      await d.uploadAudio(id, a, pcm.slice());
      sent += pcm.length / RATE;
    }
  }
  return sent;
}

/** How finishing a kept meeting went: sent (the hub has it all and makes the minutes), too late (the hub finished it or
 *  it is gone: what it lacked stays out), or waiting (the hub could not be reached: tried again later). */
export type FinishOutcome = { kind: "sent" } | { kind: "too_late"; seconds: number } | { kind: "waiting" };

/** The hub's refusals that no later try changes: the final pass started, the transcript expired, the recording gone. */
export function finalRefusal(e: unknown): boolean {
  const err = e as { status?: number; code?: string } | null;
  return err?.status === 404 || err?.status === 410 || err?.code === "transcription_final" || err?.code === "transcript_expired" || err?.code === "not_hub";
}

/** Finishes a meeting this browser did not: its kept sound, then the complete upload, then the copy forgotten. */
export async function finishKept(d: SendDeps, m: KeptMeeting): Promise<FinishOutcome> {
  let kept = 0;
  try {
    kept = (await d.kept.read(m.id)).reduce((n, c) => n + c.pcm.length / RATE, 0);
    await sendKept(d, m.id);
    const last = await d.kept.read(m.id);
    const seconds = Math.max(m.seconds, ...last.map((c) => c.at + c.pcm.length / RATE));
    await d.upload(m.id, uploadBody({ ...m, seconds }, d.now(), true, d.now()));
  } catch (e) {
    if (!finalRefusal(e)) return { kind: "waiting" };
    await d.kept.forget(m.id).catch(() => {});
    return { kind: "too_late", seconds: kept };
  }
  await d.kept.forget(m.id).catch(() => {});
  return { kind: "sent" };
}
