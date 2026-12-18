// The live screen's clipboard panel (#34991, ./clipboard): what the remote desktop copied last, with a Copy button for a
// browser that wouldn't take it by itself, and a box whose text goes to the remote clipboard, for a browser that won't
// let the page read its own. The way noVNC's, Guacamole's and KasmVNC's clipboard panels work, beside the automatic sync.
import { useState } from "react";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import type { ClipboardState } from "./clipboard";

export function ClipboardButton({ name, open, fresh, onToggle }: { name: string; open: boolean; fresh: boolean; onToggle: () => void }) {
  return (
    <button
      type="button"
      onClick={onToggle}
      aria-expanded={open}
      aria-label={fresh ? t("screen-share-screenview.clipboard_new", { name }) : t("screen-share-screenview.clipboard")}
      title={t("screen-share-screenview.clipboard")}
      data-testid="screen-clipboard"
      className={cx(
        "touch-hit relative flex h-7 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-control px-2 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink",
        open && "bg-hover text-ink",
      )}
    >
      <Icon name="clipboard" size={14} />
      <span className="hidden sm:inline">{t("screen-share-screenview.clipboard")}</span>
      {/* the remote copied something the browser wouldn't put on this clipboard by itself */}
      {fresh && <span aria-hidden className="absolute top-1 right-1 size-1.5 rounded-full bg-accent" data-testid="screen-clipboard-new" />}
    </button>
  );
}

export function ClipboardPanel({ name, state, inControl, onCopy, onSend, onClose }: {
  name: string;
  state: ClipboardState;
  inControl: boolean;
  onCopy: () => Promise<boolean>;
  onSend: (text: string) => void;
  onClose: () => void;
}) {
  const [draft, setDraft] = useState("");
  const [sent, setSent] = useState(false);
  return (
    <section
      role="dialog"
      aria-label={t("screen-share-screenview.clipboard")}
      data-testid="screen-clipboard-panel"
      onKeyDown={(e) => {
        if (e.key === "Escape") onClose();
      }}
      className="absolute top-3 right-3 z-20 flex w-80 max-w-[calc(100%-1.5rem)] flex-col gap-3 rounded-card bg-surface p-4 text-label text-ink shadow-card"
    >
      <div className="flex items-start gap-2">
        <p className="min-w-0 flex-1 text-ink-2">
          {!inControl ? t("screen-share-screenview.clipboard_control") : state.readRefused ? t("screen-share-screenview.clipboard_refused") : t("screen-share-screenview.clipboard_auto", { name })}
        </p>
        <button type="button" onClick={onClose} aria-label={t("common.close")} className="touch-hit shrink-0 rounded-control p-1 text-ink-3 hover:bg-hover hover:text-ink">
          <Icon name="x" size={14} />
        </button>
      </div>
      <div className="flex flex-col gap-1.5">
        <p className="font-medium">{t("screen-share-screenview.clipboard_from", { name })}</p>
        {state.remote === null ? (
          <p className="text-meta text-ink-3">{t("screen-share-screenview.clipboard_from_empty", { name })}</p>
        ) : (
          <>
            <textarea readOnly value={state.remote} rows={3} data-testid="screen-clipboard-remote" className="resize-none rounded-control bg-field px-2.5 py-2 font-mono text-meta outline-none" />
            <div className="flex items-center justify-end gap-2">
              {state.copied && <span className="text-meta text-ink-3">{t("screen-share-screenview.clipboard_copied")}</span>}
              <button type="button" onClick={() => void onCopy()} className="h-7 whitespace-nowrap rounded-control bg-field px-3 font-medium hover:bg-hover">
                {t("screen-share-screenview.clipboard_copy")}
              </button>
            </div>
          </>
        )}
      </div>
      <form
        className="flex flex-col gap-1.5"
        onSubmit={(e) => {
          e.preventDefault();
          if (!draft || !inControl) return;
          onSend(draft);
          setSent(true);
        }}
      >
        <label htmlFor="screen-clipboard-draft" className="font-medium">{t("screen-share-screenview.clipboard_to", { name })}</label>
        <textarea
          id="screen-clipboard-draft"
          value={draft}
          onChange={(e) => {
            setDraft(e.target.value);
            setSent(false);
          }}
          rows={3}
          placeholder={t("screen-share-screenview.clipboard_to_placeholder")}
          data-testid="screen-clipboard-draft"
          className="resize-none rounded-control bg-field px-2.5 py-2 text-meta outline-none focus:ring-2 focus:ring-accent/40"
        />
        <div className="flex items-center justify-end gap-2">
          {sent && <span role="status" className="text-meta text-ink-3">{t("screen-share-screenview.clipboard_sent", { name })}</span>}
          <button type="submit" disabled={!draft || !inControl} className="h-7 whitespace-nowrap rounded-control bg-accent px-3 font-medium text-white disabled:opacity-45">
            {t("screen-share-screenview.clipboard_send")}
          </button>
        </div>
      </form>
    </section>
  );
}
