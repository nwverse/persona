// What a hand-off to a new chat starts on (#40534), for the Inbox (HandoffModel.tsx) and Personal to-dos: what the model
// pill of Draft with Agent and New agent (views/NewAgentModel.tsx) needs over the launchers a Persona chat can run on,
// and the computers to choose from. Untouched it follows the default and the hand-off names nothing.
import { useMemo } from "react";
import { t } from "../../i18n";
import { ASSISTANT_START_SERVICE_TIER_FEATURE, isExternalAssistantLauncher } from "../../lib/assistant-models";
import type { HandOffStart } from "../../lib/inbox-handoff";
import { launcherAgent, type PickerTier } from "../../lib/launcher-models";
import { otherManager } from "../../lib/manager-choice";
import type { ModelChoice } from "../../lib/new-agent-panel";
import { providersPath } from "../../lib/readiness";
import { navigate } from "../../lib/router";
import { currentModelRow } from "../../lib/session-models";
import { speedId, startSpeedOptions, startSpeedTier } from "../../lib/session-speed";
import { hubHas, useStore } from "../../lib/store";
import { useLauncherChoice } from "../launcher-choice";
import { useModelList, type NewAgentModelProps } from "../NewAgentModel";
import { settingsHref } from "../settings/nav";

/** Codex's own id of a preset's faster speed. */
const presetSpeed = (tier: PickerTier) => (!tier.speed || tier.speed === "standard" ? "" : tier.speed === "fast" ? "priority" : tier.speed);

export const HANDOFF_COMPUTER_SELECT = "min-h-8 max-w-40 min-w-0 truncate rounded-control border border-line bg-surface px-2 text-xs text-ink outline-none focus-visible:outline-2 focus-visible:outline-accent pointer-coarse:min-h-11";

export function useHandoffModel({ manager: owner, value, onChange }: {
  /** The manager the new chat starts under: the item's. */
  manager: string | undefined;
  value: HandOffStart | undefined;
  onChange: (start: HandOffStart | undefined) => void;
}) {
  const manager = otherManager(owner);
  const all = useStore((s) => s.machines);
  const assistantMachine = useStore((s) => s.assistant?.machine_id);
  const startsAtSpeed = useStore((s) => hubHas(s.features, ASSISTANT_START_SERVICE_TIER_FEATURE)) && !manager;
  const machines = useMemo(() => all.filter((m) => otherManager(m.manager) === manager), [all, manager]);
  // Where a start that names no computer runs; another manager's is not known here, so its computer is always named.
  const home = machines.find((m) => m.id === assistantMachine);
  const mid = value?.machine_id || home?.id || machines.find((m) => m.online)?.id || "";

  const choice: ModelChoice = {
    launcher: value?.launcher ?? "", model: value?.model ?? "", effort: value?.effort ?? "",
    ...(value?.runtime ? { runtime: value.runtime } : {}), ...(value?.channel ? { channel: value.channel } : {}),
  };
  const pick = useLauncherChoice({ machine: mid, manager, purpose: "assistant", enabled: true, choice });
  const { runs } = pick;
  const launchers = useMemo(() => pick.launchers.filter((l) => !isExternalAssistantLauncher(l.name, l.source)), [pick.launchers]);

  const list = useModelList(mid, runs, undefined, manager).list;
  const row = startsAtSpeed && runs && launcherAgent(runs, launchers, list) === "codex"
    ? currentModelRow(list?.models ?? [], choice.model || pick.followed.model || "") ?? list?.models.find((m) => m.default)
    : undefined;
  const speeds = startSpeedOptions(row);

  const change = (next: HandOffStart) => {
    const start = Object.fromEntries(Object.entries(next).filter(([, v]) => v)) as HandOffStart;
    if (value?.machine_id || (Object.keys(start).length && mid !== home?.id)) start.machine_id = mid;
    onChange(Object.keys(start).length ? start : undefined);
  };
  // An effort or a speed set over the default names the default's launcher: alone, a start ignores it.
  const named = (c: ModelChoice): HandOffStart => (c.launcher || c.runtime || c.channel ? c : { ...c, launcher: runs });

  const model: NewAgentModelProps = {
    mid,
    manager,
    startHost: "",
    launchers,
    ready: pick.ready,
    onRetry: pick.error ? pick.retry : undefined,
    choice,
    runs,
    configured: pick.configured,
    followName: t("chat-modelpill.follow_default"),
    tiers: pick.tiers,
    unavailable: pick.unavailable,
    follow: pick.configured ? { label: t("inbox-quick.follow_default_model"), active: !choice.launcher && !choice.runtime && !choice.channel, detail: pick.followDetail, warning: pick.followWarning } : undefined,
    fallback: pick.defaultLabel || t("chat-modelpill.default_model"),
    speed: speeds ? {
      options: speeds,
      value: value?.service_tier ? speedId(value.service_tier) : "standard",
      onChange: (speed) => change({ ...named(choice), service_tier: speed === "standard" ? undefined : startSpeedTier(row, speed) }),
    } : undefined,
    onChoice: (c) => {
      // the speed stays while only the effort changes: it is the model's
      const same = (c.launcher || runs) === runs && c.model === choice.model && !c.runtime && !c.channel;
      const touched = c.launcher || c.runtime || c.channel || c.model || c.effort;
      change(touched ? { ...named(c), service_tier: same ? value?.service_tier : undefined } : {});
    },
    onPreset: (name) => {
      const x = pick.tiers.find((v) => v.name === name);
      if (x) change({ tier: x.name, launcher: x.launcher, model: x.model, effort: x.effort, service_tier: startsAtSpeed && launcherAgent(x.launcher, launchers) === "codex" ? presetSpeed(x) : undefined });
    },
    onFollow: () => change({}),
    onHelp: (name) => navigate(providersPath(name)),
    onConfigure: () => navigate(settingsHref("models", null, false, null, "providers")),
  };
  return {
    /** The model picker's props; undefined while no computer is known. */
    model: mid ? model : undefined,
    /** The computers to choose from; empty when there is no choice. */
    computers: machines.length > 1 ? machines : [],
    /** The one chosen, else the default one; "" for another manager's default, which is not known here. */
    computer: value?.machine_id || home?.id || "",
    // another computer's launchers are its own: the model goes back to the default
    chooseComputer: (id: string) => onChange(!id || id === home?.id ? undefined : { machine_id: id }),
    defaultKnown: Boolean(home),
  };
}
