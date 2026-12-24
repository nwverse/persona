import { deleteConversation, readDashboardCount } from "../lib/conversation-delete-action";
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { errorText } from "../lib/api";
import { isConversationPinned } from "../lib/assistant-conversation-pins";
import { isBackgroundSupervisor } from "../lib/background-supervisor";
import { conversationDeleteAllowed, CONVERSATION_DELETE_FEATURE, CONVERSATION_DELETE_PREVIEW_FEATURE } from "../lib/conversation-delete";
import { getSession, getState, useStore } from "../lib/store";
import { sessionTitle } from "../lib/format";
import type { Session } from "../lib/types";
import { Button, Dialog } from "../ui/atoms";

export interface DeleteConversationDialogDeps {
  /** Read the latest session snapshot (defaults to `store.getSession`). */
  getSession?: (machineId: string, sessionId: string) => Session | undefined;
  /** Subscribe to deletion/session changes (bypasses `useStore` when supplied). */
  subscribe?: (listener: () => void) => () => void;
  /** Explicit controlled deletion state (bypasses `useStore` and `subscribe` when supplied). */
  isDeleted?: boolean;
  /** Determine whether deletion is allowed for `current` (defaults to `store.getState()` + `conversationDeleteAllowed`). */
  canDelete?: (current: Session) => boolean;
  readDashboardCount?: typeof readDashboardCount;
  /** Perform the deletion request (defaults to `lib/conversation-delete-action.ts`'s `deleteConversation`). */
  deleteConversation?: (current: Session) => Promise<void>;
  /** Format thrown errors for display (defaults to `api.errorText`). */
  formatError?: (error: unknown) => string;
}

export interface DeleteConversationDialogProps {
  s: Session;
  onClose: () => void;
  deps?: DeleteConversationDialogDeps;
}

export interface DeleteConversationDialogViewProps {
  s: Session;
  busy: boolean;
  dashboardCount?: number | null | "loading";
  error: string;
  onClose: () => void;
  onConfirm: () => void;
}

function defaultCanDelete(current: Session, target: Session): boolean {
  const state = getState();
  return conversationDeleteAllowed(current, {
    supported: !!state.assistant && state.features.includes(CONVERSATION_DELETE_FEATURE),
    main: state.assistant?.main === target.session_id,
    builtIn: isBackgroundSupervisor(state.assistant, target.session_id),
    pending: state.interactions.some((ix) => ix.machine_id === target.machine_id && ix.session_id === target.session_id),
    pinned: isConversationPinned(state.assistant, target.session_id),
    leader: Boolean(state.assistant?.leaders?.includes(target.session_id)),
  });
}

/** Pure presentational view for the conversation deletion confirmation dialog. */
export function DeleteConversationDialogView({ s, busy, error, dashboardCount, onClose, onConfirm }: DeleteConversationDialogViewProps) {
  return <Dialog open title={t("conversation-delete.delete_title", { title: sessionTitle(s) })} onClose={() => !busy && onClose()} footer={<>
    <Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
    <Button tone="danger" icon="trash" busy={busy} disabled={dashboardCount === "loading"} onClick={onConfirm}>{t("conversation-delete.delete_confirm")}</Button>
  </>}>
    <p className="text-meta leading-relaxed text-ink-2">{t("conversation-delete.delete_body")}</p>
    {dashboardCount !== undefined && <p role="status" className="mt-3 text-meta leading-relaxed text-ink-2">
      {dashboardCount === "loading" ? t("conversation-delete.dashboards_loading") :
        dashboardCount === null ? t("conversation-delete.dashboards_unavailable") :
        t("conversation-delete.dashboards_removed", { count: dashboardCount })}
    </p>}
    {error && <p role="alert" className="mt-3 text-meta text-red">{error}</p>}
  </Dialog>;
}

export function DeleteConversationDialog({ s, onClose, deps }: DeleteConversationDialogProps) {
  if (deps?.isDeleted !== undefined) {
    return <DeleteConversationDialogBody s={s} onClose={onClose} deps={deps} deleted={deps.isDeleted} />;
  }
  if (deps?.subscribe) {
    return <SubscribedDeleteConversationDialog s={s} onClose={onClose} deps={deps} subscribe={deps.subscribe} />;
  }
  if (deps?.getSession) {
    return <DeleteConversationDialogBody s={s} onClose={onClose} deps={deps} deleted={deps.getSession(s.machine_id, s.session_id)?.deleted === true} />;
  }
  return <DefaultStoreDeleteConversationDialog s={s} onClose={onClose} deps={deps} />;
}

function DefaultStoreDeleteConversationDialog({ s, onClose, deps }: DeleteConversationDialogProps) {
  const deleted = useStore(() => getSession(s.machine_id, s.session_id)?.deleted === true);
  const supportsPreview = useStore((state) => state.features.includes(CONVERSATION_DELETE_PREVIEW_FEATURE));
  return <DeleteConversationDialogBody s={s} onClose={onClose} deps={deps} deleted={deleted}
    readCount={deps?.readDashboardCount ?? (supportsPreview ? readDashboardCount : undefined)} />;
}

function SubscribedDeleteConversationDialog({ s, onClose, deps, subscribe }: DeleteConversationDialogProps & { subscribe: (listener: () => void) => () => void }) {
  const readSession = deps?.getSession ?? getSession;
  const getSnapshot = useCallback(
    () => readSession(s.machine_id, s.session_id)?.deleted === true,
    [readSession, s.machine_id, s.session_id],
  );
  const deleted = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
  return <DeleteConversationDialogBody s={s} onClose={onClose} deps={deps} deleted={deleted} />;
}

function DeleteConversationDialogBody({ s, onClose, deps, deleted, readCount = deps?.readDashboardCount }: DeleteConversationDialogProps & { deleted: boolean; readCount?: typeof readDashboardCount }) {
  const scopeKey = JSON.stringify([s.machine_id, s.session_id, s.manager ?? ""]);
  const [scope, setScope] = useState<{ key: string; epoch: number }>(() => ({ key: scopeKey, epoch: 1 }));
  const [busyEpoch, setBusyEpoch] = useState<number | null>(null);
  const [errorState, setErrorState] = useState<{ epoch: number; message: string } | null>(null);
  const [dashboardCount, setDashboardCount] = useState<number | null | "loading">("loading");
  if (scope.key !== scopeKey) {
    setScope({ key: scopeKey, epoch: scope.epoch + 1 });
    setDashboardCount("loading");
    setBusyEpoch(null);
    setErrorState(null);
  }
  const activeEpoch = useRef(0);
  const requestSeq = useRef(0);
  const pending = useRef<{ epoch: number; seq: number } | null>(null);
  const onCloseRef = useRef(onClose);
  useLayoutEffect(() => { onCloseRef.current = onClose; }, [onClose]);
  useLayoutEffect(() => {
    activeEpoch.current = scope.epoch;
    return () => {
      activeEpoch.current = 0;
      if (pending.current?.epoch === scope.epoch) pending.current = null;
    };
  }, [scope.epoch]);
  useEffect(() => { if (deleted) onCloseRef.current(); }, [deleted, scope.epoch]);

  const { machine_id, session_id, manager } = s;
  useEffect(() => {
    if (deleted || !readCount) return;
    let current = true;
    readCount({ machine_id, session_id, manager }).then(
      (count) => { if (current) setDashboardCount(count); },
      () => { if (current) setDashboardCount(null); },
    );
    return () => { current = false; };
  }, [deleted, machine_id, session_id, manager, readCount]);

  const busy = busyEpoch === scope.epoch;
  const error = errorState?.epoch === scope.epoch ? errorState.message : "";

  const remove = async () => {
    const runEpoch = scope.epoch;
    if (pending.current?.epoch === runEpoch || activeEpoch.current !== runEpoch) return;
    const readSession = deps?.getSession ?? getSession;
    const current = readSession(s.machine_id, s.session_id) ?? s;
    const allowed = deps?.canDelete ? deps.canDelete(current) : defaultCanDelete(current, s);
    if (!allowed) {
      setErrorState({ epoch: runEpoch, message: t("conversation-delete.delete_unavailable") });
      return;
    }
    const runSeq = ++requestSeq.current;
    pending.current = { epoch: runEpoch, seq: runSeq };
    const isCurrent = () => activeEpoch.current === runEpoch && pending.current?.seq === runSeq;
    setBusyEpoch(runEpoch);
    setErrorState(null);
    const runDelete = deps?.deleteConversation ?? deleteConversation;
    const formatError = deps?.formatError ?? errorText;
    try {
      await runDelete(current);
      if (!isCurrent()) return;
      pending.current = null;
      setBusyEpoch(null);
      onCloseRef.current();
    } catch (e) {
      if (!isCurrent()) return;
      pending.current = null;
      setBusyEpoch(null);
      setErrorState({ epoch: runEpoch, message: formatError(e) });
    } finally {
      if (pending.current?.seq === runSeq) pending.current = null;
      if (activeEpoch.current === runEpoch) setBusyEpoch((cur) => (cur === runEpoch ? null : cur));
    }
  };

  return <DeleteConversationDialogView s={s} dashboardCount={readCount ? dashboardCount : undefined} busy={busy} error={error} onClose={onClose} onConfirm={() => void remove()} />;
}
