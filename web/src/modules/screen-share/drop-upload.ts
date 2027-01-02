// Files dropped on the live screen's page, sent to that computer's receive folder (#49407;
// docs/protocol/file-transfer.md: `POST /machines/{mid}/files?dest=inbox`). The page names no folder and opens nothing;
// whether the computer takes the file is the hub's to say (its file transfer switch).
import { api, ApiError, credentialOwner, errorText, getToken } from "../../lib/api";
import { t } from "../../i18n";

/** The receive folder's limit (proto.MaxInboxUploadBytes): a bigger file is refused before a byte of it goes. */
export const MAX_DROP_BYTES = 2 * 1024 ** 3;
export const MAX_PARALLEL = 2;

export type DropMachine = { id: string; name: string; online: boolean; file_transfer?: { enabled: boolean } };

export type DropRow = {
  id: number;
  name: string;
  size: number;
  sent: number;
  state: "queued" | "sending" | "done" | "failed";
  /** failed: why, in the user's words */
  error?: string;
  /** done: the name the computer kept it under (a taken one is numbered), and where */
  savedAs?: string;
  path?: string;
};

export async function dropMachine(mid: string, token: string, signal?: AbortSignal): Promise<DropMachine | undefined> {
  const { machines } = await api<{ machines: DropMachine[] }>("/machines", { token, signal });
  return machines.find((m) => m.id === mid);
}

/** The dropped files, and how many folders were left out. Read it inside the drop event: the items are gone after. */
export function droppedFiles(data: DataTransfer): { files: File[]; folders: number } {
  const items = Array.from(data.items ?? []).filter((item) => item.kind === "file");
  if (!items.length) return { files: Array.from(data.files), folders: 0 };
  const files: File[] = [];
  let folders = 0;
  for (const item of items) {
    if (item.webkitGetAsEntry?.()?.isDirectory) {
      folders += 1;
      continue;
    }
    const file = item.getAsFile();
    if (file) files.push(file);
  }
  return { files, folders };
}

/** Why an upload failed. The computer is asked again first: a refusal that came while the body was still going can reach
 *  the page as a lost connection. */
async function failure(e: unknown, mid: string, name: string, token: string, allSent: boolean, signal: AbortSignal): Promise<string> {
  // the whole file went and no refusal came back: the computer may have kept it, so don't say it didn't
  const refused = e instanceof ApiError && (e.status < 500 || e.body.delivered === "none"); // "none": the computer got nothing
  if (allSent && !refused) return t("screen-share-drop.unconfirmed", { name });
  const off = () => t("screen-share-drop.disabled", { name });
  if (e instanceof ApiError && e.code === "file_transfer_disabled") return off();
  if (e instanceof ApiError && e.code === "too_large") return t("screen-share-drop.too_large");
  const machine = await dropMachine(mid, token, signal).catch(() => undefined);
  if (machine && !machine.online) return t("screen-share-drop.offline", { name });
  if (machine && !machine.file_transfer?.enabled) return off();
  return errorText(e);
}

export type DropQueue = {
  add(files: File[]): void;
  /** Stops a waiting or sending file and takes its row away. */
  cancel(id: number): void;
  /** Takes the finished rows away. */
  clear(): void;
  /** Stops everything: the page is left. */
  stop(): void;
};

export function createDropQueue(opts: { mid: string; token: string; name: () => string; onChange: (rows: DropRow[]) => void }): DropQueue {
  let rows: DropRow[] = [];
  let next = 0;
  const waiting: { id: number; file: File }[] = [];
  const sending = new Map<number, AbortController>();

  // the sign-in the files were dropped under: a file still waiting never goes out under another one
  const owner = credentialOwner();
  const signedIn = () => getToken() === opts.token && credentialOwner() === owner;

  const publish = () => opts.onChange(rows);
  const update = (id: number, change: Partial<DropRow>) => {
    rows = rows.map((row) => (row.id === id ? { ...row, ...change } : row));
    publish();
  };

  async function send(id: number, file: File, signal: AbortSignal) {
    let sentBytes = 0;
    try {
      // loaded at the first drop: the page's first load reads none of the file panel's strings
      const { uploadAttachment } = await import("../../lib/file-ops");
      if (signal.aborted) return;
      if (!signedIn()) return update(id, { state: "failed", error: t("screen-share-drop.stopped") });
      const saved = await uploadAttachment(opts.mid, file, {
        dest: "inbox",
        signal,
        onProgress: (sent) => {
          sentBytes = sent;
          update(id, { sent });
        },
      });
      update(id, { state: "done", sent: file.size, savedAs: saved.name, path: saved.path });
    } catch (e) {
      if (signal.aborted) return;
      // an abort this queue did not ask for: the page's sign-in changed under the upload
      const error = e instanceof DOMException && e.name === "AbortError"
        ? t("screen-share-drop.stopped")
        : await failure(e, opts.mid, opts.name(), opts.token, sentBytes >= file.size, signal);
      if (signal.aborted) return; // cancelled while the computer was asked again
      update(id, { state: "failed", error });
    } finally {
      sending.delete(id);
      pump();
    }
  }

  function pump() {
    while (sending.size < MAX_PARALLEL && waiting.length) {
      const { id, file } = waiting.shift()!;
      const controller = new AbortController();
      sending.set(id, controller);
      update(id, { state: "sending" });
      void send(id, file, controller.signal);
    }
  }

  return {
    add(files) {
      for (const file of files) {
        const id = ++next;
        const tooLarge = file.size > MAX_DROP_BYTES;
        rows = [...rows, { id, name: file.name, size: file.size, sent: 0, state: tooLarge ? "failed" : "queued", ...(tooLarge ? { error: t("screen-share-drop.too_large") } : {}) }];
        if (!tooLarge) waiting.push({ id, file });
      }
      publish();
      pump();
    },
    cancel(id) {
      const queued = waiting.findIndex((w) => w.id === id);
      if (queued >= 0) waiting.splice(queued, 1);
      sending.get(id)?.abort();
      rows = rows.filter((row) => row.id !== id);
      publish();
    },
    clear() {
      rows = rows.filter((row) => row.state === "queued" || row.state === "sending");
      publish();
    },
    stop() {
      waiting.length = 0;
      for (const controller of sending.values()) controller.abort();
      rows = rows.filter((row) => row.state === "done" || row.state === "failed");
      publish();
    },
  };
}
