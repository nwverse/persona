// Shared Hub group collaboration & Feishu roundtable template controls (#18605, #24839).
// Used by both Settings v2 (`NotificationsMessagesCard`) and legacy `MessagesSettings`.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import {
  collabLarkSetting,
  collabSetting,
  listCollabGroups,
  setCollabEnabled,
  setCollabLark,
  type CollabGroup,
  type CollabLarkBinding,
  type CollabLarkChange,
  type CollabLarkRequest,
  type CollabLarkSetting,
} from "../../lib/collab";
import { messagingSourcesStore } from "../../lib/messaging-sources";
import { useStore } from "../../lib/store";
import { Button, Dialog, cx, toast } from "../../ui/atoms";
import { Group, Row, RowFailed, SettingMetaBadge, SettingsHint, settingsFieldClass, Switch } from "./SettingsParts";

type CollabState =
  | { status: "loading" }
  | { status: "unavailable" }
  | { status: "ready"; credential: string; enabled: boolean; writable: boolean; busy: boolean };

/**
 * Hub-wide group collaboration toggle plus Feishu roundtable template group controls.
 * - `grouped`: wraps rows in a standalone `<Group>` (legacy `MessagesSettings`).
 * - `hideWhenUnavailable`: hides the rows cleanly when the Hub lacks `/settings/collab` (404)
 *   or denies access (403) so Settings v2 never leaves a dead switch.
 */
export function CollabSettingsRows({
  grouped = false,
  hideWhenUnavailable = false,
}: {
  grouped?: boolean;
  hideWhenUnavailable?: boolean;
}) {
  const readOnlySession = useStore((s) => s.readOnlySession);
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const credentialRef = useRef(credential);
  credentialRef.current = credential;
  const [state, setState] = useState<CollabState>({ status: "loading" });

  useEffect(() => {
    const gen = credential;
    let live = true;
    setState({ status: "loading" });
    collabSetting()
      .then((s) => {
        if (!live || credentialRef.current !== gen) return;
        if (!s || typeof s.enabled !== "boolean") {
          setState({ status: "unavailable" });
          return;
        }
        setState({
          status: "ready",
          credential: gen,
          enabled: s.enabled,
          writable: s.writable !== false,
          busy: false,
        });
      })
      .catch(() => {
        if (live && credentialRef.current === gen) setState({ status: "unavailable" });
      });
    return () => {
      live = false;
    };
  }, [credential]);

  const ready = state.status === "ready" && state.credential === credential;
  if (hideWhenUnavailable && !ready) return null;

  const enabled = ready ? state.enabled : false;
  const busy = ready ? state.busy : false;
  const canWrite = ready && state.writable && !readOnlySession;

  const change = (next: boolean) => {
    if (!canWrite || busy || credentialOwner() !== credential) return;
    const gen = credential;
    setState({ status: "ready", credential: gen, enabled: next, writable: true, busy: true });
    setCollabEnabled(next)
      .then((s) => {
        if (credentialRef.current !== gen) return;
        setState({
          status: "ready",
          credential: gen,
          enabled: s.enabled,
          writable: s.writable !== false,
          busy: false,
        });
        void messagingSourcesStore.refresh();
      })
      .catch((e) => {
        if (credentialRef.current !== gen) return;
        setState((prev) =>
          prev.status === "ready" ? { ...prev, enabled: !next, busy: false } : prev,
        );
        toast(errorText(e), "error");
      });
  };

  const rows = (
    <>
      <Row
        icon={grouped ? undefined : "users"}
        anchor="messages-collab"
        label={
          grouped ? (
            t("settings-messages.collab_label")
          ) : (
            <span className="inline-flex flex-wrap items-center gap-1.5">
              <span>{t("settings-messages.collab_label")}</span>
              <SettingMetaBadge kind="server" />
            </span>
          )
        }
        hint={t("settings-messages.collab_hint")}
        wrapHint
      >
        <Switch
          on={enabled}
          disabled={!canWrite || busy}
          onChange={change}
          label={t("settings-messages.collab_label")}
        />
      </Row>
      {ready && enabled && !busy && (
        <CollabLarkRows key={`${credential}-${canWrite}`} canWrite={canWrite} credential={credential} showIcons={!grouped} />
      )}
    </>
  );

  if (grouped) {
    return (
      <Group
        title={t("settings-messages.collab_group")}
        anchor="messages-collab"
        footer={t("settings-messages.collab_footer")}
      >
        {rows}
      </Group>
    );
  }

  return rows;
}

/** Roundtables from Feishu groups (#24839): off by default; needs a template group with a chair and another Agent. */
function CollabLarkRows({
  canWrite,
  credential,
  showIcons,
}: {
  canWrite: boolean;
  credential: string;
  showIcons: boolean;
}) {
  const [lark, setLark] = useState<CollabLarkSetting | null>(null);
  const [groups, setGroups] = useState<CollabGroup[] | null>(null);
  const [reload, setReload] = useState(0);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [review, setReview] = useState<LarkReview | null>(null);
  const saving = useRef(false);

  useEffect(() => {
    let live = true;
    setBusy(true);
    setFailed(false);
    // The owner can still revoke access if the template list is unavailable.
    Promise.all([collabLarkSetting(), listCollabGroups().catch(() => null)])
      .then(([s, g]) => {
        if (!live || credentialOwner() !== credential) return;
        setLark(typeof s?.enabled === "boolean" ? s : null);
        setGroups(Array.isArray(g?.groups) ? g.groups : null);
      })
      .catch((error) => {
        if (!live || credentialOwner() !== credential) return;
        setLark(null);
        if (!(error instanceof ApiError && [403, 404].includes(error.status))) setFailed(true);
      })
      .finally(() => {
        if (live) setBusy(false);
      });
    return () => { live = false; };
  }, [credential, reload]);

  const refresh = () => {
    setReview(null);
    setReload((n) => n + 1);
  };
  if (failed) return <RowFailed text={t("settings-messages.collab_lark_read_failed")} retry={t("settings.retry")} onRetry={refresh} />;
  if (!lark) return null;

  const scoped = Array.isArray(lark.requests) && Array.isArray(lark.bindings);
  const hasTemplate = Boolean(lark.template_group_id?.trim());
  const templateMissingFromList = hasTemplate && !groups?.some((g) => g.id === lark.template_group_id);
  const disabled = !canWrite || busy;

  const save = async (input: CollabLarkChange) => {
    if (disabled || saving.current || credentialOwner() !== credential) return;
    if (!scoped && !("enabled" in input && input.enabled === false)) return;
    saving.current = true;
    setBusy(true);
    try {
      const next = await setCollabLark(input);
      if (credentialOwner() !== credential) return;
      if (typeof next?.enabled !== "boolean") {
        setLark(null);
        refresh();
        return;
      }
      setReview(null);
      setLark(next);
      setBusy(false);
    } catch {
      if (credentialOwner() !== credential) return;
      // A write may have succeeded even when its reply was lost. Discard the old authorization
      // and read a fresh snapshot. Never retry a send or restore its old confirmation dialog.
      toast(t("settings-messages.collab_lark_write_failed"), "error");
      setLark(null);
      refresh();
    } finally {
      saving.current = false;
    }
  };

  const configure = (input: CollabLarkChange) => {
    if (lark.enabled && scoped && (lark.requests?.length || lark.bindings?.length)) {
      setReview({ type: "reset", input });
    } else {
      void save(input);
    }
  };

  return (
    <>
      <Row
        icon={showIcons ? "chat" : undefined}
        anchor="messages-collab-lark"
        label={t("settings-messages.collab_lark_label")}
        hint={scoped ? t("settings-messages.collab_lark_hint") : t("settings-messages.collab_lark_legacy")}
        wrapLabel
        wrapHint
      >
        <Switch
          on={lark.enabled}
          disabled={disabled || (!lark.enabled && (!scoped || !hasTemplate || templateMissingFromList))}
          onChange={(on) => configure(on ? { enable_requests: true, template_group_id: lark.template_group_id } : { enabled: false })}
          label={t("settings-messages.collab_lark_label")}
        />
      </Row>
      <Row
        anchor="messages-collab-lark-template"
        label={t("settings-messages.collab_lark_template")}
        hint={t("settings-messages.collab_lark_template_hint")}
        wrapHint
        wrapLabel
        indented
        stackOnNarrow
      >
        <select
          value={lark.template_group_id}
          disabled={disabled || !scoped || !groups}
          onChange={(e) => configure({ template_group_id: e.target.value })}
          className={cx(settingsFieldClass, "min-w-40 max-sm:w-full")}
          aria-label={t("settings-messages.collab_lark_template")}
        >
          <option value="" disabled={lark.enabled}>{t("settings-messages.collab_lark_template_none")}</option>
          {templateMissingFromList && (
            <option value={lark.template_group_id}>{lark.template_group_id}</option>
          )}
          {groups?.map((g) => (
            <option key={g.id} value={g.id}>
              {g.name}
            </option>
          ))}
        </select>
      </Row>
      {!groups && scoped && !busy && (
        <RowFailed text={t("settings-messages.collab_lark_groups_failed")} retry={t("settings.retry")} onRetry={refresh} />
      )}
      {lark.enabled && scoped && canWrite && (
        <>
          <Row label={t("settings-messages.collab_lark_access")} hint={t("settings-messages.collab_lark_commands")} wrapLabel wrapHint indented stackOnNarrow>
            <Button disabled={busy} busy={busy && !review} icon="retry" onClick={refresh}>
              {t("settings-messages.collab_lark_refresh")}
            </Button>
          </Row>
          {lark.requests?.map((request) => (
            <Row key={request.id} label={t("settings-messages.collab_lark_pending")} hint={<Destination target={request} />} wrapLabel wrapHint indented stackOnNarrow>
              <Button disabled={busy} onClick={() => setReview({ type: "request", request })}>
                {t("settings-messages.collab_lark_review_request")}
              </Button>
            </Row>
          ))}
          {lark.bindings?.map((binding) => (
            <Row key={binding.id} label={t("settings-messages.collab_lark_approved")} hint={
              <>
                <Destination target={binding} />
                {binding.delivery_failed && <span className="block text-orange">{t("settings-messages.collab_lark_delivery_failed")}</span>}
              </>
            } wrapLabel wrapHint indented stackOnNarrow>
              <div className="flex flex-wrap items-center gap-2">
                {binding.summary && (
                  <Button disabled={busy} onClick={() => setReview({ type: "summary", binding })}>
                    {t("settings-messages.collab_lark_review_summary")}
                  </Button>
                )}
                <Button disabled={busy} tone="quiet" onClick={() => setReview({ type: "revoke", binding })}>
                  {t("settings-messages.collab_lark_review_revoke")}
                </Button>
              </div>
            </Row>
          ))}
          {!lark.requests?.length && !lark.bindings?.length && <SettingsHint>{t("settings-messages.collab_lark_empty")}</SettingsHint>}
        </>
      )}
      {review && canWrite && scoped && (
        <LarkReviewDialog review={review} busy={busy} save={save} cancel={() => setReview(null)} />
      )}
    </>
  );
}

type LarkReview =
  | { type: "request"; request: CollabLarkRequest }
  | { type: "summary" | "revoke"; binding: CollabLarkBinding }
  | { type: "reset"; input: CollabLarkChange };

function knownDestination(target: CollabLarkBinding | CollabLarkRequest) {
  return Boolean(target.id && target.chat_id && target.root_id && (target.mode === "chat" || target.mode === "topic"));
}

function Destination({ target }: { target: CollabLarkBinding | CollabLarkRequest }) {
  if (!knownDestination(target)) return <span className="text-orange">{t("settings-messages.collab_lark_unknown")}</span>;
  return (
    <div className="break-all">
      {target.chat_name && <bdi className="text-ink">{target.chat_name}</bdi>}
      <div>{t("settings-messages.collab_lark_chat", { chat: target.chat_id })}</div>
      <div>
        {target.mode === "topic"
          ? t("settings-messages.collab_lark_thread", { root: target.root_id })
          : t("settings-messages.collab_lark_reply", { root: target.root_id })}
      </div>
    </div>
  );
}

function LarkReviewDialog({ review, busy, save, cancel }: {
  review: LarkReview;
  busy: boolean;
  save: (input: CollabLarkChange) => void;
  cancel: () => void;
}) {
  let title: string;
  let body: React.ReactNode;
  let actions: React.ReactNode;
  switch (review.type) {
    case "request": {
      const { request } = review;
      title = t("settings-messages.collab_lark_request_title");
      body = (
        <>
          <Destination target={request} />
          <div className="rounded-control bg-inset p-3">
            <p dir="auto" className="whitespace-pre-wrap break-words text-ink">{request.topic}</p>
            <p className="mt-1 break-words">{request.members?.join(", ")}</p>
          </div>
          <p>{t("settings-messages.collab_lark_allow_hint")}</p>
        </>
      );
      actions = (
        <>
          <Button disabled={busy} tone="danger" onClick={() => save({ reject_request: request.id })}>{t("settings-messages.collab_lark_deny")}</Button>
          <Button disabled={busy || !knownDestination(request) || !request.members?.length} tone="primary" onClick={() => save({ approve_request: request.id })}>{t("settings-messages.collab_lark_approve")}</Button>
        </>
      );
      break;
    }
    case "summary": {
      const { binding } = review;
      const summary = binding.summary;
      if (!summary) return null;
      title = t("settings-messages.collab_lark_summary_title");
      body = (
        <>
          <Destination target={binding} />
          <p dir="auto" className="rounded-control bg-inset p-3 whitespace-pre-wrap break-words text-ink">{summary.text}</p>
          <p>{t("settings-messages.collab_lark_summary_hint")}</p>
        </>
      );
      actions = (
        <>
          <Button disabled={busy} tone="danger" onClick={() => save({ discard_summary: summary.id })}>{t("settings-messages.collab_lark_discard")}</Button>
          <Button disabled={busy || !knownDestination(binding) || !summary.id || !summary.text} tone="primary" onClick={() => save({ share_summary: summary.id })}>{t("settings-messages.collab_lark_share")}</Button>
        </>
      );
      break;
    }
    case "revoke":
      title = t("settings-messages.collab_lark_revoke_title");
      body = <><Destination target={review.binding} /><p>{t("settings-messages.collab_lark_revoke_hint")}</p></>;
      actions = <Button disabled={busy} tone="danger" onClick={() => save({ revoke_binding: review.binding.id })}>{t("settings-messages.collab_lark_revoke")}</Button>;
      break;
    case "reset":
      title = t("settings-messages.collab_lark_reset_title");
      body = <p>{t("settings-messages.collab_lark_reset_hint")}</p>;
      actions = <Button disabled={busy} tone="danger" onClick={() => save(review.input)}>{t("settings-messages.collab_lark_reset")}</Button>;
      break;
  }

  return (
    <Dialog open title={title} onClose={() => { if (!busy) cancel(); }} footer={
      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button tone="quiet" disabled={busy} onClick={cancel}>{t("common.cancel")}</Button>
        {busy ? <span role="status">{t("settings-messages.collab_lark_saving")}</span> : actions}
      </div>
    }>
      <div className="space-y-3 text-meta leading-relaxed text-ink-2">{body}</div>
    </Dialog>
  );
}
