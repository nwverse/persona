// Drag files from this computer onto the live screen to send them to the computer on it (#49407): the browser's own page
// only, not inside an app's web view or the chat's side panel (standalone.tsx). The drag events are the window's, so the
// picture (noVNC, video) needs no part in it, and a drop anywhere on the page never makes the browser open the file.
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { createDropQueue, dropMachine, droppedFiles, type DropRow } from "./drop-upload";
import type { ScreenTarget } from "./screen";

const hasFiles = (e: DragEvent) => Array.from(e.dataTransfer?.types ?? []).includes("Files");

const sizeText = (bytes: number) => {
  const units = ["B", "KB", "MB", "GB"];
  const i = Math.min(units.length - 1, Math.floor(Math.log2(Math.max(1, bytes)) / 10));
  const value = bytes / 1024 ** i;
  return `${i && value < 10 ? value.toFixed(1) : Math.round(value)} ${units[i]}`;
};

const unfinished = (row: DropRow) => row.state === "queued" || row.state === "sending";

export function FileDrop({ target, children }: { target: ScreenTarget; children: ReactNode }) {
  // the hub's name for the computer: until it is known nothing can be dropped, so no file goes to an unnamed one
  const [name, setName] = useState("");
  const nameRef = useRef(name);
  const [over, setOver] = useState(false);
  const [rows, setRows] = useState<DropRow[]>([]);
  const [folders, setFolders] = useState(0);
  const queue = useMemo(
    () => createDropQueue({ mid: target.mid, token: target.token, name: () => nameRef.current, onChange: setRows }),
    [target.mid, target.token],
  );

  useEffect(() => {
    const controller = new AbortController();
    let asking = false;
    // the computer's name as the hub says it, asked again at each drag: it may have been renamed
    const ask = () => {
      if (asking) return;
      asking = true;
      dropMachine(target.mid, target.token, controller.signal)
        .then((machine) => {
          if (!machine?.name) return;
          nameRef.current = machine.name;
          setName(machine.name);
        })
        .catch(() => {}) // asked again at the next drag
        .finally(() => {
          asking = false;
        });
    };
    ask();

    const enter = (e: DragEvent) => {
      if (!hasFiles(e)) return;
      e.preventDefault();
      ask();
      setOver(true);
    };
    const move = (e: DragEvent) => {
      if (!hasFiles(e)) return;
      e.preventDefault(); // without it the browser opens the file
      e.dataTransfer!.dropEffect = nameRef.current ? "copy" : "none";
      setOver(true);
    };
    const leave = (e: DragEvent) => {
      if (!e.relatedTarget) setOver(false); // left the window, or the drag was cancelled
    };
    const drop = (e: DragEvent) => {
      if (!hasFiles(e)) return;
      e.preventDefault();
      setOver(false);
      if (!nameRef.current) return;
      const dropped = droppedFiles(e.dataTransfer!);
      setFolders(dropped.folders);
      queue.add(dropped.files);
    };
    const pageHide = () => queue.stop();
    window.addEventListener("dragenter", enter);
    window.addEventListener("dragover", move);
    window.addEventListener("dragleave", leave);
    window.addEventListener("drop", drop);
    window.addEventListener("pagehide", pageHide);
    return () => {
      controller.abort();
      window.removeEventListener("dragenter", enter);
      window.removeEventListener("dragover", move);
      window.removeEventListener("dragleave", leave);
      window.removeEventListener("drop", drop);
      window.removeEventListener("pagehide", pageHide);
      queue.stop();
    };
  }, [queue, target.mid, target.token]);

  const busy = rows.some(unfinished);
  useEffect(() => {
    if (!busy) return;
    // leaving stops the uploads: the browser asks first
    const warn = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      e.returnValue = "";
    };
    window.addEventListener("beforeunload", warn);
    return () => window.removeEventListener("beforeunload", warn);
  }, [busy]);

  const dismiss = () => {
    setFolders(0);
    queue.clear();
  };

  const status = (row: DropRow) => {
    if (row.state === "failed") return row.error;
    if (row.state === "queued") return t("screen-share-drop.waiting");
    if (row.state === "done") return row.savedAs && row.savedAs !== row.name ? t("screen-share-drop.saved_as", { file: row.savedAs }) : t("screen-share-drop.saved");
    if (row.sent >= row.size) return t("screen-share-drop.saving");
    return t("screen-share-drop.progress", { sent: sizeText(row.sent), total: sizeText(row.size) });
  };

  return (
    <>
      {children}
      {over && (
        <div data-testid="drop-overlay" className="pointer-events-none fixed inset-0 z-50 flex items-center justify-center bg-canvas/80 p-6">
          <div className="w-full max-w-[420px] rounded-card border-2 border-dashed border-accent bg-surface p-6 text-center shadow-card">
            <p className="break-words text-base font-medium text-ink">{name ? t("screen-share-drop.drop_title", { name }) : t("screen-share-drop.checking")}</p>
            {name && <p className="mt-1 text-sm text-ink-2">{t("screen-share-drop.drop_hint")}</p>}
          </div>
        </div>
      )}
      {(rows.length > 0 || folders > 0) && (
        <section aria-label={t("screen-share-drop.list_title", { name })} className="fixed right-3 bottom-3 z-40 flex max-h-[60dvh] w-[min(360px,calc(100vw-24px))] flex-col rounded-card border border-line bg-surface text-ink shadow-card">
          <header className="flex items-center gap-2 border-b border-line py-1.5 pr-1.5 pl-3">
            <h2 className="min-w-0 flex-1 truncate text-sm font-medium">{t("screen-share-drop.list_title", { name })}</h2>
            {!busy && (
              <button
                type="button"
                className="rounded-control px-2 py-1 text-xs text-ink-2 hover:bg-hover hover:text-ink"
                onClick={dismiss}
              >
                {t("screen-share-drop.close")}
              </button>
            )}
          </header>
          {busy && <p className="px-3 pt-2 text-xs text-ink-3">{t("screen-share-drop.keep_open")}</p>}
          <div className="min-h-0 overflow-y-auto" aria-live="polite">
            {folders > 0 && <p className="px-3 py-2 text-xs text-red">{t("screen-share-drop.no_folders")}</p>}
            <ul>
              {rows.map((row) => (
                <li key={row.id} data-state={row.state} className="flex items-start gap-2 py-2 pr-1.5 pl-3">
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm" title={row.name}>{row.name}</p>
                    <p className={row.state === "failed" ? "break-words text-xs text-red" : "break-words text-xs text-ink-3"} title={row.path}>{status(row)}</p>
                    {row.state === "sending" && <progress className="mt-1 block h-1 w-full accent-accent" max={row.size || 1} value={row.sent} aria-label={row.name} />}
                  </div>
                  {/* not once every byte went: the computer may already have the file */}
                  {unfinished(row) && (row.state === "queued" || row.sent < row.size) && (
                    <button type="button" className="shrink-0 rounded-control px-2 py-1 text-xs text-ink-2 hover:bg-hover hover:text-ink" onClick={() => queue.cancel(row.id)}>
                      {t("screen-share-drop.cancel")}
                    </button>
                  )}
                </li>
              ))}
            </ul>
          </div>
        </section>
      )}
    </>
  );
}
