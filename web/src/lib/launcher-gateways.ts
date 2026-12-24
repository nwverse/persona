// One gateway, several engines (docs/integrations/launchers.md "Several harnesses on one gateway"): the hub's launcher
// lists say which of their launchers are one gateway's (`gateways`), so the model panel shows the gateway once, with
// its engines × models. The hub decides what can be picked and why not; nothing here picks another engine instead.
import { isExecutionProviderId, parseExecutionProviderId } from "./execution-id";
import type { PanelProvider } from "./model-panel";

export interface GatewayHarness {
  runtime: string;
  name: string;
  /** The launcher that runs it on this gateway; absent when none does. */
  launcher?: string;
  state: "ready" | "off" | "unavailable" | "unknown";
  /** Unless ready, why it can't be picked, in the request's language. */
  reason?: string;
  /** Settings only: its default model and the ids it can use. */
  model?: string;
  models?: string[];
  /** By GatewayModel.id: whether it runs each model; absent when the whole engine can't run here. */
  cells?: Record<string, HarnessCell>;
}

export interface HarnessCell {
  state: "ready" | "unavailable" | "unknown";
  /** The model id a pick sends to this engine. */
  model: string;
  reason?: string;
}

/** One column of the matrix. A figure that is absent is not known: shown as such, never as zero. */
export interface GatewayModel {
  id: string;
  name?: string;
  uses?: number;
  aa_index?: number;
}

export interface LauncherGateway {
  id: string;
  name: string;
  harnesses: GatewayHarness[];
  models?: GatewayModel[];
  /** How many days `uses` counts. */
  use_days?: number;
  /** When `uses` was counted. */
  uses_at?: string;
}

export type MatrixSort = "uses" | "aa";

/** The columns a search leaves, highest figure first; those without one last, in the hub's order. */
export function matrixColumns(models: readonly GatewayModel[], sort: MatrixSort, query: string): GatewayModel[] {
  const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const figure = (m: GatewayModel) => (sort === "uses" ? m.uses : m.aa_index) ?? -1;
  return models.filter((m) => words.every((w) => `${m.name ?? ""} ${m.id}`.toLowerCase().includes(w))).sort((a, b) => figure(b) - figure(a));
}

const bare = (id: string) => id.toLowerCase().replace(/^.*\//, "").replace(/\[1m\]$/, "").replace(/-(minimal|low|medium|high|xhigh|max)$/, "");

/** The engine and column that `provider` running any of `ids` (a model, what an alias stands for) is; the column is ""
 *  when the gateway lists none of them. */
export function matrixCurrent(gateway: LauncherGateway, provider: string | undefined, ids: readonly (string | undefined)[]): { runtime: string; model: string } | undefined {
  const h = harnessOf(gateway, provider);
  if (!h) return undefined;
  const wanted = new Set(ids.flatMap((x) => (x ? [bare(x)] : [])));
  const column = gateway.models?.find((m) => wanted.has(bare(h.cells?.[m.id]?.model ?? m.id)) || wanted.has(bare(m.id)));
  return { runtime: h.runtime, model: column?.id ?? "" };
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
