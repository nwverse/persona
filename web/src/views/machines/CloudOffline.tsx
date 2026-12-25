// The offline sheet's cloud panel (docs/design/machine-cloud-ops.md "The web"), loaded only for a computer that has a
// binding. It reads the computer's cloud host when the sheet opens and shows the shared panel (CloudRecovery.tsx):
// power, connection and the provider's notes, the next step with its one primary button and three steps, and the
// computers that can take the work. The host is read again every few seconds while it is on its way, while the page is
// shown and for a bounded time. A press on "Start and reconnect" is the confirmation for start.
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { cloudFailure, fetchMachineCloud, shouldPoll, type CloudFailure } from "../../lib/cloud-hosts";
import { currentCloud } from "../../lib/cloud-recovery";
import { isAbort } from "../../lib/api";
import type { CloudMachine } from "../../lib/extension-wire";
import type { Machine, MachineMetrics } from "../../lib/types";
import { documentPage } from "../../lib/visible-poll";
import { Loading } from "../../ui/atoms";
import { FailureLine } from "./CloudParts";
import { CloudNext, CloudStatus, CloudTargets, useCloudRecovery } from "./CloudRecovery";

export const RECOVERY_POLL_MS = 3_000;
export const RECOVERY_POLL_LIMIT_MS = 8 * 60_000;

export function OfflineCloud({ machine, machines, metrics, launcherIssues, onHandoff, more }: {
  machine: Machine;
  machines: readonly Machine[];
  metrics: readonly MachineMetrics[] | null;
  launcherIssues?: (mid: string) => number;
  onHandoff?: () => void;
  more?: ReactNode;
}) {
  const mid = machine.id;
  const [raw, setCm] = useState<CloudMachine | null>(null);
  const [failure, setFailure] = useState<CloudFailure | null>(null);
  const [visible, setVisible] = useState(() => documentPage.visible());
  const live = useRef(true);
  const since = useRef(Date.now());
  const cm = useMemo(() => currentCloud(raw, machine.last_seen), [raw, machine.last_seen]);

  const read = useCallback(async (refresh = false, signal?: AbortSignal) => {
    try {
      const next = await fetchMachineCloud(mid, { refresh, signal });
      if (!live.current) return;
      setCm(next);
      setFailure(null);
    } catch (e) {
      // the last read stays on screen: a poll that failed must not take the steps away
      if (live.current && !isAbort(e)) setFailure(cloudFailure(e));
    }
  }, [mid]);

  useEffect(() => {
    live.current = true;
    const ctl = new AbortController();
    void read(false, ctl.signal);
    return () => {
      live.current = false;
      ctl.abort();
    };
  }, [read]);

  useEffect(() => documentPage.subscribe(() => setVisible(documentPage.visible())), []);

  const following = shouldPoll(cm);
  // every poll, read or failed, counts a tick that schedules the next one (a failed read leaves `cm` as it was)
  const [tick, setTick] = useState(0);
  useEffect(() => {
    if (!following || !visible || Date.now() - since.current > RECOVERY_POLL_LIMIT_MS) return;
    const timer = setTimeout(() => void read().finally(() => {
      if (live.current) setTick((n) => n + 1);
    }), RECOVERY_POLL_MS);
    return () => clearTimeout(timer);
  }, [following, visible, cm, read, tick]);

  const recovery = useCloudRecovery({
    mid, online: machine.online, cm, read,
    onStarted: (next) => {
      since.current = Date.now();
      setCm((c) => (c ? next(c) : c));
    },
  });

  if (!cm && !failure) return <Loading />;
  return (
    <div className="space-y-3" data-testid="cloud-offline">
      <CloudStatus machine={machine} cm={cm} />
      <CloudNext machine={machine} cm={cm} recovery={recovery} more={more} />
      {cm?.problem && <FailureLine failure={{ code: cm.problem.code, error: t("machines-cloud.problem_line", { provider: cm.problem.provider_name, error: cm.problem.error }) }} />}
      <FailureLine failure={failure} />
      {!machine.online && <CloudTargets source={machine} machines={machines} metrics={metrics} launcherIssues={launcherIssues} onHandoff={onHandoff} />}
    </div>
  );
}
