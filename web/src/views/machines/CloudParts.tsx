// What the cloud-host views share (docs/design/machine-cloud-ops.md "The web"): the state as a plain word in its tone,
// an instance's summary lines, the confirmation an action's gate turns into (a plain one for confirm, a danger one for
// destructive that says what may be lost and shows the instance's id back), and the list of instances to link.
// Tokens and atoms only; every word comes from machines-cloud.
import { formatList, t } from "../../i18n";
import { accountLabel, actionLabel, confirmBody, gateOf, hostKey, hostName, placeLine, primaryAddress, problemText, specLine, splitProblems, stateTone, stateWord, type CloudFailure } from "../../lib/cloud-hosts";
import type { CloudHost, CloudHostAction, CloudInstance, CloudInstanceState, CloudProviderProblem } from "../../lib/extension-wire";
import { navigate } from "../../lib/router";
import { integrationHref } from "../../lib/settings-href";
import { Button, copyText, Dialog, IconButton, Pill, Spinner } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function StateChip({ state }: { state: CloudInstanceState | undefined }) {
  const tone = stateTone(state);
  return (
    <span data-cloud-state={state ?? "unknown"}>
      <Pill tone={tone === "neutral" ? undefined : tone}>{stateWord(state)}</Pill>
    </span>
  );
}

/** The vendor id as a small badge (drawn as text: core names no vendor). */
export function VendorBadge({ vendor, className }: { vendor: string; className?: string }) {
  return (
    <span className={className} data-cloud-vendor={vendor}>
      <Pill size="sm">{vendor}</Pill>
    </span>
  );
}

/** Address, place, size and system: what is known, a labelled line each. Its notes are the status tiles' (CloudRecovery.tsx). */
export function InstanceFacts({ instance }: { instance: CloudInstance }) {
  const address = primaryAddress(instance);
  const spec = instance.spec;
  const facts = [
    { key: "place", label: t("machines-cloud.place"), value: placeLine(instance) },
    { key: "size", label: t("machines-cloud.size"), value: [specLine(spec), spec?.size].filter(Boolean).join(" · ") },
    { key: "system", label: t("machines-cloud.system"), value: [spec?.os, spec?.arch].filter(Boolean).join(" · ") },
  ].filter((f) => f.value);
  if (!address && !facts.length) return null;
  return (
    <dl className="min-w-0 space-y-1 text-label" data-testid="cloud-facts">
      {address && (
        <div className="flex items-center gap-3">
          <dt className="w-14 shrink-0 text-ink-3">{t("machines-cloud.address")}</dt>
          <dd className="flex min-w-0 items-center gap-1">
            <span className="min-w-0 select-text break-all font-mono text-ink" data-testid="cloud-address">{address}</span>
            <IconButton icon="copy" label={t("machines-cloud.copy_address")} size={28} onClick={() => void copyText(address)} />
          </dd>
        </div>
      )}
      {facts.map((f) => (
        <div key={f.key} className="flex items-baseline gap-3" data-fact={f.key}>
          <dt className="w-14 shrink-0 text-ink-3">{f.label}</dt>
          <dd className="min-w-0 break-words text-ink-2">{f.value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** A failure in the server's words, its detail small under it. */
export function FailureLine({ failure, className }: { failure: CloudFailure | null; className?: string }) {
  if (!failure) return null;
  return (
    <div role="alert" className={className} data-cloud-error={failure.code || undefined}>
      <p className="flex items-start gap-1.5 text-label text-red">
        <Icon name="warning" size={13} className="mt-0.5 shrink-0" />
        <span className="min-w-0 break-words">{failure.error}</span>
      </p>
      {failure.detail && <p className="mt-0.5 break-words pl-5 font-mono text-submeta text-ink-3">{failure.detail}</p>}
    </div>
  );
}

/** An action's gate as a dialog: what happens to which computer; a destructive one in the danger tone, saying what may
 *  be lost and showing the instance's id, which the request sends back as its acknowledgement. */
export function ActionConfirm({ action, machine, instance, busy, failure, onCancel, onConfirm }: {
  action: CloudHostAction;
  machine: string;
  instance: CloudInstance;
  busy: boolean;
  failure: CloudFailure | null;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const destructive = gateOf(action) === "destructive";
  const label = actionLabel(action);
  return (
    <Dialog
      open
      onClose={() => !busy && onCancel()}
      title={t(destructive ? "machines-cloud.confirm_title_destructive" : "machines-cloud.confirm_title", { action: label, machine })}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onCancel}>{t("common.cancel")}</Button>
          <Button tone={destructive ? "danger" : "primary"} busy={busy} onClick={onConfirm} testId="cloud-confirm">{label}</Button>
        </>
      }
    >
      <div data-testid="cloud-confirm-dialog" data-gate={destructive ? "destructive" : "confirm"}>
        <p className="text-meta leading-relaxed text-ink-2">{confirmBody(action, machine, hostName(instance))}</p>
        {destructive && (
          <>
            <p className="mt-2 flex items-start gap-2 rounded-control bg-red-tint px-3 py-2 text-meta text-red" data-testid="cloud-loss">
              <Icon name="warning" size={14} className="mt-0.5 shrink-0" />
              <span>{t("machines-cloud.confirm_loss")}</span>
            </p>
            <p className="mt-2 text-submeta text-ink-3">
              {t("machines-cloud.confirm_instance")} <span className="select-text font-mono text-ink-2" data-testid="cloud-ack">{instance.id}</span>
            </p>
          </>
        )}
        <FailureLine failure={failure} className="mt-2" />
      </div>
    </Dialog>
  );
}

/** One instance in a list to link: its name, provider, state, address and size, and the row's own action. */
export function HostRow({ host, action }: { host: CloudHost; action: React.ReactNode }) {
  const i = host.instance;
  const facts = [primaryAddress(i), placeLine(i), specLine(i.spec)].filter(Boolean);
  return (
    <li className="flex items-center gap-3 py-2" data-cloud-host={hostKey(host)}>
      <Icon name="cloud" size={15} className="shrink-0 text-ink-3" />
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-meta font-medium text-ink">{hostName(i)}</span>
          <StateChip state={i.state} />
        </div>
        <p className="break-words text-submeta text-ink-3">{[host.provider_name, accountLabel({ account: i.account, vendor: host.vendor, provider: host.provider }), ...facts].filter(Boolean).join(" · ")}</p>
      </div>
      {action}
    </li>
  );
}

/** The way to an extension's settings, where its credentials are filled in. */
export function SettingsLink({ extension, tone = "secondary" }: { extension: string; tone?: "primary" | "secondary" }) {
  return (
    <Button tone={tone} icon="gear" onClick={() => navigate(integrationHref({ kind: "extension", id: extension }))} testId="cloud-settings" className="[@media(pointer:coarse)]:min-h-11">
      {t("machines-cloud.open_settings")}
    </Button>
  );
}

const SHOWN_UNSET = 4;

/** The instances to choose from; under them the providers that failed, each with its reason, and in one line the ones
 *  nobody set up. With nothing set up at all, what to do first. */
export function HostList({ hosts, problems, partial, loading, failure, empty, firstRun, action }: {
  hosts: readonly CloudHost[];
  problems: readonly CloudProviderProblem[];
  partial?: boolean;
  loading: boolean;
  failure: CloudFailure | null;
  empty: string;
  /** Nobody set a provider up yet (nothingSetUp). */
  firstRun: boolean;
  action: (host: CloudHost) => React.ReactNode;
}) {
  if (loading && !hosts.length) return <div className="flex items-center gap-2 py-3 text-meta text-ink-3"><Spinner /><span>{t("machines-cloud.list_loading")}</span></div>;
  const { unset, failed } = splitProblems(problems);
  if (firstRun && !failure && unset.length > 0) {
    return (
      <div className="rounded-card bg-field px-4 py-4" data-testid="cloud-first-run">
        <p className="text-meta font-medium text-ink">{t("machines-cloud.first_title")}</p>
        <ol className="mt-2 list-decimal space-y-1 pl-5 text-meta leading-relaxed text-ink-2">
          <li>{t("machines-cloud.first_step_settings")}</li>
          <li>{t("machines-cloud.first_step_link")}</li>
        </ol>
        <p className="mt-2 text-label leading-relaxed text-ink-3">{t("machines-cloud.first_no_api")}</p>
        <div className="mt-3"><SettingsLink extension={unset[0].extension} tone="primary" /></div>
      </div>
    );
  }
  return (
    <div data-testid="cloud-host-list">
      <FailureLine failure={failure} className="mb-2" />
      {!failure && hosts.length === 0 && <p className="py-2 text-meta text-ink-3" data-testid="cloud-host-list-empty">{empty}</p>}
      {hosts.length > 0 && (
        <ul className="divide-y divide-line">
          {hosts.map((h) => <HostRow key={hostKey(h)} host={h} action={action(h)} />)}
        </ul>
      )}
      {(failed.length > 0 || partial) && (
        <ul className="mt-2 space-y-1.5 text-label text-orange" data-testid="cloud-problems">
          {failed.map((p) => (
            <li key={`${p.extension}/${p.provider}`} className="flex items-start gap-1.5" data-cloud-problem={p.code}>
              <Icon name="warning" size={13} className="mt-0.5 shrink-0" />
              <span className="min-w-0 break-words">{problemText(p)}</span>
            </li>
          ))}
          {partial && <li>{t("machines-cloud.partial")}</li>}
        </ul>
      )}
      {(unset.length > 0 || failed.length > 0) && (
        <div className="mt-3 flex flex-wrap items-center gap-x-3 gap-y-2 border-t border-line pt-3">
          <p className="min-w-0 flex-1 basis-48 text-submeta text-ink-3" data-testid="cloud-unset">
            {unset.length > 0 && t("machines-cloud.unset_line", { count: unset.length, names: formatList(unset.slice(0, SHOWN_UNSET).map((p) => p.provider_name)) })}
          </p>
          <SettingsLink extension={(failed[0] ?? unset[0]).extension} />
        </div>
      )}
    </div>
  );
}
