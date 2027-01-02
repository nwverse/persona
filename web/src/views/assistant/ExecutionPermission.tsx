import { useId, useState, type MouseEvent } from "react";
import { t } from "../../i18n";
import { agentApprovalModeTitle, codingAgentPermissionHref, ROLE_PERMISSIONS_ANCHOR } from "../../lib/agent-permission-copy";
import { agentName } from "../../lib/agent-kind";
import { engineName } from "../../lib/engine-names";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { TodoDecisionOption } from "../../lib/todo-board-wire";
import type { TodoExecutionPermission } from "../../lib/todo-view-wire";
import type { Machine } from "../../lib/types";
import { Button, Collapse, cx } from "../../ui/atoms";
import { DisclosureChevron } from "../../ui/Disclosure";

const MODE_EFFECT: Record<string, string> = {
  default: "settings-agent-permissions.mode_ask_detail",
  auto: "settings-agent-permissions.mode_auto_detail",
  bypassPermissions: "settings-agent-permissions.mode_full_detail",
  acceptEdits: "assistant-decisionrow.execution_edits",
};

function normalizedAllowedModes(offer: TodoExecutionPermission): string[] {
  return Array.isArray(offer.allowed_modes)
    ? offer.allowed_modes.filter((mode) => Object.hasOwn(MODE_EFFECT, mode))
    : [];
}

function isFallbackOffer(offer: TodoExecutionPermission, modes: readonly string[]): boolean {
  return offer.reason === "unsupported" && modes.length === 1 && modes[0] === "default";
}

function isInitialOfferBlocked(offer: TodoExecutionPermission): boolean {
  const modes = normalizedAllowedModes(offer);
  const fallback = isFallbackOffer(offer, modes);
  const initialMode = fallback ? "" : offer.mode;
  return !modes.includes(initialMode) || Boolean(offer.reason && !fallback);
}

/** Deterministic normalized signature for comparing execution permission offers across rendered options. */
export function executionPermissionSignature(offer: TodoExecutionPermission): string {
  const modes = normalizedAllowedModes(offer);
  return JSON.stringify([
    offer.machine ?? "",
    offer.host ?? "",
    offer.agent ?? "",
    offer.launcher ?? "",
    offer.role_label ?? "",
    offer.role_handle ?? "",
    offer.workspace ?? "",
    offer.mode ?? "",
    modes,
    offer.source ?? "",
    isInitialOfferBlocked(offer),
    offer.reason ?? "",
    offer.unverified_cause ?? "",
  ]);
}

function executionTargetLabel(offer: TodoExecutionPermission, machine?: Pick<Machine, "name" | "engines">): string {
  const runtime = offer.host ? (offer.host === "agy" ? agentName("agy") : engineName(offer.host, machine)) : "";
  return [machine?.name || offer.machine, runtime, offer.agent ? agentName(offer.agent) : undefined].filter(Boolean).join(" · ");
}

export function permissionSourceText(source: string): string {
  switch (source) {
    case "agent": return t("assistant-decisionrow.execution_from_agent");
    case "role": return t("assistant-decisionrow.execution_from_role");
    case "global": return t("assistant-decisionrow.execution_from_global");
    case "device": return t("assistant-decisionrow.execution_from_device");
    case "launcher": return t("assistant-decisionrow.execution_from_launcher");
    case "legacy": return t("assistant-decisionrow.execution_from_legacy");
    case "space": return t("assistant-decisionrow.execution_from_space");
    case "explicit": return t("assistant-decisionrow.execution_from_task");
    case "once": return t("assistant-decisionrow.execution_once");
    default: return "";
  }
}

/** Why the option can't be chosen and what the owner can do, in the Start card's words (PlanPermissionPreview) where the
 *  cause is the same. A server from before unverified_cause sends none: the generic sentence. */
function restrictionCopy(offer: TodoExecutionPermission, machine: string): { why: string; next?: string } {
  if (offer.reason === "unsupported") return { why: t("assistant-decisionrow.execution_unsupported") };
  if (offer.reason === "readonly") return { why: t("assistant-decisionrow.execution_readonly") };
  switch (offer.unverified_cause) {
    case "agent_unknown":
      return {
        why: offer.launcher ? t("assistant-tasks.plan_permission_agent_unknown", { launcher: offer.launcher }) : t("assistant-tasks.plan_permission_agent_unknown_any"),
        next: t("assistant-decisionrow.execution_agent_unknown_next"),
      };
    case "agent_settings":
      return { why: t("assistant-decisionrow.execution_agent_settings"), next: t("assistant-decisionrow.execution_new_task_next") };
    case "computer_offline":
      return { why: t("assistant-tasks.plan_permission_offline", { name: machine }), next: t("assistant-decisionrow.execution_offline_next") };
    case "launch_failed":
      return { why: t("assistant-tasks.plan_permission_launch_failed", { name: machine }), next: t("assistant-decisionrow.execution_launch_failed_next") };
    case "target_unresolved":
      return { why: t("assistant-tasks.plan_permission_target"), next: t("assistant-decisionrow.execution_target_next") };
    case "card_outdated":
      return { why: t("assistant-decisionrow.execution_outdated"), next: t("assistant-decisionrow.execution_outdated_next") };
  }
  return { why: t("assistant-decisionrow.execution_unverified") };
}

export function primaryExecutionOption(options: TodoDecisionOption[], recommended?: TodoDecisionOption) {
  const offers = options.filter((option) => option.execution_permission);
  if (offers.length === 1 && (!recommended || recommended === offers[0])) return offers[0];
}

// The selected mode expires with the preview, even if the manager later restores the same configuration.
export function useExecutionChoice(task: string, options: TodoDecisionOption[], round?: string, manager?: string) {
  const id = useId();
  const scope = options.some((option) => option.execution_permission)
    ? JSON.stringify([manager, task, round, options]) : "";
  const [selection, setSelection] = useState<{ scope: string; choices: Record<number, string> }>();
  if (selection && selection.scope !== scope) setSelection(undefined);
  const choices = selection?.scope === scope ? selection.choices : undefined;
  const updateIndices = (indices: readonly number[], value: string) => {
    const next: Record<number, string> = { ...choices };
    for (const index of indices) next[index] = value;
    setSelection({ scope, choices: next });
  };
  const choiceFor = (option: TodoDecisionOption, index: number) => {
    const offer = option.execution_permission;
    if (!offer) return undefined;
    const modes = normalizedAllowedModes(offer);
    const fallback = isFallbackOffer(offer, modes);
    const mode = choices?.[index] ?? (fallback ? "" : offer.mode);
    return {
      id: `${id}-execution-${index}`,
      key: `${scope}-${index}`,
      manager,
      leadsTo: option.leads_to,
      offer,
      fallback,
      mode,
      modes,
      answer: {
        option: option.label,
        execution_mode: mode,
        ...(offer.revision ? { execution_revision: offer.revision } : {}),
      },
      blocked: !modes.includes(mode) || Boolean(offer.reason && !fallback),
      onChange: (value: string) => setSelection({ scope, choices: { ...choices, [index]: value } }),
    };
  };
  const sharedFor = (limit: number) => {
    const visible = options.slice(0, limit);
    const indices: number[] = [];
    const signatures = new Set<string>();
    for (let i = 0; i < visible.length; i++) {
      const offer = visible[i].execution_permission;
      if (!offer) continue;
      indices.push(i);
      signatures.add(executionPermissionSignature(offer));
    }
    if (indices.length < 2 || signatures.size !== 1) return undefined;
    const first = choiceFor(visible[indices[0]], indices[0]);
    if (!first || isInitialOfferBlocked(first.offer)) return undefined;
    return {
      ...first,
      id: `${id}-execution-shared`,
      key: `${scope}-shared`,
      leadsTo: "",
      shared: true as const,
      indices,
      onChange: (value: string) => updateIndices(indices, value),
    };
  };
  return { choiceFor, sharedFor, scope, choices };
}

type ExecutionChoice = NonNullable<ReturnType<ReturnType<typeof useExecutionChoice>["choiceFor"]>> & {
  shared?: boolean;
};

function SharedExecutionBar({ choice, disabled }: { choice: ExecutionChoice; disabled: boolean }) {
  const { id, offer, mode, modes } = choice;
  const [editing, setEditing] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const source = mode === offer.mode ? offer.source : "once";
  const sourceText = permissionSourceText(source);
  const onExpand = () => setEditing((open) => !open);
  const toggleExpanded = () => setDetailsOpen((open) => !open);
  const confirm = (event: MouseEvent<HTMLElement>) => {
    const next = event.currentTarget.dataset.executionMode;
    if (next) choice.onChange(next);
  };
  const machine = useStore((s) => offer.machine ? s.machines.find((item) => item.id === offer.machine) : undefined);
  const target = executionTargetLabel(offer, machine);
  const openSettings = () => navigate(codingAgentPermissionHref(choice.manager, source === "role" ? ROLE_PERMISSIONS_ANCHOR : undefined));
  const detailCopy = (
    <div id={`${id}-detail`} aria-live="polite" className="leading-relaxed">
      <span className="text-ink-2">{t(MODE_EFFECT[mode])}</span>
      {sourceText && (
        <p className="text-submeta text-ink-2">
          {source === "agent" || source === "role" ? (
            <button type="button" data-execution-source className="text-left underline underline-offset-2" onClick={openSettings}>{sourceText}</button>
          ) : sourceText}
        </p>
      )}
    </div>
  );
  return (
    <div id={id} data-execution-permission="shared" className="flex min-w-0 flex-col gap-1.5 rounded-control border border-accent/20 bg-accent-tint px-2.5 py-2 text-label [overflow-wrap:anywhere]">
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-1.5 gap-y-0.5">
          <span className="font-medium text-ink-2">{t("assistant-decisionrow.execution_shared_label")}</span>
          {target && (
            <>
              <span aria-hidden className="text-ink-3">{t("assistant-decisionrow.separator").trim()}</span>
              <span className="text-ink-2">{target}</span>
            </>
          )}
          <span aria-hidden className="text-ink-3">{t("assistant-decisionrow.separator").trim()}</span>
          <strong className="text-meta font-semibold text-ink">{agentApprovalModeTitle(mode)}</strong>
          {source === "once" && sourceText && (
            <span className="text-submeta text-ink-2">{t("assistant-decisionrow.separator")}{sourceText}</span>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <button
            type="button"
            data-execution-details-toggle
            aria-expanded={detailsOpen}
            aria-controls={`${id}-details`}
            onClick={toggleExpanded}
            className="touch-hit inline-flex items-center gap-1 whitespace-nowrap text-label font-medium text-ink-2 transition-colors hover:text-ink"
          >
            <DisclosureChevron open={detailsOpen} size={11} className="shrink-0 text-ink-3" />
            {t(detailsOpen ? "ui-disclosure.hide" : "ui-disclosure.details")}
          </button>
          {modes.length > 1 && (
            <button
              type="button"
              data-execution-adjust
              aria-expanded={editing}
              disabled={disabled}
              onClick={onExpand}
              className="touch-hit whitespace-nowrap text-accent-ink underline underline-offset-2 disabled:opacity-45"
            >
              {t(editing ? "assistant-decisionrow.execution_close" : "assistant-decisionrow.execution_adjust")}
            </button>
          )}
        </div>
      </div>
      {editing && modes.length > 1 && (
        <div role="group" data-execution-picker aria-label={t("assistant-decisionrow.execution_adjust")} aria-describedby={`${id}-detail`}
          className="flex flex-wrap gap-1.5 pt-0.5">
          {modes.map((value) => (
            <button key={value} type="button" data-execution-mode={value} aria-pressed={value === mode} disabled={disabled}
              onClick={confirm}
              className={cx("touch-hit whitespace-nowrap rounded-full border px-2.5 py-1 text-label transition-colors disabled:opacity-45",
                value === mode ? "border-accent bg-surface font-semibold text-ink shadow-hairline" : "border-line bg-field text-ink-2 hover:bg-hover")}>
              {agentApprovalModeTitle(value)}
            </button>
          ))}
        </div>
      )}
      {editing && !detailsOpen && detailCopy}
      <Collapse open={detailsOpen} lazy>
        <div id={`${id}-details`} data-execution-details className="flex min-w-0 flex-col gap-1.5 border-t border-accent/15 pt-1.5">
          <ExecutionContext offer={offer} />
          {detailCopy}
        </div>
      </Collapse>
    </div>
  );
}

export function ExecutionPermission({ choice, disabled, hideLeadsTo = false, compact = false }: { choice: ExecutionChoice; disabled: boolean; hideLeadsTo?: boolean; compact?: boolean }) {
  if (choice.shared) return <SharedExecutionBar choice={choice} disabled={disabled} />;
  const { id, offer, mode, modes, blocked } = choice;
  const [editing, setEditing] = useState(false);
  const source = !choice.fallback && mode === offer.mode ? offer.source : "once";
  const sourceText = permissionSourceText(source);
  const toggleExpanded = () => setEditing((open) => !open);
  const confirm = (event: MouseEvent<HTMLElement>) => {
    const next = event.currentTarget.dataset.executionMode;
    if (next) choice.onChange(next);
  };
  const machine = useStore((s) => offer.machine ? s.machines.find((item) => item.id === offer.machine) : undefined);
  const restriction = restrictionCopy(offer, machine?.name || offer.machine || "");
  const openSettings = () => navigate(codingAgentPermissionHref(choice.manager, source === "role" ? ROLE_PERMISSIONS_ANCHOR : undefined));
  const permissionBody = (
    <>
      <div className="flex flex-wrap items-center gap-x-2">
        <span className="font-medium text-ink-2">{t("assistant-decisionrow.execution_title")}</span>
        {!blocked && <strong className="text-meta font-semibold text-ink">{agentApprovalModeTitle(mode)}</strong>}
        {!blocked && modes.length > 1 && (
          <button type="button" data-execution-adjust aria-expanded={editing} disabled={disabled}
            onClick={toggleExpanded}
            className="touch-hit ml-auto whitespace-nowrap text-accent-ink underline underline-offset-2 disabled:opacity-45">
            {t(editing ? "assistant-decisionrow.execution_close" : "assistant-decisionrow.execution_adjust")}
          </button>
        )}
      </div>
      {editing && !blocked && modes.length > 1 && (
        <div role="group" data-execution-picker aria-label={t("assistant-decisionrow.execution_adjust")} aria-describedby={`${id}-detail`}
          className="mt-1.5 flex flex-wrap gap-1.5">
          {modes.map((value) => (
            <button key={value} type="button" data-execution-mode={value} aria-pressed={value === mode} disabled={disabled}
              onClick={confirm}
              className={cx("touch-hit whitespace-nowrap rounded-full border px-2.5 py-1 text-label transition-colors disabled:opacity-45",
                value === mode ? "border-accent bg-surface font-semibold text-ink shadow-hairline" : "border-line bg-field text-ink-2 hover:bg-hover")}>
              {agentApprovalModeTitle(value)}
            </button>
          ))}
        </div>
      )}
      <div id={`${id}-detail`} aria-live="polite" className="mt-0.5 leading-relaxed">
        {blocked ? (
          <>
            <p data-execution-blocked={offer.unverified_cause || offer.reason || ""} className="text-orange">{restriction.why}</p>
            {restriction.next && <p className="mt-0.5 text-submeta text-ink-2">{restriction.next}</p>}
            {choice.fallback && (
              <Button tone="secondary" data-execution-mode="default" disabled={disabled} onClick={confirm} className="mt-1">
                {t("assistant-decisionrow.execution_fallback", { mode: agentApprovalModeTitle("default") })}
              </Button>
            )}
          </>
        ) : (
          <>
            <span className="text-ink-2">{t(MODE_EFFECT[mode])}</span>
            {sourceText && (
              <p className="text-submeta text-ink-2">
                {source === "agent" || source === "role" ? (
                  <button type="button" data-execution-source className="text-left underline underline-offset-2" onClick={openSettings}>{sourceText}</button>
                ) : sourceText}
              </p>
            )}
          </>
        )}
      </div>
    </>
  );
  return (
    <div id={id} data-execution-permission className="flex min-w-0 flex-col gap-1.5 text-label [overflow-wrap:anywhere]">
      {!hideLeadsTo && choice.leadsTo && <p data-decision-leads className="px-1 text-meta leading-relaxed text-ink">{choice.leadsTo}</p>}
      <ExecutionContext offer={offer} compact={compact} />
      {compact ? (
        <div className="min-w-0">{permissionBody}</div>
      ) : (
        <div className={cx("rounded-control border px-3 py-2", blocked ? "border-line bg-orange-tint" : "border-accent/20 bg-accent-tint")}>
          {permissionBody}
        </div>
      )}
    </div>
  );
}

function ExecutionContext({ offer, compact = false }: { offer: TodoExecutionPermission; compact?: boolean }) {
  const machine = useStore((s) => offer.machine ? s.machines.find((item) => item.id === offer.machine) : undefined);
  const target = executionTargetLabel(offer, machine);
  if (!offer.role_label && !offer.workspace && !target) return null;
  if (compact) {
    return (
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5 text-submeta text-ink-2">
        {offer.role_label && <span className="font-medium text-ink">{offer.role_label}</span>}
        {target && <span className="text-ink">{target}</span>}
        {offer.workspace && <span className="font-mono text-ink-2">{offer.workspace}</span>}
      </div>
    );
  }
  return (
    <dl className="grid min-w-0 grid-cols-[auto_1fr] gap-x-3 gap-y-1 px-1 text-ink-2">
      {offer.role_label && <><dt>{t("assistant-decisionrow.execution_role")}</dt><dd className="font-medium text-ink">{offer.role_label}</dd></>}
      {target && <><dt>{t("assistant-decisionrow.execution_target")}</dt><dd className="text-ink">{target}</dd></>}
      {offer.workspace && <><dt>{t("assistant-decisionrow.execution_workspace")}</dt><dd className="font-mono text-ink">{offer.workspace}</dd></>}
    </dl>
  );
}
