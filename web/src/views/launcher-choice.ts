// What a model picker outside New agent needs of one computer (views/NewAgentModel.tsx draws it): its launchers, the
// presets, and what a start that picks nothing runs, for one model purpose. Draft with Agent and a hand-off to a new
// chat read it here; nothing is read while `enabled` is false.
import { useEffect, useState } from "react";
import { ApiError, errorText } from "../lib/api";
import { launcherBlock } from "../lib/launcher-health";
import { followedBinding, machineLaunchers, pickerLauncher, type PickerTier, type UnavailableLauncher } from "../lib/launcher-models";
import { modelPurpose, modelSummary, type ModelBinding } from "../lib/model-config";
import { formatFollowDetail, resolveFollowBinding } from "../lib/new-agent-follow";
import type { ModelChoice } from "../lib/new-agent-panel";
import { readModels } from "../lib/session-models";
import type { Launcher } from "../lib/types";

interface Read {
  launchers: Launcher[];
  unavailable: UnavailableLauncher[];
  tiers: PickerTier[];
  configured: ModelBinding | null;
  defaultLabel: string;
  ready: boolean;
  error: string;
}

const NOTHING: Read = { launchers: [], unavailable: [], tiers: [], configured: null, defaultLabel: "", ready: false, error: "" };

export const NO_CHOICE: ModelChoice = { launcher: "", model: "", effort: "" };

export function useLauncherChoice({ machine, manager, purpose, enabled, choice }: {
  machine: string;
  /** The manager asked, when it is not the default one. */
  manager: string | undefined;
  purpose: string;
  enabled: boolean;
  choice: ModelChoice;
}) {
  const [read, setRead] = useState<Read>(NOTHING);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => setRead(NOTHING), [machine, manager, purpose]);

  useEffect(() => {
    if (!enabled || !machine) return;
    const controller = new AbortController();
    const { signal } = controller;
    setRead((r) => ({ ...r, ready: false, error: "" }));
    Promise.all([
      machineLaunchers(machine, { purpose, presets: purpose === "assistant", manager, signal }),
      modelPurpose(purpose, manager).catch((e) => {
        if (e instanceof ApiError && e.status === 404) return null;
        throw e;
      }),
    ])
      .then(([r, config]) => {
        if (signal.aborted) return;
        const unified = config !== null || Boolean(r.default);
        setRead({
          launchers: r.launchers ?? [],
          unavailable: r.unavailable ?? [],
          tiers: r.tiers ?? [],
          configured: unified ? resolveFollowBinding(r.default, config ? (config.purpose.effective ?? {}) : null) : null,
          defaultLabel: config ? modelSummary(config.purpose, config.providers) : "",
          ready: true,
          error: "",
        });
      })
      .catch((e) => {
        if (!signal.aborted) setRead((r) => ({ ...r, ready: true, error: errorText(e) }));
      });
    return () => controller.abort();
  }, [enabled, machine, manager, purpose, attempt]);

  const followed = followedBinding(choice.launcher, read.configured);
  const runs = read.ready ? pickerLauncher(choice.launcher, followed) : "";
  useEffect(() => {
    if (enabled && machine && runs) void readModels(machine, runs, { first: true, manager });
  }, [enabled, machine, manager, runs]);

  const provider = read.configured?.provider;
  const defaultLauncher = provider?.startsWith("launcher.") ? provider.slice("launcher.".length) : "";
  return {
    ...read,
    /** The launcher a start runs on: the one picked, else the default's; "" while neither is known. */
    runs,
    followed,
    followDetail: read.configured ? formatFollowDetail(read.configured, defaultLauncher, undefined, read.launchers) : "",
    followWarning: defaultLauncher ? launcherBlock(read.launchers.find((l) => l.name === defaultLauncher))?.reason : undefined,
    retry: () => setAttempt((n) => n + 1),
  };
}
