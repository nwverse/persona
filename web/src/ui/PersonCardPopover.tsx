import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type RefObject } from "react";
import { createPortal } from "react-dom";
import { t } from "../i18n";
import { api, enc, isAbort } from "../lib/api";
import { fetchPersonCard, type PeopleLookupCard, type ResolvedPerson } from "../lib/people-lookup";
import { navigate } from "../lib/router";
import { Button, copyText, IconButton, Spinner, toast } from "./atoms";
import { Icon } from "./icons";
import { useEscapeClose } from "./overlay";
import { PersonAvatar } from "./PersonAvatar";
import { placeBeside } from "./place-beside";

let activeClose: (() => void) | null = null;

export function PersonCardPopover({
  person,
  anchorRef,
  onClose,
}: {
  person: ResolvedPerson;
  anchorRef: RefObject<HTMLButtonElement | null>;
  onClose: () => void;
}) {
  const boxRef = useRef<HTMLDivElement>(null);
  const labelId = useId();
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const [place, setPlace] = useState<ReturnType<typeof placeBeside> | null>(null);
  const [card, setCard] = useState<PeopleLookupCard | null>(null);
  const [loading, setLoading] = useState(Boolean(person.has_card));
  const [busyChat, setBusyChat] = useState(false);

  const dismiss = useCallback(() => {
    onCloseRef.current();
  }, []);

  useEscapeClose(true, dismiss);

  useEffect(() => {
    if (activeClose && activeClose !== dismiss) activeClose();
    activeClose = dismiss;
    return () => {
      if (activeClose === dismiss) activeClose = null;
    };
  }, [dismiss]);

  useEffect(() => {
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target instanceof Node ? e.target : null;
      if (!target) return;
      if (boxRef.current?.contains(target) || anchorRef.current?.contains(target)) return;
      dismiss();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    return () => document.removeEventListener("pointerdown", onPointerDown, true);
  }, [anchorRef, dismiss]);

  useLayoutEffect(() => {
    const el = boxRef.current;
    const anchor = anchorRef.current;
    if (!el || !anchor) return;
    const update = () => {
      const rect = anchor.getBoundingClientRect();
      setPlace(placeBeside(rect, el.offsetWidth || 304, { minRoom: 180, maxHeight: 360 }));
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
    };
  }, [anchorRef, card, loading]);

  useEffect(() => {
    const el = boxRef.current;
    if (!el) return;
    const opener = anchorRef.current;
    el.focus({ preventScroll: true });
    return () => {
      if (opener && opener.isConnected) opener.focus({ preventScroll: true });
    };
  }, [anchorRef]);

  useEffect(() => {
    if (!person.has_card) {
      setLoading(false);
      return;
    }
    const ac = new AbortController();
    setLoading(true);
    void fetchPersonCard(person, ac.signal)
      .then((res) => {
        if (!ac.signal.aborted && res?.found) setCard(res);
      })
      .catch((err) => {
        if (isAbort(err)) return;
      })
      .finally(() => {
        if (!ac.signal.aborted) setLoading(false);
      });
    return () => ac.abort();
  }, [person]);

  const displayName = card?.name || person.name;
  const handle = card?.handle || person.handle;
  const subtitle = card?.subtitle || person.subtitle;
  const avatarURL = card?.avatar_url || person.avatar_url;
  const sourceLabel = card?.source_label || person.source_label;
  const profileURL = card?.url || person.url;
  const fields = card?.card_fields?.length ? card.card_fields : person.card_fields ?? [];
  const rawActions = card?.actions?.length ? card.actions : person.actions ?? [];

  const copyValue = handle || person.id;
  const externalAction = rawActions.find((a) => a.kind === "open_url" && a.url);
  const externalURL = externalAction?.url || profileURL;
  const externalLabel = externalAction?.label || t("people-lookup.open_profile");
  const copyAction = rawActions.find((a) => a.kind === "copy_id" && a.value);
  const copyLabel = copyAction?.label || (handle ? t("people-lookup.copy_handle") : t("people-lookup.copy_id"));
  const copyTarget = copyAction?.value || copyValue;
  const chatAction = rawActions.find((a) => a.kind === "open_chat" && a.messaging_source && a.user_id);

  const onCopyText = () => {
    void copyText(copyTarget).then((ok) => {
      toast(ok ? t("ui-atoms.copied") : t("ui-atoms.copy_failed"), ok ? "ok" : "error");
    });
  };

  const onSendMessage = async () => {
    if (!chatAction?.messaging_source || !chatAction.user_id) return;
    setBusyChat(true);
    try {
      const opened = await api<{ conversation_id?: string }>(
        `/messaging/${enc(chatAction.messaging_source)}/users/${enc(chatAction.user_id)}/chat`,
        { method: "POST" },
      );
      if (opened?.conversation_id) {
        navigate(`/messages/source/${enc(chatAction.messaging_source)}/${enc(opened.conversation_id)}`);
      } else {
        navigate("/messages");
      }
      dismiss();
    } catch {
      toast(t("people-lookup.open_chat_failed"), "error");
    } finally {
      setBusyChat(false);
    }
  };

  return createPortal(
    <div
      ref={boxRef}
      role="dialog"
      aria-modal="false"
      aria-labelledby={labelId}
      tabIndex={-1}
      data-person-card-popover=""
      data-testid="person-card-popover"
      className="fixed z-50 w-[min(19rem,calc(100vw-16px))] rounded-xl border border-line bg-surface p-3 text-ink shadow-overlay outline-none motion-reduce:animate-none"
      style={{
        left: place?.left ?? 16,
        ...(place?.bottom !== undefined ? { bottom: place.bottom } : { top: place?.top ?? 16 }),
        animation: "pop-in 160ms var(--ease-out-strong, ease-out)",
      }}
    >
      <div className="flex items-start gap-2.5">
        <PersonAvatar name={displayName} avatarURL={avatarURL} size={40} />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <p id={labelId} className="truncate text-card-title font-semibold text-ink">
              {displayName}
            </p>
            {sourceLabel && (
              <span className="shrink-0 rounded-chip bg-hover px-1.5 py-0.5 text-label font-medium text-ink-3">
                {sourceLabel}
              </span>
            )}
          </div>
          {handle && handle !== displayName && (
            <p className="mt-0.5 truncate text-label text-ink-3">{handle}</p>
          )}
          {!handle && person.id !== displayName && (
            <p className="mt-0.5 truncate text-label text-ink-3">{person.id}</p>
          )}
          {subtitle && <p className="mt-1 line-clamp-2 text-meta text-ink-2">{subtitle}</p>}
        </div>
        <IconButton icon="x" label={t("people-lookup.close")} size={26} onClick={dismiss} />
      </div>

      {loading && fields.length === 0 && (
        <p role="status" className="mt-2.5 flex items-center gap-1.5 text-label text-ink-3">
          <Spinner />
          {t("people-lookup.loading")}
        </p>
      )}

      {fields.length > 0 && (
        <dl className="mt-2.5 flex flex-col gap-1 border-t border-line pt-2.5">
          {fields.map((f, idx) => (
            <div key={`${f.label}-${idx}`} className="flex items-baseline gap-2 text-meta">
              <dt className="w-20 shrink-0 truncate text-label text-ink-3">{f.label}</dt>
              <dd className="min-w-0 flex-1 break-words text-ink-2">{f.value}</dd>
            </div>
          ))}
        </dl>
      )}

      <div className="mt-3 flex flex-wrap items-center gap-1.5 border-t border-line pt-2.5">
        {chatAction && (
          <Button
            tone="primary"
            busy={busyChat}
            className="h-7 px-2.5 text-label"
            onClick={onSendMessage}
          >
            <Icon name="chat" size={12} className="mr-1" />
            {chatAction.label}
          </Button>
        )}
        {externalURL && (
          <a
            href={externalURL}
            target="_blank"
            rel="noopener noreferrer"
            onClick={dismiss}
            className="inline-flex h-7 items-center gap-1 rounded-chip border border-line bg-hover px-2.5 text-label font-medium text-ink no-underline transition-colors hover:bg-hover-2"
          >
            <Icon name="external" size={12} />
            {externalLabel}
          </a>
        )}
        <Button
          tone="secondary"
          className="h-7 px-2.5 text-label"
          onClick={onCopyText}
        >
          <Icon name="copy" size={12} className="mr-1" />
          {copyLabel}
        </Button>
      </div>
    </div>,
    document.body,
  );
}
