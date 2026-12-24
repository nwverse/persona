// One gateway, several engines (docs/integrations/launchers.md "Several harnesses on one gateway"): the hub's launcher
// lists say which of their launchers are one gateway's (`gateways`), so the model panel shows the gateway once and its
// engines above its models. The hub decides what can be picked and why not; nothing here picks another engine instead.
import { t } from "../i18n";
import { isExecutionProviderId, parseExecutionProviderId } from "./execution-id";
import type { PanelProvider } from "./model-panel";
import type { AxisOption } from "./route-axes";

export interface GatewayHarness {
  runtime: string;
  name: string;
  /** The launcher that runs it on this gateway; absent when none does. */
  launcher?: string;
  state: "ready" | "off" | "unavailable";
  /** Unless ready, why it can't be picked, in the request's language. */
  reason?: string;
  /** Settings only: its default model and the ids it can use. */
  model?: string;
  models?: string[];
}

export interface LauncherGateway {
  id: string;
  name: string;
  harnesses: GatewayHarness[];
}

/** The engine of `gateway` that provider `id` is: its launcher, or the hub's route on the gateway's channel. */
export function harnessOf(gateway: LauncherGateway, id: string | undefined): GatewayHarness | undefined {
  if (!id) return undefined;
  const route = isExecutionProviderId(id) ? parseExecutionProviderId(id) : undefined;
  if (route) return route.channel === gateway.id ? gateway.harnesses.find((h) => h.runtime === route.runtime) : undefined;
  return gateway.harnesses.find((h) => h.launcher === id);
}

export const gatewayOf = (gateways: readonly LauncherGateway[] | undefined, id: string | undefined) =>
  gateways?.find((g) => harnessOf(g, id));

/** The providers with each gateway's folded into one, where its first one was: the engine looked at (`side`), else the
 *  one that runs, else the first that can be picked. It carries the gateway's name and the ids it stands for. */
export function foldGateways(providers: PanelProvider[], gateways: readonly LauncherGateway[] | undefined, side: string | undefined, current: string | undefined): PanelProvider[] {
  if (!gateways?.length) return providers;
  const done = new Set<string>();
  return providers.flatMap((p) => {
    const g = gatewayOf(gateways, p.id);
    if (!g) return [p];
    if (done.has(g.id)) return [];
    done.add(g.id);
    const members = providers.filter((x) => harnessOf(g, x.id));
    if (members.length < 2) return [p];
    const shown = members.find((x) => x.id === side) ?? members.find((x) => x.id === current) ?? members.find((x) => !x.unavailable) ?? p;
    return [{ ...shown, name: g.name, idNote: undefined, members: members.map((x) => x.id), group: p.runtime || p.engine }];
  });
}

/** The provider that picks engine `runtime` of `gateway`: its launcher, else the hub's route for it. */
export const harnessProvider = (gateway: LauncherGateway, runtime: string, providers: readonly PanelProvider[]) => {
  const own = providers.filter((p) => harnessOf(gateway, p.id)?.runtime === runtime);
  return own.find((p) => !isExecutionProviderId(p.id)) ?? own[0];
};

/** The gateway's engines as choices: one that can't be picked is greyed and says why. */
export function harnessOptions(gateway: LauncherGateway, providers: readonly PanelProvider[]): AxisOption[] {
  return gateway.harnesses.map((h) => {
    const option = { id: h.runtime, label: h.name };
    if (h.state !== "ready") return { ...option, disabled: true, reason: h.reason };
    const p = harnessProvider(gateway, h.runtime, providers);
    if (!p) return { ...option, disabled: true, reason: t("ui-modelpanel.harness_hidden") };
    return p.unavailable ? { ...option, disabled: true, reason: p.unavailable } : option;
  });
}
