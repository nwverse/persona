// Generic, capability-gated conversation view for any `contributes.messaging` source (/api/v1/messaging/{source}/…).
// Loaded lazily by Messages.tsx when opening `/messages/source/<sourceId>/<conversationId>`.
// Minimal-profile sources (GET status, GET conversations, GET conversations/{id}/messages) work read-only with zero
// invalid optional requests; sources declaring `send` and `read` gain message sending and read reporting.
import { cloneElement, useCallback, useEffect, useRef, useState, useSyncExternalStore, type ReactElement } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import type { MessagingMessage, MessagingPart } from "../../lib/extension-wire";
import { clock, safeWebURL } from "../../lib/format";
import { firstCharacter } from "../../lib/first-character";
import {
  messagingAvatarUrl,
  messagingMediaUrl,
  type MessagingSourceProvider,
} from "../../lib/messaging-sources";
import { onHubEvent } from "../../lib/store";
import { Button, cx, Loading, Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { FileGlyph } from "../session/files/file-glyph";
import { SignedImg } from "../../ui/SignedImg";
import { OutboundSenderPicker, useOutboundSenderSelection } from "../chat/outbound-sender";
import {
  invalidateMessagingSenders,
  isAlternateMessagingSender,
  isConfirmedUndeliveredError,
  outboundAttemptFingerprint,
  sendMessagingOutbound,
  shouldInvalidateMessagingSenders,
  useMessagingSenders,
} from "../inbox/outbound-senders";
import { groupMessageParts, type MessagingPartGroup } from "./message-parts";

function newClientId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID().toLowerCase();
  }
  return "xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx".replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    return (c === "x" ? r : (r & 0x3) | 0x8).toString(16);
  });
}

const BOTTOM_THRESHOLD_PX = 48;

function isPageVisible(): boolean {
  if (typeof document === "undefined") return true;
  return !document.hidden && document.visibilityState === "visible";
}

function isNearBottom(el: HTMLElement | null): boolean {
  if (!el) return true;
  if (el.scrollHeight <= 0 || el.clientHeight <= 0) return true;
  return el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_THRESHOLD_PX;
}

function scrollToBottom(el: HTMLElement | null): void {
  if (!el) return;
  try {
    el.scrollTop = el.scrollHeight;
  } catch {
    // Ignore read-only scrollTop stubs in unit tests.
  }
}

function dedupById(list: readonly MessagingMessage[]): MessagingMessage[] {
  const seen = new Set<string>();
  const out: MessagingMessage[] = [];
  for (const m of list) {
    if (!m?.id || seen.has(m.id)) continue;
    seen.add(m.id);
    out.push(m);
  }
  return out;
}

function mergeById(older: readonly MessagingMessage[], newer: readonly MessagingMessage[]): MessagingMessage[] {
  return dedupById([...older, ...newer]);
}

function mergeLatestMessages(
  existing: readonly MessagingMessage[],
  latest: readonly MessagingMessage[],
): { messages: MessagingMessage[]; preservedOlder: boolean; disjoint: boolean } {
  const fresh = dedupById(latest);
  if (!existing.length) return { messages: fresh, preservedOlder: false, disjoint: false };
  if (!fresh.length) return { messages: [], preservedOlder: false, disjoint: false };
  const latestIds = new Set(fresh.map((m) => m.id));
  const overlapStart = existing.findIndex((m) => latestIds.has(m.id));
  if (overlapStart === -1) {
    return { messages: fresh, preservedOlder: false, disjoint: true };
  }
  const prefix = existing.slice(0, overlapStart);
  if (!prefix.length) return { messages: fresh, preservedOlder: false, disjoint: false };
  return {
    messages: mergeById(prefix, fresh),
    preservedOlder: true,
    disjoint: false,
  };
}

export interface MessagingThreadProps {
  provider: MessagingSourceProvider;
  conversationId: string;
  account?: string;
}

export function MessagingThread({ provider, conversationId, account }: MessagingThreadProps) {
  const { source, capabilities } = provider;
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [messages, setMessages] = useState<MessagingMessage[]>([]);
  const [hasOlder, setHasOlder] = useState(false);
  const [olderCursor, setOlderCursor] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const [error, setError] = useState("");
  const [draft, setDraft] = useState("");
  const [sending, setSending] = useState(false);
  const [sendUnsupported, setSendUnsupported] = useState(false);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const scopeOwnerRef = useRef(owner);
  const latestOrderRef = useRef(0);
  const appliedOrderRef = useRef(0);
  const primarySeqRef = useRef(0);
  const primaryOrderRef = useRef(0);
  const olderSeqRef = useRef(0);
  const sendSeqRef = useRef(0);
  const sendingRef = useRef(false);
  const loadingOlderRef = useRef(false);
  const lastReadPos = useRef<string | null>(null);
  const messagesRef = useRef<MessagingMessage[]>([]);
  const scrollRef = useRef<HTMLDivElement>(null);
  const endRef = useRef<HTMLDivElement>(null);
  const atBottomRef = useRef(true);
  const pendingScrollActionRef = useRef<
    | { kind: "bottom" }
    | { kind: "preserve"; prevScrollHeight: number }
    | null
  >(null);
  const convKey = `${owner}\0${source.id}\0${conversationId}\0${account ?? ""}`;
  const convKeyRef = useRef(convKey);
  convKeyRef.current = convKey;
  const outboundAttemptRef = useRef<{ fingerprint: string; clientId: string } | null>(null);
  const canCompose = capabilities.canSend && !sendUnsupported && Boolean(provider.send);
  const sendersEnabled = canCompose && Boolean(conversationId);
  const senders = useMessagingSenders({
    source: source.id,
    conversationId,
    account,
    enabled: sendersEnabled,
  });
  const sender = useOutboundSenderSelection({
    scopeKey: convKey,
    options: senders.options,
    defaultSender: senders.defaultSender,
    busy: sending,
    loading: sendersEnabled && senders.loading,
  });

  const isScopeCurrent = useCallback(
    (epoch: number, requestOwner: string) =>
      mountedRef.current && scopeEpochRef.current === epoch && credentialOwner() === requestOwner,
    [],
  );

  const fenceInFlightRequests = useCallback(() => {
    scopeEpochRef.current += 1;
    latestOrderRef.current += 1;
    primarySeqRef.current += 1;
    olderSeqRef.current += 1;
    sendSeqRef.current += 1;
    sendingRef.current = false;
    loadingOlderRef.current = false;
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      fenceInFlightRequests();
    };
  }, [fenceInFlightRequests]);

  const reportRead = useCallback((
    list: readonly MessagingMessage[],
    epoch = scopeEpochRef.current,
    requestOwner = scopeOwnerRef.current,
  ) => {
    if (!isScopeCurrent(epoch, requestOwner)) return;
    if (!capabilities.canRead || !provider.markRead || !list.length) return;
    if (!isPageVisible()) return;
    const scrollEl = scrollRef.current;
    if (!scrollEl || !isNearBottom(scrollEl)) return;
    const latest = list[list.length - 1];
    if (!latest?.position || latest.position === lastReadPos.current) return;
    const prevRead = lastReadPos.current;
    const pos = latest.position;
    lastReadPos.current = pos;
    void provider.markRead(conversationId, { position: pos }, account).catch(() => {
      if (isScopeCurrent(epoch, requestOwner) && lastReadPos.current === pos) {
        lastReadPos.current = prevRead;
      }
    });
  }, [capabilities.canRead, provider, conversationId, account, isScopeCurrent]);

  const loadLatest = useCallback(async (
    silent = false,
    options?: { scrollToBottomAfter?: boolean },
  ) => {
    const epoch = scopeEpochRef.current;
    const requestOwner = scopeOwnerRef.current;
    if (!isScopeCurrent(epoch, requestOwner)) return;
    const order = ++latestOrderRef.current;
    const primarySeq = silent ? primarySeqRef.current : ++primarySeqRef.current;
    if (!silent) {
      primaryOrderRef.current = order;
      olderSeqRef.current += 1;
      loadingOlderRef.current = false;
      setLoadingOlder(false);
      setLoading(true);
    }
    try {
      const page = await provider.messages(conversationId, { limit: 40, account });
      if (!isScopeCurrent(epoch, requestOwner)) return;
      if (silent) {
        if (order < primaryOrderRef.current || order <= appliedOrderRef.current) return;
      } else if (primarySeqRef.current !== primarySeq || order <= appliedOrderRef.current) {
        return;
      }
      appliedOrderRef.current = order;
      const list = page.messages ?? [];
      if (silent) {
        const wasAtBottom = scrollRef.current ? isNearBottom(scrollRef.current) : atBottomRef.current;
        const merged = mergeLatestMessages(messagesRef.current, list);
        messagesRef.current = merged.messages;
        if (merged.disjoint) {
          olderSeqRef.current += 1;
          loadingOlderRef.current = false;
          setLoadingOlder(false);
        }
        if (options?.scrollToBottomAfter || wasAtBottom) {
          pendingScrollActionRef.current = { kind: "bottom" };
        }
        setMessages(merged.messages);
        if (!merged.preservedOlder) {
          setHasOlder(Boolean(page.has_older));
          setOlderCursor(page.older_cursor || merged.messages[0]?.position);
        }
        setLoading(false);
      } else {
        const fresh = dedupById(list);
        messagesRef.current = fresh;
        pendingScrollActionRef.current = { kind: "bottom" };
        setMessages(fresh);
        setHasOlder(Boolean(page.has_older));
        setOlderCursor(page.older_cursor || fresh[0]?.position);
      }
      setError("");
    } catch (e) {
      if (silent) return;
      if (!isScopeCurrent(epoch, requestOwner)) return;
      if (primarySeqRef.current !== primarySeq || order <= appliedOrderRef.current) return;
      setError(errorText(e));
    } finally {
      if (!silent && isScopeCurrent(epoch, requestOwner) && primarySeqRef.current === primarySeq) {
        setLoading(false);
      }
    }
  }, [provider, conversationId, account, isScopeCurrent]);

  useEffect(() => {
    fenceInFlightRequests();
    scopeOwnerRef.current = owner;
    appliedOrderRef.current = 0;
    primaryOrderRef.current = 0;
    lastReadPos.current = null;
    outboundAttemptRef.current = null;
    messagesRef.current = [];
    atBottomRef.current = true;
    pendingScrollActionRef.current = null;
    setSending(false);
    setLoadingOlder(false);
    setHasOlder(false);
    setOlderCursor(undefined);
    setMessages([]);
    setDraft("");
    setSendUnsupported(false);
    setError("");
    void loadLatest(false);
    return fenceInFlightRequests;
  }, [owner, provider, conversationId, account, loadLatest, fenceInFlightRequests]);

  useEffect(() => {
    const action = pendingScrollActionRef.current;
    pendingScrollActionRef.current = null;
    if (action?.kind === "bottom") {
      scrollToBottom(scrollRef.current);
    } else if (action?.kind === "preserve" && scrollRef.current && action.prevScrollHeight > 0) {
      const delta = scrollRef.current.scrollHeight - action.prevScrollHeight;
      if (delta > 0) {
        try {
          scrollRef.current.scrollTop += delta;
        } catch {
          // Ignore read-only scrollTop stubs in unit tests.
        }
      }
    }
    atBottomRef.current = isNearBottom(scrollRef.current);
    reportRead(messagesRef.current);
  }, [messages, owner, provider, conversationId, account, reportRead]);

  useEffect(() => {
    const syncReadOnWake = () => {
      if (!isPageVisible()) return;
      const nearBottom = isNearBottom(scrollRef.current);
      atBottomRef.current = nearBottom;
      if (nearBottom) {
        reportRead(messagesRef.current);
      }
    };
    document.addEventListener("visibilitychange", syncReadOnWake);
    window.addEventListener("focus", syncReadOnWake);
    window.addEventListener("resize", syncReadOnWake);
    return () => {
      document.removeEventListener("visibilitychange", syncReadOnWake);
      window.removeEventListener("focus", syncReadOnWake);
      window.removeEventListener("resize", syncReadOnWake);
    };
  }, [reportRead]);

  const handleScroll = useCallback(() => {
    const nearBottom = isNearBottom(scrollRef.current);
    atBottomRef.current = nearBottom;
    if (nearBottom) {
      reportRead(messagesRef.current);
    }
  }, [reportRead]);

  // Refresh when the hub broadcasts a `messaging` event for this source/conversation.
  useEffect(() => {
    return onHubEvent("messaging", (ev) => {
      if (ev.source !== source.id) return;
      const convs = Array.isArray(ev.conversations) ? ev.conversations : [];
      if (convs.length === 0 || convs.includes(conversationId)) {
        void loadLatest(true);
      }
    });
  }, [source.id, conversationId, loadLatest]);

  const loadOlder = async () => {
    if (!hasOlder || !olderCursor || loadingOlderRef.current) return;
    const epoch = scopeEpochRef.current;
    const requestOwner = scopeOwnerRef.current;
    if (!isScopeCurrent(epoch, requestOwner)) return;
    const seq = ++olderSeqRef.current;
    loadingOlderRef.current = true;
    setLoadingOlder(true);
    try {
      const page = await provider.messages(conversationId, { before: olderCursor, limit: 40, account });
      if (!isScopeCurrent(epoch, requestOwner) || olderSeqRef.current !== seq) return;
      const batch = page.messages ?? [];
      const prevScrollHeight = scrollRef.current?.scrollHeight ?? 0;
      const next = mergeById(batch, messagesRef.current);
      messagesRef.current = next;
      if (batch.length > 0) {
        pendingScrollActionRef.current = { kind: "preserve", prevScrollHeight };
      }
      setMessages(next);
      setHasOlder(Boolean(page.has_older) && batch.length > 0);
      setOlderCursor(page.older_cursor || batch[0]?.position);
    } catch (e) {
      if (!isScopeCurrent(epoch, requestOwner) || olderSeqRef.current !== seq) return;
      toast(errorText(e), "error");
    } finally {
      if (isScopeCurrent(epoch, requestOwner) && olderSeqRef.current === seq) {
        loadingOlderRef.current = false;
        setLoadingOlder(false);
      }
    }
  };

  const canSubmit = Boolean(draft.trim()) && canCompose && !sending && sender.canSend;

  const handleSend = async () => {
    const text = draft.trim();
    if (!text || !canCompose || sendingRef.current || sending || !sender.canSend) return;
    const useAlternate = isAlternateMessagingSender(sender, source.id);
    const selectedSender = sender.effectiveSelected;
    if (useAlternate && !selectedSender) return;
    if (!useAlternate && !provider.send) return;
    const epoch = scopeEpochRef.current;
    const requestOwner = scopeOwnerRef.current;
    if (!isScopeCurrent(epoch, requestOwner)) return;
    const sentKey = convKey;
    const seq = ++sendSeqRef.current;
    sendingRef.current = true;
    setSending(true);
    try {
      if (useAlternate && selectedSender) {
        const fp = outboundAttemptFingerprint({ selectedSender, text });
        const clientId = outboundAttemptRef.current?.fingerprint === fp
          ? outboundAttemptRef.current.clientId
          : newClientId();
        outboundAttemptRef.current = { fingerprint: fp, clientId };
        await sendMessagingOutbound(source.id, conversationId, {
          selected_sender: selectedSender,
          text,
          client_id: clientId,
          account,
        });
        if (isScopeCurrent(epoch, requestOwner) && convKeyRef.current === sentKey) {
          outboundAttemptRef.current = null;
        }
      } else {
        await provider.send!(conversationId, { client_id: newClientId(), text }, account);
      }
      if (!isScopeCurrent(epoch, requestOwner) || sendSeqRef.current !== seq || convKeyRef.current !== sentKey) return;
      setDraft("");
      await loadLatest(true, { scrollToBottomAfter: true });
      if (isScopeCurrent(epoch, requestOwner) && sendSeqRef.current === seq && convKeyRef.current === sentKey) {
        scrollToBottom(scrollRef.current);
        endRef.current?.scrollIntoView({ block: "end" });
        atBottomRef.current = isNearBottom(scrollRef.current);
        reportRead(messagesRef.current, epoch, requestOwner);
      }
    } catch (e) {
      if (!isScopeCurrent(epoch, requestOwner) || sendSeqRef.current !== seq) return;
      if (useAlternate) {
        if (convKeyRef.current === sentKey && isConfirmedUndeliveredError(e)) {
          outboundAttemptRef.current = null;
        }
        if (shouldInvalidateMessagingSenders(e)) {
          invalidateMessagingSenders(source.id, conversationId);
        }
      }
      if (!useAlternate && convKeyRef.current === sentKey && e instanceof ApiError && (e.code === "unsupported" || e.status === 501)) {
        setSendUnsupported(true);
      } else {
        toast(errorText(e), "error");
      }
    } finally {
      if (isScopeCurrent(epoch, requestOwner) && sendSeqRef.current === seq) {
        sendingRef.current = false;
        setSending(false);
      }
    }
  };

  if (loading && !messages.length) {
    return <div className="p-5"><Loading label={t("messages.loading_source", { name: source.name })} /></div>;
  }

  if (error && !messages.length) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 p-6 text-center">
        <Icon name="alertCircle" size={20} className="text-orange" />
        <p className="max-w-[340px] text-tree-row text-ink-2">{error}</p>
        <Button tone="secondary" icon="retry" onClick={() => void loadLatest(false)}>
          {t("messages.retry")}
        </Button>
      </div>
    );
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div ref={scrollRef} onScroll={handleScroll} className="min-h-0 flex-1 overflow-y-auto px-4 py-4 sm:px-6">
        <div className="mx-auto flex max-w-[760px] flex-col gap-3">
          {hasOlder && (
            <div className="flex justify-center pb-1">
              <Button tone="secondary" busy={loadingOlder} onClick={() => void loadOlder()}>
                {t("messages.load_earlier")}
              </Button>
            </div>
          )}
          {messages.length === 0 ? (
            <div className="py-12 text-center text-tree-row text-ink-3">
              {t("messages.empty_conversation")}
            </div>
          ) : (
            messages.map((m) => (
              <MessageRow
                key={m.id}
                message={m}
                sourceId={source.id}
                account={account}
                showReactions={capabilities.hasReactions}
                showThreads={capabilities.hasThreads}
              />
            ))
          )}
          <div ref={endRef} />
        </div>
      </div>

      {canCompose ? (
        <div className="shrink-0 border-t border-line bg-surface px-4 py-3 sm:px-6">
          <div className="mx-auto max-w-[760px]">
            {sender.hasOptions && (
              <div className="mb-1.5 flex flex-wrap items-center gap-1.5">
                <OutboundSenderPicker selection={sender} variant="chip" disabled={sending} />
              </div>
            )}
            <div className="flex items-end gap-2">
              <textarea
                value={draft}
                onChange={(e) => setDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey && !e.altKey && !e.nativeEvent.isComposing) {
                    e.preventDefault();
                    void handleSend();
                  }
                }}
                rows={1}
                placeholder={t("messages.composer_placeholder", { name: source.name })}
                aria-label={t("messages.composer_placeholder", { name: source.name })}
                className="max-h-32 min-h-[38px] flex-1 resize-none rounded-control bg-field px-3 py-2 text-sm leading-[1.57] text-ink outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
              />
              <Button
                tone="primary"
                icon="send"
                busy={sending}
                disabled={!canSubmit}
                onClick={() => void handleSend()}
              >
                {t("messages.send")}
              </Button>
            </div>
          </div>
        </div>
      ) : (
        <div
          data-testid="messaging-readonly-notice"
          className="flex min-h-7 shrink-0 items-center justify-center gap-1.5 border-t border-line bg-inset px-4 py-2.5 text-label text-ink-3"
        >
          <Icon name="lock" size={12} className="shrink-0" />
          <span>{t("messages.read_only_notice", { name: source.name })}</span>
        </div>
      )}
    </div>
  );
}

function MessageRow({
  message: m,
  sourceId,
  account,
  showReactions,
  showThreads,
}: {
  message: MessagingMessage;
  sourceId: string;
  account?: string;
  showReactions: boolean;
  showThreads: boolean;
}) {
  if (m.sender?.kind === "system") {
    return (
      <div className="py-1 text-center text-submeta text-ink-3">
        {m.text || m.parts?.map((p) => ("text" in p && p.text ? p.text : "")).join("")}
      </div>
    );
  }
  const avatar = messagingAvatarUrl(sourceId, m.sender ?? {}, account);
  const senderName = m.sender?.name || "?";
  const timeText = m.created_at ? clock(m.created_at) : "";
  const reactions = showReactions ? (m.reactions ?? []) : [];

  return (
    <div className={cx("flex gap-2.5", m.mine ? "flex-row-reverse" : "flex-row")}>
      <div className="flex size-8 shrink-0 items-center justify-center overflow-hidden rounded-full bg-field text-submeta font-medium text-ink-2">
        {avatar ? <SignedImg src={avatar} alt={senderName} className="size-full object-cover" /> : (firstCharacter(senderName).toUpperCase() || "?")}
      </div>
      <div className={cx("flex max-w-[78%] min-w-0 flex-col gap-1", m.mine ? "items-end" : "items-start")}>
        <div className="flex items-center gap-2 text-submeta text-ink-3">
          <span className="font-medium text-ink-2">{senderName}</span>
          {timeText && <span className="tabular-nums">{timeText}</span>}
          {m.edited && <span>{t("messages.edited")}</span>}
          {m.state === "pending" && <Spinner />}
        </div>
        {m.reply_to && (
          <div className="rounded-[8px] border-l-2 border-line-strong bg-field px-2.5 py-1 text-submeta text-ink-3">
            {m.reply_to.sender_name ? `${m.reply_to.sender_name}: ` : ""}{m.reply_to.summary}
          </div>
        )}
        <div
          className={cx(
            "rounded-[14px] px-3.5 py-2 text-sm leading-[1.57] break-words",
            m.mine ? "bg-accent-tint text-ink" : "bg-surface text-ink shadow-card",
          )}
        >
          {m.recalled && (!m.parts || !m.parts.length) ? (
            <span className="italic text-ink-3">{t("messages.recalled")}</span>
          ) : m.parts?.length ? (
            <div className="flex flex-col gap-1.5">
              {groupMessageParts(m.parts).map((group, idx) => (
                <PartView key={idx} group={group} sourceId={sourceId} account={account} />
              ))}
            </div>
          ) : (
            <span className="whitespace-pre-wrap">{m.text}</span>
          )}
        </div>
        {reactions.length > 0 && (
          <div className="flex flex-wrap gap-1 pt-0.5">
            {reactions.map((r) => (
              <span
                key={r.key}
                className={cx(
                  "rounded-full px-2 py-0.5 text-submeta tabular-nums",
                  r.mine ? "bg-accent-tint text-accent-ink" : "bg-field text-ink-2",
                )}
              >
                {r.key} {r.count}
              </span>
            ))}
          </div>
        )}
        {showThreads && m.thread && m.thread.count > 0 && (
          <span className="text-submeta text-ink-3">
            {t("messages.thread_replies", { count: m.thread.count })}
          </span>
        )}
      </div>
    </div>
  );
}

/** The body of a structured message: grouped blocks (paragraphs, list items, quotes) and standalone parts. */
export function MessageParts({
  parts,
  sourceId,
  account,
}: {
  parts: MessagingPart[];
  sourceId: string;
  account?: string;
}) {
  return (
    <div className="flex flex-col gap-1.5">
      {groupMessageParts(parts).map((group, idx) =>
        cloneElement(PartView({ group, sourceId, account }) as ReactElement, { key: idx }),
      )}
    </div>
  );
}

const LIST_INDENT_CLASSES = ["", "pl-4", "pl-8", "pl-12", "pl-16", "pl-20", "pl-24", "pl-28", "pl-32"];

function listIndentClass(level: number): string {
  return LIST_INDENT_CLASSES[Math.min(level, LIST_INDENT_CLASSES.length - 1)] ?? "";
}

function blockClass(block: string): string {
  switch (block) {
    case "heading1":
      return "text-card-title font-semibold";
    case "heading2":
      return "text-sm font-semibold";
    case "heading3":
      return "text-sm font-semibold";
    case "quote":
      return "text-ink-2";
    default:
      return "";
  }
}

function markClass(part: MessagingPart): string {
  const marks = (part as { marks?: readonly string[] }).marks ?? [];
  return cx(
    marks.includes("bold") && "font-semibold",
    marks.includes("italic") && "italic",
    marks.includes("underline") && "underline",
    marks.includes("strike") && "line-through",
    marks.includes("code") && "font-mono text-meta",
  );
}

function PartView({
  part: single,
  group,
  sourceId,
  account,
}: {
  part?: MessagingPart;
  group?: MessagingPartGroup;
  sourceId: string;
  account?: string;
}) {
  if (group && group.block) {
    return (
      <div
        data-message-block={group.block}
        data-message-level={group.level}
        className={cx("min-w-0", blockClass(group.block), group.block === "list_item" && listIndentClass(group.level))}
      >
        <span className="whitespace-pre-wrap">
          {group.marker && <span className="tabular-nums text-ink-3">{group.marker}</span>}
          {group.parts.map((part, idx) =>
            cloneElement(PartView({ part, sourceId, account }) as ReactElement, { key: idx }),
          )}
        </span>
      </div>
    );
  }
  const part = group ? group.parts[0] : single;
  if (!part) return null;
  const marks = markClass(part);
  switch (part.kind) {
    case "text": {
      const safe = part.url ? safeWebURL(part.url) : undefined;
      if (safe) {
        return (
          <a href={safe} target="_blank" rel="noreferrer" className={cx("text-accent underline", marks)}>
            {part.text}
          </a>
        );
      }
      return <span className={cx("whitespace-pre-wrap", marks)}>{part.text}</span>;
    }
    case "link": {
      const safe = safeWebURL(part.url);
      return safe ? (
        <a href={safe} target="_blank" rel="noreferrer" className={cx("text-accent underline", marks)}>
          {part.text || part.url}
        </a>
      ) : (
        <span className={marks}>{part.text || part.url}</span>
      );
    }
    case "mention":
      return <span className={cx("font-medium text-accent", marks)}>{part.text}</span>;
    case "emoji":
      return <span className={marks}>{part.text}</span>;
    case "image":
    case "sticker": {
      const src = messagingMediaUrl(sourceId, part.media, account);
      return src ? (
        <SignedImg src={src} alt={part.text || ""} className="max-h-72 max-w-full rounded-[8px] object-contain" />
      ) : null;
    }
    case "file":
      return (
        <div className="flex items-center gap-2 rounded-[8px] bg-field px-2.5 py-1.5 text-submeta text-ink">
          <FileGlyph name={part.name ?? ""} size={14} />
          <span className="truncate">{part.name}</span>
        </div>
      );
    case "code":
      return (
        <pre className="overflow-x-auto rounded-[8px] bg-field p-2.5 text-xs leading-snug text-ink">
          <code>{part.text}</code>
        </pre>
      );
    case "divider":
      return <hr className="my-1 border-line" />;
    case "share":
      return (
        <div className="rounded-[8px] border border-line bg-field px-2.5 py-2">
          <div className="text-meta font-medium text-ink">{part.title}</div>
          {part.subtitle && <div className="text-submeta text-ink-3">{part.subtitle}</div>}
        </div>
      );
    case "forward":
      return (
        <div className="rounded-[8px] border border-line bg-field px-2.5 py-2">
          <div className="text-meta font-medium text-ink">{part.title}</div>
          {(part.previews ?? []).slice(0, 3).map((p, i) => (
            <div key={i} className="truncate text-submeta text-ink-3">
              {p.sender_name ? `${p.sender_name}: ` : ""}{p.text}
            </div>
          ))}
        </div>
      );
    case "system":
      return <span className="text-submeta text-ink-3">{part.text}</span>;
    default:
      return "text" in part && typeof part.text === "string" && part.text ? <span>{part.text}</span> : null;
  }
}
