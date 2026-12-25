// A cloud computer at a glance and the one press that brings it back (docs/design/machine-cloud-ops.md "The web"),
// shared by the computer's page (CloudSection) and its offline sheet (CloudOffline): power, connection and the
// provider's notes (credits, sleep rule) side by side, the next step as a sentence, one primary button, the three steps
// with why one failed, and the computers that can take the work meanwhile. The rules are lib/cloud-recovery.ts.
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { api, enc } from "../../lib/api";
import { cloudFailure, lifecycleNotes, lostAnswer, recoveryRunning, reloadCloud, runCloudAction, startAndReconnectRequest, useCloudStore } from "../../lib/cloud-hosts";
import { FOLLOW_LIMIT_MS, liveAttempt, nextAction, nextKey, powerOf, RECONNECT_WAIT_MS, RECOVERY_STEPS, recoveryProgress, serverMissing, START_HOLD_MS, type Attempt, type Watched } from "../../lib/cloud-recovery";
import type { CloudMachine } from "../../lib/extension-wire";
import { rankTargets } from "../../lib/machine-capabilities";
import { openNewAgent } from "../../lib/new-agent";
import { relativeTime } from "../../lib/relative-time";
import { refresh as refreshMachines } from "../../lib/store";
import type { Machine, MachineMetrics } from "../../lib/types";
import { Button, Pill } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Steps } from "../../ui/Steps";
import { StateChip } from "./CloudParts";

export const RECONNECT_LOOK_MS = 3_000;
const SHOWN_TARGETS = 3;
/** After a start whose answer was lost: how often its server is looked at again, and how many times. */
export const LOST_LOOK_MS = 3_000;
const LOST_LOOKS = 5;

/** The press and what came of it. `read` reads the computer's host again, `onStarted` takes the start's answer. */
export function useCloudRecovery({ mid, online, cm, read, onStarted }: {
  mid: string;
  online: boolean;
  cm: CloudMachine | null;
  read: (refresh?: boolean) => Promise<void>;
  onStarted: (next: (now: CloudMachine) => CloudMachine) => void;
}) {
  const [made, setAttempt] = useState<Attempt | null>(null);
  const [fell, setFell] = useState(false);
  const [overdue, setOverdue] = useState(false);
  const [round, setRound] = useState(0); // counts presses: each one watches anew
  const [checking, setChecking] = useState(false);
  // whether this page saw it come back: an online computer shows its steps only then
  const [followed, setFollowed] = useState(false);
  const { providers } = useCloudStore(false);
  const missing = serverMissing(cm, providers);
  const now = useRef(cm);
  now.current = cm;
  const attempt = liveAttempt(cm, made, { fell });
  const power = powerOf(cm);
  const going = !!attempt || recoveryRunning(cm?.recovery);
  useEffect(() => {
    if (going) setFollowed(true);
    if (online) setAttempt(null);
  }, [going, online]);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => void (live.current = false);
  }, []);

  // an accepted start whose server is off: at once when it had begun to start, else after a moment, since a provider may
  // need one before its answer changes
  const off = cm?.recovery?.phase === "starting" && (power === "stopped" || power === "preempted");
  const begun = useRef(false);
  useEffect(() => {
    if (cm?.recovery?.phase !== "starting") begun.current = false;
    else if (power === "starting" || power === "rebooting") begun.current = true;
  }, [cm?.recovery?.phase, power]);
  useEffect(() => {
    if (!off) return setFell(false);
    const timer = setTimeout(() => setFell(true), begun.current ? 0 : START_HOLD_MS);
    return () => clearTimeout(timer);
  }, [off, round]);

  // on its way, with nothing to press: not for ever
  const onItsWay = !attempt && nextAction(cm, online, null, { fell, missing }) === "wait";
  useEffect(() => {
    setOverdue(false);
    if (!onItsWay) return;
    const timer = setTimeout(() => setOverdue(true), FOLLOW_LIMIT_MS);
    return () => clearTimeout(timer);
  }, [onItsWay, round]);

  // The hub reconnects once the server runs, but only while it follows the start. When it stopped waiting, or never heard
  // that the start went through, this page keeps the promise of its one press: it connects once the server runs.
  const promise = useRef<"none" | "pressed" | "left">("none");
  useEffect(() => {
    if (made && !attempt) {
      if (promise.current === "pressed" && !recoveryRunning(cm?.recovery)) promise.current = "left";
      setAttempt(null);
      return;
    }
    if (online || cm?.recovery?.phase === "reconnecting") promise.current = "none";
    if (promise.current === "none" || attempt || recoveryRunning(cm?.recovery)) return;
    if (power === "starting" || power === "rebooting") promise.current = "left";
    else if (power === "running" && promise.current === "left") {
      promise.current = "none";
      void connect();
    }
  });

  // a Reconnect pressed here has no phase at the hub: look at the computers until it is online or the wait is over
  const waiting = attempt?.kind === "reconnect" && attempt.state === "waiting" && !online;
  useEffect(() => {
    if (!waiting) return;
    const look = setInterval(() => void refreshMachines().catch(() => {}), RECONNECT_LOOK_MS);
    const over = setTimeout(() => setAttempt({ kind: "reconnect", state: "failed" }), RECONNECT_WAIT_MS);
    return () => {
      clearInterval(look);
      clearTimeout(over);
    };
  }, [waiting]);

  const connect = async () => {
    setAttempt({ kind: "reconnect", state: "waiting" });
    try {
      await api(`/machines/${enc(mid)}/reconnect`, { method: "POST" });
    } catch (e) {
      if (live.current) setAttempt({ kind: "reconnect", state: "failed", failure: cloudFailure(e) });
    }
  };

  const watched: Watched = { fell, overdue, missing };
  const press = async () => {
    const next = nextAction(cm, online, attempt, watched);
    if (next === "check") {
      setRound((n) => n + 1);
      setChecking(true);
      await read(true);
      if (live.current) setChecking(false);
      return;
    }
    if (next === "start") {
      setAttempt({ kind: "start", state: "asking" });
      promise.current = "pressed";
      try {
        const out = await runCloudAction(mid, startAndReconnectRequest());
        if (!live.current) return;
        onStarted((c) => ({ ...c, host: out.host ?? c.host, recovery: out.recovery ?? { phase: "starting", started_at: new Date().toISOString() } }));
        setAttempt(null); // from here the hub's recovery says where it is
        begun.current = false;
        setFell(false);
        setRound((n) => n + 1);
        void reloadCloud();
      } catch (e) {
        // it may have started all the same (another window, a lost answer): look before saying it failed, and after a lost
        // answer a few times more, since a provider may need a moment to show it. The start itself is not sent again.
        const refused: Attempt = { kind: "start", state: "refused", failure: cloudFailure(e) };
        await read();
        for (let i = 0; i < LOST_LOOKS && lostAnswer(refused.failure) && live.current; i++) {
          await new Promise((next) => setTimeout(next, LOST_LOOK_MS));
          if (!live.current || !liveAttempt(now.current, refused)) break;
          await read();
        }
        if (live.current) setAttempt(refused);
      }
      return;
    }
    if (next === "reconnect") await connect();
  };
  return { attempt, watched, gone: missing || power === "terminated", checking, followed, press, connect };
}

export type Recovery = ReturnType<typeof useCloudRecovery>;

/** Power, connection and the provider's notes. Each says "unknown" when nobody said. */
export function CloudStatus({ machine, cm }: { machine: Machine; cm: CloudMachine | null }) {
  const instance = cm?.problem ? undefined : cm?.host?.instance;
  const seen = relativeTime(machine.last_seen);
  const read = relativeTime(instance?.observed_at);
  // providers join the facts of their one line with " · ": one per line reads at a glance
  const notes = [...(instance?.state_detail?.split(" · ") ?? []), ...lifecycleNotes(instance?.lifecycle)].filter(Boolean);
  return (
    <dl className="grid grid-cols-2 gap-2 sm:grid-cols-4" data-testid="cloud-status">
      <Tile label={t("machines-cloud.power")} testId="cloud-power" note={read && t("machines-cloud.read_at", { time: read })}>
        <StateChip state={powerOf(cm)} />
      </Tile>
      <Tile label={t("machines-cloud.connection")} testId="cloud-connection" note={!machine.online && (seen ? t("machines-alerts.last_seen", { time: seen }) : t("machines-alerts.last_seen_unknown"))}>
        <Pill tone={machine.online ? "green" : "orange"}>{machine.online ? t("machines.online") : t("machines.offline")}</Pill>
      </Tile>
      <Tile label={t("machines-cloud.quota")} testId="cloud-quota" className="col-span-2">
        {notes.length ? (
          <span className="block space-y-0.5 text-label leading-relaxed text-ink">
            {notes.map((n) => <span key={n} className="block break-words">{n}</span>)}
          </span>
        ) : (
          <span className="text-label text-ink-3">{t("machines-cloud.quota_unknown")}</span>
        )}
      </Tile>
    </dl>
  );
}

function Tile({ label, note, testId, className = "", children }: { label: string; note?: ReactNode; testId: string; className?: string; children: ReactNode }) {
  return (
    <div className={`min-w-0 rounded-control bg-field px-3 py-2 ${className}`} data-testid={testId}>
      <dt className="mb-1 text-submeta text-ink-3">{label}</dt>
      <dd className="min-w-0">{children}</dd>
      {note && <dd className="mt-1 break-words text-submeta text-ink-3">{note}</dd>}
    </div>
  );
}

/** The next step in words, the one primary button, and the three steps. `more`: the surface's own secondary actions. */
export function CloudNext({ machine, cm, recovery, more }: { machine: Machine; cm: CloudMachine | null; recovery: Recovery; more?: ReactNode }) {
  const { attempt, watched, checking, press, connect } = recovery;
  const online = machine.online;
  const next = nextAction(cm, online, attempt, watched);
  const key = nextKey(cm, online, attempt, watched);
  const progress = recoveryProgress(cm, online, attempt, watched);
  const failed = progress.outcome === "failed";
  // a Reconnect tried while nobody can say whether the server runs must not tick off a start nobody saw
  const blind = !online && attempt?.kind === "reconnect" && powerOf(cm) !== "running";
  const showSteps = (progress.step >= 0 || next === "start") && next !== "check" && !blind;
  const why = (
    <span className="mt-0.5 block text-label" role="alert" data-testid="cloud-why">
      <span className="block break-words">{progress.reason || t("machines-cloud.failed_connect", { machine: machine.name })}</span>
      {progress.detail && <span className="mt-0.5 block break-words font-mono text-submeta text-ink-3">{progress.detail}</span>}
    </span>
  );
  const label = next === "check" ? t("machines-cloud.check_again")
    : next === "reconnect" ? t(failed ? "machines-cloud.retry_connect" : "machines.reconnect")
    : next === "wait" ? (key === "stopping" ? t("machines-cloud.state_stopping") : t("machines-cloud.working"))
    : t(failed ? "machines-cloud.retry_start" : "machines-cloud.start_reconnect");
  return (
    <div data-testid="cloud-next" data-next={next}>
      <p className="text-meta leading-relaxed text-ink" data-testid="cloud-next-line">
        <span className="font-medium">{t("machines-cloud.next")}</span> {t(`machines-cloud.next_${key}`, { machine: machine.name })}
      </p>
      {(next !== "none" || more) && (
        <div className="mt-2.5 flex flex-wrap gap-2">
          {next !== "none" && (
            <Button tone="primary" icon={next === "start" || next === "wait" ? "power" : "retry"} busy={next === "wait" || checking} disabled={next === "wait"} onClick={() => void press()} testId="cloud-recover" className="[@media(pointer:coarse)]:min-h-11">
              {label}
            </Button>
          )}
          {/* nobody can say whether it runs: asking it to connect is still worth a try */}
          {next === "check" && <Button icon="retry" onClick={() => void connect()} testId="cloud-connect">{t("machines.reconnect")}</Button>}
          {more}
        </div>
      )}
      {!showSteps && failed && <p className="mt-2 text-label text-red">{why}</p>}
      {showSteps && (
        <div className="mt-3" role="status" data-testid="cloud-recovery" data-outcome={progress.outcome} data-step={progress.step}>
          <Steps
            steps={RECOVERY_STEPS.map((key, i) => ({ key, label: t(`machines-cloud.step_${key}`), note: failed && i === progress.step ? why : undefined }))}
            step={progress.step}
            outcome={progress.outcome}
            label={t("machines-cloud.steps_label")}
            testId="cloud-steps"
          />
          {cm?.recovery?.ip_changed && progress.step === 2 && <p className="mt-1.5 pl-7 text-submeta text-ink-3">{t("machines-cloud.ip_changed")}</p>}
        </div>
      )}
    </div>
  );
}

/** The computers that can take work while this one is away, best first; each starts a new Agent there, and `onHandoff`
 *  moves the work already on this one once it reconnects. A computer whose server is `gone` (deleted, or nowhere to be found) never will. */
export function CloudTargets({ source, machines, metrics, launcherIssues, onHandoff, gone }: {
  source: Machine;
  gone?: boolean;
  machines: readonly Machine[];
  metrics: readonly MachineMetrics[] | null;
  launcherIssues?: (mid: string) => number;
  onHandoff?: () => void;
}) {
  const ready = useMemo(
    () => rankTargets(source, machines.map((m) => ({ machine: m, metrics: metrics?.find((x) => x.machine_id === m.id), launcherIssues: launcherIssues?.(m.id) }))).filter((r) => r.eligible),
    [source, machines, metrics, launcherIssues],
  );
  return (
    <div data-testid="cloud-targets">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
        <h4 className="min-w-0 flex-1 text-label font-medium text-ink-3">{t("machines-cloud.targets_title", { count: ready.length })}</h4>
        {onHandoff && !gone && <Button icon="forward" onClick={onHandoff} testId="handoff">{t("machines-cloud.reassign")}</Button>}
      </div>
      {ready.length > 0 && (
        <ul className="mt-1 divide-y divide-line">
          {ready.slice(0, SHOWN_TARGETS).map((r) => (
            <li key={r.machine.id} className="flex items-center gap-2.5 py-1.5" data-target={r.machine.id}>
              <Icon name="machine" size={14} className="shrink-0 text-green" />
              <span className="min-w-0 flex-1">
                <span className="block truncate text-meta font-medium text-ink">{r.machine.name}</span>
                <span className="block truncate text-submeta text-ink-3">{metrics ? r.reason : t("machines-cloud.load_unknown")}</span>
              </span>
              <Button tone="quiet" icon="plus" onClick={() => openNewAgent({ machineId: r.machine.id })} aria-label={t("machines-cloud.new_agent_on", { machine: r.machine.name })}>
                {t("space-page.new_agent")}
              </Button>
            </li>
          ))}
        </ul>
      )}
      <p className="mt-1 text-submeta leading-relaxed text-ink-3">{gone ? t("machines-cloud.reassign_gone", { machine: source.name }) : onHandoff ? t("machines-cloud.reassign_note", { machine: source.name }) : t("machines-cloud.reassign_none", { machine: source.name })}</p>
    </div>
  );
}
