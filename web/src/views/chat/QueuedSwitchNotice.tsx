import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { findAssistantLauncher } from "../../lib/assistant-models";
import { ASSISTANT_SEGMENTS_FEATURE, cancelQueuedSwitch, conversationSwitchPhase, conversationSwitchState, QUEUED_SWITCH_EVENT, sharedConversationSwitchState, switchAnnounced, type ConversationSwitchState, type QueuedSwitch } from "../../lib/conversation-switch";
import { executionMachineId } from "../../lib/mesh";
import { providerTitle } from "../../lib/provider-titles";
import { effortTitle } from "../../lib/session-actions";
import { assistantLaunchers, modelLabel, useModelLists } from "../../lib/session-models";
import { archiveBusy, useArchived } from "../../lib/agent-archive-state";
import { hubHas, useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Button, toast } from "../../ui/atoms";

/** While a switch waits, and while the chat is busy, also with a question or background work: another device may queue,
 *  change or cancel one. An idle chat whose last reading failed asks again, each time later; a turn starts that anew. */
const WAITING_READ_MS = 4_000;
const WORKING_READ_MS = 15_000;

/** The target as its person chose it: the computer when it is another one, the connection, the model, the effort. */
function useTargetName(session: Session, waiting: QueuedSwitch | undefined): string {
  useModelLists();
  const computer = useStore((s) => s.machines?.find((m) => m.id === waiting?.machine_id)?.name);
  if (!waiting) return "";
  const { info } = assistantLaunchers(executionMachineId(session));
  const launcher = findAssistantLauncher(info, waiting.launcher);
  return [
    waiting.machine_id !== executionMachineId(session) && (computer || waiting.machine_id),
    launcher ? providerTitle(launcher) : providerTitle({ name: waiting.launcher }),
    waiting.model && waiting.model !== "default" ? modelLabel(waiting.model) : t("chat-modelpill.default_model"),
    waiting.effort && effortTitle(waiting.effort),
  ].filter(Boolean).join(" · ");
}

/** Only a chat that can switch asks: its hub has segments, and it is not archived, read-only or another person's. */
export function QueuedSwitchNotice(props: { session: Session; history?: string }) {
  const segments = useStore((s) => hubHas(s.features, ASSISTANT_SEGMENTS_FEATURE));
  const readOnly = useStore((s) => s.readOnlySession);
  const { session } = props;
  const archived = useArchived(session.machine_id, session.session_id);
  return segments && !readOnly && !session.guest && !archived
    ? <Notice key={`${session.machine_id}/${session.session_id}`} {...props} /> : null;
}

/** A switch chosen while the chat worked (docs/protocol/protocol.md "Queuing a switch behind the current work"): what it
 *  will switch to, with Cancel, and why when it could not. The hub keeps it; every open page reads the same one. */
function Notice({ session, history }: { session: Session; history?: string }) {
  const { machine_id: mid, session_id: sid } = session;
  const [state, setState] = useState<ConversationSwitchState>();
  const [busy, setBusy] = useState(false);
  const waiting = state?.queued_switch;
  const name = useTargetName(session, waiting);
  const working = archiveBusy(session);
  const [misses, setMisses] = useState(0); // readings that failed in a row while idle
  const held = session.undelivered?.filter((m) => m.reason === "switch_pending").length ?? 0;
  const phase = waiting?.phase ?? "";
  // The one reading under way. A later one ends it, so a late answer never replaces what came after it.
  const reading = useRef<AbortController>(undefined);
  const read = useRef(async (_shared?: boolean) => {});
  read.current = async (shared = false) => {
    reading.current?.abort();
    const mine = reading.current = new AbortController();
    try {
      const chat = { machine_id: mid, session_id: sid };
      const next = await (shared ? sharedConversationSwitchState(chat, history, mine.signal, session.manager) : conversationSwitchState(chat, mine.signal, session.manager));
      if (mine.signal.aborted) return;
      setState(next);
      setMisses(0);
    } catch {
      // Unknown: keep what is shown and ask again at the next reading.
      if (!mine.signal.aborted) setMisses((n) => working ? 1 : n + 1);
    } finally {
      if (reading.current === mine) reading.current = undefined;
    }
  };
  // On opening, when a turn starts or ends, and when a message begins or stops waiting for a switch.
  const first = useRef(true);
  useEffect(() => {
    void read.current(first.current);
    first.current = false;
  }, [session.status, session.state, session.launcher, held]);
  useEffect(() => () => reading.current?.abort(), []);
  useEffect(() => { if (working) setMisses(0); }, [working]);
  useEffect(() => {
    const every = phase === "queued" || phase === "switching" ? WAITING_READ_MS : working ? WORKING_READ_MS
      : misses ? WORKING_READ_MS * 2 ** Math.min(misses - 1, 4) : 0;
    const visible = () => { if (document.visibilityState === "visible") void read.current(); };
    const changed = (e: Event) => { if ((e as CustomEvent<string>).detail === `${mid}/${sid}`) void read.current(); };
    // A reading without an answer ends at its own time limit; joining it again and again would put that off.
    const timer = every ? setInterval(() => { if (!reading.current) visible(); }, every) : undefined;
    document.addEventListener("visibilitychange", visible);
    window.addEventListener(QUEUED_SWITCH_EVENT, changed);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", visible);
      window.removeEventListener(QUEUED_SWITCH_EVENT, changed);
    };
  }, [mid, sid, phase, working, misses]);
  // It left because the chat moved on, not because it was cancelled or replaced.
  const last = useRef<{ epoch: number; name: string; operation: string }>(undefined);
  useEffect(() => {
    if (!state) return;
    const gone = last.current;
    last.current = waiting && waiting.phase !== "failed" ? { epoch: state.epoch, name, operation: waiting.operation_id } : undefined;
    if (!gone || waiting || state.epoch <= gone.epoch || switchAnnounced(gone.operation)) return;
    // Another switch can have moved the chat instead: only this one's own receipt says it is there.
    void conversationSwitchPhase({ machine_id: mid, session_id: sid }, gone.operation).then((phase) => {
      if (phase === "active" || phase === "accepted") toast(t("chat-modelpanel.switch_done", { name: gone.name }), "ok");
    }, () => {});
  }, [state, waiting, name, mid, sid]);
  if (!waiting) return null;
  const failed = waiting.phase === "failed";
  const withdraw = async () => {
    setBusy(true);
    try {
      await cancelQueuedSwitch(session, waiting.operation_id);
      reading.current?.abort();
      last.current = undefined;
      setState((now) => now && { ...now, queued_switch: undefined });
      return true;
    } catch (e) {
      toast(errorText(e), "error");
      return false;
    } finally {
      setBusy(false);
      void read.current();
    }
  };
  const dismiss = () => void withdraw();
  const cancel = () => void withdraw().then((done) => { if (done) toast(t("chat-modelpanel.switch_wait_cancelled"), "ok"); });
  return (
    <div role={failed ? "alert" : "status"} data-queued-switch={waiting.phase} className="mb-1.5 flex flex-wrap items-center gap-x-3 gap-y-2 rounded-card bg-inset px-3 py-2 text-xs text-ink-2">
      <div className="min-w-48 flex-1 break-words">
        <p className={failed ? "text-red" : undefined}>
          {t(failed ? "chat-modelpanel.switch_wait_not_switched" : waiting.phase === "switching" ? "chat-modelpanel.switch_wait_switching" : "chat-modelpanel.switch_wait_queued", { name })}
        </p>
        {waiting.error && <p className="mt-0.5">{failed ? t("chat-modelpanel.switch_wait_reason", { error: waiting.error }) : waiting.error}</p>}
      </div>
      <div className="flex shrink-0 gap-2">
        {failed
          ? <Button size="sm" busy={busy} disabled={busy} onClick={dismiss}>{t("chat-modelpanel.switch_wait_dismiss")}</Button>
          : <Button size="sm" busy={busy} disabled={busy} onClick={cancel}>{t("chat-modelpanel.switch_wait_cancel")}</Button>}
      </div>
    </div>
  );
}
